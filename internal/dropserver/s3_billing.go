package dropserver

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/usage"
)

const (
	// s3BillingGrace waits past UTC midnight before settling a completed day so
	// normal S3 server access-log lag has arrived.
	s3BillingGrace = 2 * time.Hour
	// s3InventoryWaitGrace gives daily S3 Inventory time to arrive when
	// configured so requests, egress, and storage combine into one daily row.
	s3InventoryWaitGrace = 6 * time.Hour

	// Retention bounds keep SQLite usage tables compact at fleet scale.
	usageRetainDays     = 90
	s3BillingRetainDays = 14
)

func daysInUTCMonth(t time.Time) int {
	t = t.UTC()
	return time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func floorMicrocredits(r *big.Rat) int64 {
	if r == nil || r.Sign() <= 0 {
		return 0
	}
	q := new(big.Int).Quo(r.Num(), r.Denom())
	if !q.IsInt64() {
		return math.MaxInt64
	}
	return q.Int64()
}

// settleS3Usage posts one official cumulative-delta S3 + egress ledger entry
// per app for each completed UTC day on or after s3_billing_start_day. Accounts
// that are already blocked/negative continue to accrue daily S3 storage charges
// so real S3 costs remain accounted for.
func settleS3Usage(app core.App, now time.Time, inventoryDay string, hasInventory bool, r *dropapi.UsageCollectResult) error {
	now = now.UTC()
	startDay, err := usageState(app, "s3_billing_start_day")
	if err != nil || startDay == "" {
		return err
	}
	settings, err := creditSettings(app)
	if err != nil {
		return err
	}
	today := now.Format(time.DateOnly)
	daySet := map[string]struct{}{}
	for d := usageLookbackDays + 1; d >= 1; d-- {
		daySet[now.AddDate(0, 0, -d).Format(time.DateOnly)] = struct{}{}
	}
	if inventoryDay != "" && inventoryDay < today {
		daySet[inventoryDay] = struct{}{}
	}
	days := make([]string, 0, len(daySet))
	for day := range daySet {
		if day >= startDay && day < today {
			days = append(days, day)
		}
	}
	slices.Sort(days)

	for _, day := range days {
		dayStart, err := time.Parse(time.DateOnly, day)
		if err != nil {
			continue
		}
		dayEnd := dayStart.AddDate(0, 0, 1)
		if now.Before(dayEnd.Add(s3BillingGrace)) {
			continue
		}
		if hasInventory && now.Before(dayEnd.Add(s3InventoryWaitGrace)) {
			var invRows int
			if err := app.DB().NewQuery("SELECT COUNT(*) FROM app_usage_daily WHERE day={:day}").Bind(dbx.Params{"day": day}).Row(&invRows); err != nil {
				return err
			}
			if invRows == 0 {
				continue
			}
		}
		if err := settleS3Day(app, day, dayStart, dayEnd, settings, r); err != nil {
			return err
		}
	}
	return nil
}

func settleS3Day(app core.App, day string, dayStart, dayEnd time.Time, settings dropapi.CreditSettings, r *dropapi.UsageCollectResult) error {
	var hourlyRows []struct {
		App      string `db:"app"`
		ClassA   int64  `db:"class_a"`
		ClassB   int64  `db:"class_b"`
		BytesOut int64  `db:"bytes_out"`
	}
	if err := app.DB().NewQuery(`SELECT app,
		COALESCE(SUM(class_a), 0) AS class_a,
		COALESCE(SUM(class_b), 0) AS class_b,
		COALESCE(SUM(bytes_out), 0) AS bytes_out
		FROM app_usage_hourly
		WHERE hour >= {:start} AND hour < {:end}
		GROUP BY app`).
		Bind(dbx.Params{"start": dayStart.Format(time.RFC3339), "end": dayEnd.Format(time.RFC3339)}).
		All(&hourlyRows); err != nil {
		return err
	}
	countsByApp := make(map[string]usage.Counts, len(hourlyRows))
	appSet := make(map[string]struct{}, len(hourlyRows))
	for _, row := range hourlyRows {
		countsByApp[row.App] = usage.Counts{ClassA: row.ClassA, ClassB: row.ClassB, BytesOut: row.BytesOut}
		appSet[row.App] = struct{}{}
	}

	var dailyRows []struct {
		App             string `db:"app"`
		CurrentBytes    int64  `db:"current_bytes"`
		NoncurrentBytes int64  `db:"noncurrent_bytes"`
	}
	if err := app.DB().NewQuery(`SELECT app,
		COALESCE(current_bytes, 0) AS current_bytes,
		COALESCE(noncurrent_bytes, 0) AS noncurrent_bytes
		FROM app_usage_daily WHERE day = {:day}`).
		Bind(dbx.Params{"day": day}).
		All(&dailyRows); err != nil {
		return err
	}
	storedByApp := make(map[string]usage.Stored, len(dailyRows))
	for _, row := range dailyRows {
		storedByApp[row.App] = usage.Stored{CurrentBytes: row.CurrentBytes, NoncurrentBytes: row.NoncurrentBytes}
		appSet[row.App] = struct{}{}
	}
	if len(appSet) == 0 {
		return nil
	}

	appIDs := make([]string, 0, len(appSet))
	for id := range appSet {
		appIDs = append(appIDs, id)
	}
	slices.Sort(appIDs)
	daysInMonth := daysInUTCMonth(dayStart)

	for _, appID := range appIDs {
		totalMicros := floorMicrocredits(dropapi.StorageCost(countsByApp[appID], storedByApp[appID], daysInMonth, settings))
		if totalMicros <= 0 {
			continue
		}
		var owner string
		err := app.DB().NewQuery(`SELECT a.owner FROM apps a
			JOIN drop_credit_accounts c ON c.owner = a.owner
			WHERE a.id = {:app}`).Bind(dbx.Params{"app": appID}).Row(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}

		var delta int64
		err = app.RunInTransaction(func(tx core.App) error {
			var billed int64
			err := tx.DB().NewQuery("SELECT billed_microcredits FROM drop_s3_billing WHERE app={:a} AND day={:d}").
				Bind(dbx.Params{"a": appID, "d": day}).Row(&billed)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			delta = totalMicros - billed
			if delta <= 0 {
				delta = 0
				return nil
			}
			before, err := balanceOf(tx, owner)
			if err != nil {
				return err
			}
			source := fmt.Sprintf("s3:%s:%s:%d", appID, day, totalMicros)
			if err := appendCredit(tx, owner, appID, "s3", source, -delta); err != nil {
				return err
			}
			if _, err := tx.DB().NewQuery(`INSERT INTO drop_s3_billing(app, day, billed_microcredits)
				VALUES({:a}, {:d}, {:m})
				ON CONFLICT(app, day) DO UPDATE SET billed_microcredits = excluded.billed_microcredits`).
				Bind(dbx.Params{"a": appID, "d": day, "m": totalMicros}).Execute(); err != nil {
				return err
			}
			return settleWalletChange(tx, owner, before)
		})
		if err != nil {
			return err
		}
		if delta > 0 && r != nil {
			r.S3BilledEntries++
			r.S3BilledMicrocredits += delta
		}
	}
	return nil
}

// pruneUsageHistory removes old hourly/daily usage rows and settlement cursors
// so SQLite remains compact at fleet scale while official charges remain in
// drop_credit_ledger.
func pruneUsageHistory(app core.App, now time.Time) error {
	now = now.UTC()
	usageCutoffDay := now.AddDate(0, 0, -usageRetainDays).Format(time.DateOnly)
	usageCutoffHour := usageCutoffDay + "T00:00:00Z"
	billingCutoffDay := now.AddDate(0, 0, -s3BillingRetainDays).Format(time.DateOnly)
	if _, err := app.DB().NewQuery("DELETE FROM app_usage_hourly WHERE hour < {:c}").Bind(dbx.Params{"c": usageCutoffHour}).Execute(); err != nil {
		return err
	}
	if _, err := app.DB().NewQuery("DELETE FROM app_usage_daily WHERE day < {:c}").Bind(dbx.Params{"c": usageCutoffDay}).Execute(); err != nil {
		return err
	}
	if _, err := app.DB().NewQuery("DELETE FROM drop_s3_billing WHERE day < {:c}").Bind(dbx.Params{"c": billingCutoffDay}).Execute(); err != nil {
		return err
	}
	liveS3Of(app).Prune(now)
	return nil
}
