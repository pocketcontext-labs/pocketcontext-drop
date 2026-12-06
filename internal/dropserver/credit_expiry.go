package dropserver

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

const (
	// creditExpiryYears is the German statutory limitation period for paid
	// prepaid credits (§ 195, § 199 Abs. 1 BGB): 3 years starting at the end
	// of the calendar year of purchase.
	creditExpiryYears         = 3
	creditExpirySweepInterval = time.Hour
)

// creditExpiryAt returns the Unix timestamp when a purchased credit pack
// expires under § 195 / § 199 Abs. 1 BGB: Jan 1 00:00:00 UTC of
// (purchaseYear + 4), making the credits valid through Dec 31 23:59:59 UTC
// of (purchaseYear + 3).
func creditExpiryAt(purchaseUnix int64) int64 {
	t := time.Unix(purchaseUnix, 0).UTC()
	return time.Date(t.Year()+creditExpiryYears+1, time.January, 1, 0, 0, 0, 0, time.UTC).Unix()
}

// CreditLot summarizes one active (unexpired, non-empty) purchased credit pack.
type CreditLot struct {
	ID                   int64  `db:"id" json:"id"`
	Source               string `db:"source" json:"source"`
	OrderID              string `db:"order_id" json:"order_id,omitempty"`
	OriginalMicrocredits int64  `db:"original_microcredits" json:"original_microcredits"`
	RemainingMicrocredits int64 `db:"remaining_microcredits" json:"remaining_microcredits"`
	ExpiresAt            int64  `db:"expires_at" json:"expires_at"`
	Created              int64  `db:"created" json:"created"`
}

type lotLedgerRow struct {
	ID      int64  `db:"id"`
	Kind    string `db:"kind"`
	Delta   int64  `db:"delta"`
	Source  string `db:"source"`
	Created int64  `db:"created"`
}

type openLotRow struct {
	ID        int64  `db:"id"`
	Source    string `db:"source"`
	OrderID   string `db:"order_id"`
	Remaining int64  `db:"remaining_microcredits"`
	ExpiresAt int64  `db:"expires_at"`
}

// runCreditExpiry periodically sweeps accounts with due credit lots so unused
// purchased credits expire at the end of the third calendar year (BGB) even while idle.
func runCreditExpiry(ctx context.Context, app core.App) {
	run := func() {
		if err := ExpireAllCredits(app, agentStateOf(app).clock().Unix()); err != nil {
			app.Logger().Error("Credit expiry sweep failed", "error", err.Error())
		}
	}
	run()
	ticker := time.NewTicker(creditExpirySweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

// ExpireAllCredits reconciles and expires any overdue purchased credit lots
// across all customer accounts that have due lots or unindexed purchases.
func ExpireAllCredits(app core.App, now int64) error {
	nowUTC := time.Unix(now, 0).UTC()
	// Any purchase before Jan 1 of (nowYear - 3) was purchased in or before
	// (nowYear - 4), so its Jan 1 (purchaseYear + 4) expiry is <= now.
	cutoff := time.Date(nowUTC.Year()-creditExpiryYears, time.January, 1, 0, 0, 0, 0, time.UTC).Unix()
	var owners []string
	err := app.DB().NewQuery(`SELECT DISTINCT owner FROM (
		SELECT owner FROM drop_credit_lots
		 WHERE expired_at = 0 AND remaining_microcredits > 0 AND expires_at <= {:now}
		UNION
		SELECT l.owner FROM drop_credit_ledger l
		 LEFT JOIN drop_credit_lot_cursor c ON c.owner = l.owner
		 WHERE l.kind = 'purchase' AND l.delta > 0 AND l.created < {:cutoff}
		   AND l.id > COALESCE(c.last_ledger_id, 0)
	)`).Bind(dbx.Params{"now": now, "cutoff": cutoff}).Column(&owners)
	if err != nil {
		return err
	}
	for _, owner := range owners {
		if err := expireOwnerCredits(app, owner, now); err != nil {
			return err
		}
	}
	return nil
}

// expireOwnerCredits reconciles an owner's FIFO credit lots and expires any
// lots past their 3-year end-of-year expiry, opening a write transaction only if work is
// needed.
func expireOwnerCredits(app core.App, owner string, now int64) error {
	needsWork, err := ownerNeedsLotReconcile(app, owner, now)
	if err != nil || !needsWork {
		return err
	}
	return app.RunInTransaction(func(tx core.App) error {
		return reconcileAndExpireCreditsTx(tx, owner, now)
	})
}

func ownerNeedsLotReconcile(app core.App, owner string, now int64) (bool, error) {
	var lastID int64
	err := app.DB().NewQuery("SELECT last_ledger_id FROM drop_credit_lot_cursor WHERE owner={:o}").
		Bind(dbx.Params{"o": owner}).Row(&lastID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	var pending int
	if err := app.DB().NewQuery(`SELECT CASE WHEN
		EXISTS(SELECT 1 FROM drop_credit_ledger WHERE owner={:o} AND id>{:last})
		OR EXISTS(SELECT 1 FROM drop_credit_lots WHERE owner={:o} AND expired_at=0 AND remaining_microcredits>0 AND expires_at<={:now})
		THEN 1 ELSE 0 END`).
		Bind(dbx.Params{"o": owner, "last": lastID, "now": now}).Row(&pending); err != nil {
		return false, err
	}
	return pending == 1, nil
}

// reconcileAndExpireCreditsTx replays unprocessed drop_credit_ledger rows for
// owner in chronological ID order into drop_credit_lots (FIFO consumption of
// oldest-expiring purchased packs) and writes immutable 'expiry' ledger entries
// for any lots whose 3-year end-of-year window has elapsed by now.
func reconcileAndExpireCreditsTx(tx core.App, owner string, now int64) error {
	var cursor struct {
		LastLedgerID int64 `db:"last_ledger_id"`
		NonExpiring  int64 `db:"non_expiring"`
	}
	err := tx.DB().NewQuery("SELECT last_ledger_id, non_expiring FROM drop_credit_lot_cursor WHERE owner={:o}").
		Bind(dbx.Params{"o": owner}).One(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := tx.DB().NewQuery("INSERT OR IGNORE INTO drop_credit_lot_cursor(owner,last_ledger_id,non_expiring) VALUES({:o},0,0)").
			Bind(dbx.Params{"o": owner}).Execute(); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}

	before, err := balanceOf(tx, owner)
	if err != nil {
		return err
	}

	var rows []lotLedgerRow
	if err := tx.DB().NewQuery(`SELECT id, kind, delta, source, created
		FROM drop_credit_ledger
		WHERE owner={:o} AND id>{:last}
		ORDER BY id ASC`).
		Bind(dbx.Params{"o": owner, "last": cursor.LastLedgerID}).All(&rows); err != nil {
		return err
	}

	nonExpiring := cursor.NonExpiring
	maxLedgerID := cursor.LastLedgerID
	expiredAny := false

	for _, row := range rows {
		if row.ID > maxLedgerID {
			maxLedgerID = row.ID
		}
		if row.Kind == "expiry" {
			// Already reflected in drop_credit_lots when the expiry entry was created.
			continue
		}
		// Expire any lots that already elapsed before this ledger entry occurred.
		didExpire, err := expireLotsDueTx(tx, owner, row.Created)
		if err != nil {
			return err
		}
		if didExpire {
			expiredAny = true
		}

		switch {
		case row.Delta > 0 && row.Kind == "purchase":
			remaining := row.Delta
			if nonExpiring < 0 {
				payDebt := min(-nonExpiring, remaining)
				nonExpiring += payDebt
				remaining -= payDebt
			}
			orderID := polarPaidOrderID(row.Source)
			expiresAt := creditExpiryAt(row.Created)
			if _, err := tx.DB().NewQuery(`INSERT OR IGNORE INTO drop_credit_lots
				(owner, ledger_id, source, order_id, original_microcredits, remaining_microcredits, expires_at, expired_at, created)
				VALUES({:owner}, {:lid}, {:source}, {:order}, {:orig}, {:rem}, {:exp}, 0, {:created})`).
				Bind(dbx.Params{
					"owner":   owner,
					"lid":     row.ID,
					"source":  row.Source,
					"order":   orderID,
					"orig":    row.Delta,
					"rem":     remaining,
					"exp":     expiresAt,
					"created": row.Created,
				}).Execute(); err != nil {
				return err
			}

		case row.Delta > 0 && row.Kind == "withdrawal_release":
			// Restore remaining_microcredits on the original order lot when an upstream
			// withdrawal submission fails before Polar accepts the refund.
			restored := int64(0)
			if orderID := polarWithdrawalReleaseOrderID(row.Source); orderID != "" {
				var lot struct {
					ID        int64 `db:"id"`
					Original  int64 `db:"original_microcredits"`
					Remaining int64 `db:"remaining_microcredits"`
				}
				err := tx.DB().NewQuery(`SELECT id, original_microcredits, remaining_microcredits
					FROM drop_credit_lots
					WHERE owner={:o} AND order_id={:oid} AND expired_at=0
					ORDER BY id ASC LIMIT 1`).
					Bind(dbx.Params{"o": owner, "oid": orderID}).One(&lot)
				if err == nil {
					add := min(row.Delta, max(int64(0), lot.Original-lot.Remaining))
					if add > 0 {
						if _, err := tx.DB().NewQuery("UPDATE drop_credit_lots SET remaining_microcredits=remaining_microcredits+{:add} WHERE id={:id}").
							Bind(dbx.Params{"add": add, "id": lot.ID}).Execute(); err != nil {
							return err
						}
						restored = add
					}
				} else if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			}
			if rem := row.Delta - restored; rem > 0 {
				nonExpiring += rem
			}

		case row.Delta > 0:
			// Non-expiring grant (e.g. starting grant or positive admin adjustment).
			nonExpiring += row.Delta

		case row.Delta < 0:
			need := -row.Delta
			if row.Kind == "refund" {
				if orderID := polarRefundOrderID(row.Source); orderID != "" {
					var err error
					need, err = consumeOrderLotTx(tx, owner, orderID, need)
					if err != nil {
						return err
					}
				}
			}
			if need > 0 {
				var err error
				need, err = consumeLotsFIFOTx(tx, owner, need)
				if err != nil {
					return err
				}
			}
			if need > 0 {
				nonExpiring -= need
			}
		}
	}

	// Expire any lots whose 3-year end-of-year window has elapsed as of now.
	didExpire, err := expireLotsDueTx(tx, owner, now)
	if err != nil {
		return err
	}
	if didExpire {
		expiredAny = true
	}

	// Advance cursor past any expiry rows we just inserted in this transaction.
	var latestID int64
	if err := tx.DB().NewQuery("SELECT COALESCE(MAX(id), 0) FROM drop_credit_ledger WHERE owner={:o}").
		Bind(dbx.Params{"o": owner}).Row(&latestID); err != nil {
		return err
	}
	if latestID > maxLedgerID {
		maxLedgerID = latestID
	}

	if _, err := tx.DB().NewQuery(`UPDATE drop_credit_lot_cursor
		SET last_ledger_id={:last}, non_expiring={:ne}
		WHERE owner={:o}`).
		Bind(dbx.Params{"last": maxLedgerID, "ne": nonExpiring, "o": owner}).Execute(); err != nil {
		return err
	}

	if expiredAny {
		if err := settleWalletChange(tx, owner, before); err != nil {
			return err
		}
	}
	return nil
}

func consumeOrderLotTx(tx core.App, owner, orderID string, need int64) (int64, error) {
	if need <= 0 || orderID == "" {
		return need, nil
	}
	var lot openLotRow
	err := tx.DB().NewQuery(`SELECT id, source, order_id, remaining_microcredits, expires_at
		FROM drop_credit_lots
		WHERE owner={:o} AND order_id={:oid} AND expired_at=0 AND remaining_microcredits>0
		ORDER BY expires_at ASC, id ASC LIMIT 1`).
		Bind(dbx.Params{"o": owner, "oid": orderID}).One(&lot)
	if errors.Is(err, sql.ErrNoRows) {
		return need, nil
	}
	if err != nil {
		return need, err
	}
	take := min(lot.Remaining, need)
	if _, err := tx.DB().NewQuery("UPDATE drop_credit_lots SET remaining_microcredits=remaining_microcredits-{:take} WHERE id={:id}").
		Bind(dbx.Params{"take": take, "id": lot.ID}).Execute(); err != nil {
		return need, err
	}
	return need - take, nil
}

func consumeLotsFIFOTx(tx core.App, owner string, need int64) (int64, error) {
	if need <= 0 {
		return 0, nil
	}
	var lots []openLotRow
	if err := tx.DB().NewQuery(`SELECT id, source, order_id, remaining_microcredits, expires_at
		FROM drop_credit_lots
		WHERE owner={:o} AND expired_at=0 AND remaining_microcredits>0
		ORDER BY expires_at ASC, id ASC`).
		Bind(dbx.Params{"o": owner}).All(&lots); err != nil {
		return need, err
	}
	for _, lot := range lots {
		if need <= 0 {
			break
		}
		take := min(lot.Remaining, need)
		if _, err := tx.DB().NewQuery("UPDATE drop_credit_lots SET remaining_microcredits=remaining_microcredits-{:take} WHERE id={:id}").
			Bind(dbx.Params{"take": take, "id": lot.ID}).Execute(); err != nil {
			return need, err
		}
		need -= take
	}
	return need, nil
}

func expireLotsDueTx(tx core.App, owner string, at int64) (bool, error) {
	var due []openLotRow
	if err := tx.DB().NewQuery(`SELECT id, source, order_id, remaining_microcredits, expires_at
		FROM drop_credit_lots
		WHERE owner={:o} AND expired_at=0 AND expires_at<={:at}
		ORDER BY expires_at ASC, id ASC`).
		Bind(dbx.Params{"o": owner, "at": at}).All(&due); err != nil {
		return false, err
	}
	expiredAny := false
	for _, lot := range due {
		if _, err := tx.DB().NewQuery("UPDATE drop_credit_lots SET remaining_microcredits=0, expired_at={:at} WHERE id={:id}").
			Bind(dbx.Params{"at": at, "id": lot.ID}).Execute(); err != nil {
			return expiredAny, err
		}
		if lot.Remaining <= 0 {
			continue
		}
		expirySource := "expiry:" + lot.Source
		if err := appendCreditAt(tx, owner, "", "expiry", expirySource, -lot.Remaining, at); err != nil {
			if isUniqueConstraintError(err) {
				continue
			}
			return expiredAny, err
		}
		if err := WriteEvent(tx, EventRecord{
			SubjectUser: owner,
			Action:      "credits.expired",
			Detail: map[string]any{
				"lot_source":   lot.Source,
				"order_id":     lot.OrderID,
				"microcredits": lot.Remaining,
				"expired_at":   at,
			},
		}); err != nil {
			return expiredAny, err
		}
		expiredAny = true
	}
	return expiredAny, nil
}

func openCreditLots(app core.App, owner string) ([]CreditLot, error) {
	lots := []CreditLot{}
	err := app.DB().NewQuery(`SELECT id, source, order_id, original_microcredits, remaining_microcredits, expires_at, created
		FROM drop_credit_lots
		WHERE owner={:o} AND expired_at=0 AND remaining_microcredits>0
		ORDER BY expires_at ASC, id ASC`).
		Bind(dbx.Params{"o": owner}).All(&lots)
	return lots, err
}

func polarPaidOrderID(source string) string {
	if id, ok := strings.CutPrefix(source, "polar:order.paid:"); ok {
		return id
	}
	return ""
}

func polarRefundOrderID(source string) string {
	if rest, ok := strings.CutPrefix(source, "polar:order.refunded:"); ok {
		orderID, _, ok := strings.Cut(rest, ":")
		if ok {
			return orderID
		}
		return ""
	}
	if rest, ok := strings.CutPrefix(source, "polar:withdrawal:"); ok {
		orderID, _, _ := strings.Cut(rest, ":")
		return orderID
	}
	return ""
}

func polarWithdrawalReleaseOrderID(source string) string {
	rest, ok := strings.CutPrefix(source, "polar:withdrawal_release:")
	if !ok {
		return ""
	}
	orderID, _, _ := strings.Cut(rest, ":")
	return orderID
}
