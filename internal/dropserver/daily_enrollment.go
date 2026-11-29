package dropserver

import (
	"database/sql"
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func init() { register("usage.enroll_daily", enrollDailyExports) }
func enrollDailyExports(c *Ctx, in *dropapi.UsageEnrollDaily) (any, error) {
	app, err := c.findApp(in.App, false)
	if err != nil {
		return nil, err
	}
	if _, err = time.Parse(time.DateOnly, in.FirstDay); err != nil || in.FirstDay <= time.Now().UTC().Format(time.DateOnly) {
		return nil, Invalid("first_day", "Enrollment must begin on a future UTC day.")
	}
	p := dbx.Params{"app": app.Id, "owner": app.GetString("owner"), "day": in.FirstDay}
	var pending int
	err = c.App.DB().NewQuery("SELECT count(*) FROM drop_storage_reservations WHERE app={:app} AND state IN ('pending','observed')").Bind(p).Row(&pending)
	if err != nil {
		return nil, err
	}
	if pending != 0 {
		return nil, Invalid("app", "Unreconciled legacy requests remain.")
	}
	if _, err = c.App.DB().NewQuery("INSERT OR IGNORE INTO drop_export_enrollment VALUES({:app},{:owner},{:day})").Bind(p).Execute(); err != nil {
		return nil, err
	}
	var matches int
	if err = c.App.DB().NewQuery("SELECT count(*) FROM drop_export_enrollment WHERE app={:app} AND owner={:owner} AND first_day={:day}").Bind(p).Row(&matches); err != nil {
		return nil, err
	}
	if matches != 1 {
		return nil, Invalid("first_day", "An immutable enrollment already exists with different terms.")
	}
	c.Event(Event{App: app.Id, Detail: map[string]any{"first_day": in.FirstDay}})
	return map[string]any{"first_day": in.FirstDay}, nil
}

// dailyExportOwner is the frozen owner for an export-enrolled app and UTC day.
// A blank owner means the legacy collector remains responsible.
func dailyExportOwner(tx core.App, app, day string) (string, error) {
	var owner string
	err := tx.DB().NewQuery("SELECT owner FROM drop_export_enrollment WHERE app={:app} AND first_day<={:day}").Bind(dbx.Params{"app": app, "day": day}).Row(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return owner, err
}

// markLegacyUsageDay records an actual legacy debit source in the same transaction.
func markLegacyUsageDay(tx core.App, app, day string) error {
	p := dbx.Params{"app": app, "day": day}
	if _, err := tx.DB().NewQuery("INSERT OR IGNORE INTO drop_export_legacy_days VALUES({:app},{:day})").Bind(p).Execute(); err != nil {
		return err
	}
	var rows []struct {
		Bucket  string `db:"bucket"`
		Owner   string `db:"owner"`
		Charged int64  `db:"charged"`
		Lens    int64  `db:"lens_revision"`
		CUR     int64  `db:"cur_revision"`
	}
	err := tx.DB().NewQuery("SELECT bucket,owner,charged,lens_revision,cur_revision FROM drop_daily_settlements WHERE app={:app} AND day={:day}").Bind(p).All(&rows)
	if err != nil {
		return err
	}
	for _, r := range rows {
		before, err := balanceOf(tx, r.Owner)
		if err != nil {
			return err
		}
		if r.Charged > 0 {
			key := "daily-s3-mixed:" + r.Bucket + ":" + day + ":" + app
			if err := appendCredit(tx, r.Owner, app, "s3", key, r.Charged); err != nil {
				return err
			}
		}
		p["b"] = r.Bucket
		p["l"] = r.Lens
		p["c"] = r.CUR
		if _, err = tx.DB().NewQuery(`INSERT INTO drop_export_exceptions VALUES({:b},{:day},{:app},'mixed_legacy',{:l},{:c},NULL) ON CONFLICT DO NOTHING`).Bind(p).Execute(); err != nil {
			return err
		}
		// Reverse this day's allocations only. For an open retention horizon this
		// restores the refunded collateral to its hold. A discharged grant stays
		// discharged: the customer's released balance may already be committed.
		if _, err = tx.DB().NewQuery(`UPDATE drop_offline_grants AS g SET s3_charged=s3_charged-a.amount FROM drop_daily_grant_charges a
 WHERE a.grant_id=g.id AND g.app={:app} AND a.day={:day}`).Bind(p).Execute(); err != nil {
			return err
		}
		if _, err = tx.DB().NewQuery(`DELETE FROM drop_daily_grant_charges WHERE day={:day} AND grant_id IN(SELECT id FROM drop_offline_grants WHERE app={:app})`).Bind(p).Execute(); err != nil {
			return err
		}
		if _, err = tx.DB().NewQuery("DELETE FROM drop_daily_settlements WHERE bucket={:b} AND day={:day} AND app={:app}").Bind(p).Execute(); err != nil {
			return err
		}
		if err = settleWalletChange(tx, r.Owner, before); err != nil {
			return err
		}
	}
	return nil
}
