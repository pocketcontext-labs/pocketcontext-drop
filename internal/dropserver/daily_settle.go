package dropserver

import (
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"os"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func init() { register("usage.settle_daily", settleDailyExports) }

// dailyCharge converts AWS nanodollars to integer customer microcredits once,
// using the pricing frozen on the first signed-off settlement of this app-day.
func dailyCharge(costs []int64, settings dropapi.CreditSettings, ceiling int64) int64 {
	n := new(big.Int)
	for _, cost := range costs {
		n.Add(n, big.NewInt(cost))
	}
	n.Mul(n, big.NewInt(settings.MarkupPPM))
	n.Mul(n, big.NewInt(settings.EURPerUSDPPM))
	n.Quo(n, big.NewInt(1_000_000_000))
	n.Quo(n, big.NewInt(settings.EuroMicrosPerCredit))
	if n.Cmp(big.NewInt(ceiling)) > 0 {
		return ceiling
	}
	return n.Int64()
}

func settleDailyExports(c *Ctx, in *dropapi.UsageSettleDaily) (any, error) {
	start, err := time.Parse(time.DateOnly, os.Getenv("DROP_USAGE_EXPORT_START_DAY"))
	if err != nil {
		return nil, Invalid("day", "Daily export billing requires a configured UTC cutover date.")
	}
	day, err := time.Parse(time.DateOnly, in.Day)
	if err != nil || day.Before(start) || !day.AddDate(0, 0, 1).Before(time.Now().UTC()) {
		return nil, Invalid("day", "Expected a completed UTC day on or after cutover.")
	}
	bucket := servicesOf(c.App).UsageConfig.ReplicaBucket
	p := dbx.Params{"b": bucket, "d": in.Day, "p": "d-" + in.App, "app": in.App, "start": day.Unix(), "end": day.AddDate(0, 0, 1).Unix(), "l": in.LensRevision, "c": in.CURRevision}
	costs := make([]int64, 4)
	err = c.App.DB().NewQuery(`SELECT r.storage_nanousd,r.tier1_nanousd,r.tier2_nanousd,r.egress_nanousd
 FROM drop_daily_exports e JOIN drop_daily_prefix_costs r USING(bucket,day)
 WHERE e.bucket={:b} AND e.day={:d} AND e.cur_revision={:c} AND e.lens_revision={:l}
 AND r.prefix={:p} AND r.has_lens=1 AND r.has_cur=1`).Bind(p).Row(&costs[0], &costs[1], &costs[2], &costs[3])
	if errors.Is(err, sql.ErrNoRows) {
		return nil, Invalid("revision", "Both final revisions must match current evidence covering this app.")
	}
	if err != nil {
		return nil, err
	}
	// Sponsorship is immutable even if a later operator moves the cutover
	// date backwards. During a transition AWS aggregates all stored versions
	// for the prefix, so waive storage while an earlier sponsored hold covers it.
	var sponsoredDay, sponsoredStorage bool
	err = c.App.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM drop_offline_grants WHERE app={:app} AND platform_funded=1 AND starts={:start}),
 EXISTS(SELECT 1 FROM drop_offline_grants WHERE app={:app} AND platform_funded=1 AND s3_cap>0 AND starts<{:start}
 AND ends+86400*json_extract(body,'$.retentionDays')>{:start})`).Bind(p).Row(&sponsoredDay, &sponsoredStorage)
	if err != nil {
		return nil, err
	}
	if sponsoredDay {
		return nil, Invalid("day", "Platform-funded app-days cannot be billed.")
	}
	if sponsoredStorage {
		costs[0] = 0
	}
	var grants []dailyGrant
	err = c.App.DB().NewQuery(`SELECT g.id,g.owner,g.node='retention' AS storage_only,g.starts,g.closed,g.settled,g.s3_spent-g.s3_charged AS remaining,
 coalesce(a.amount,0) AS previous,json_extract(g.body,'$.pricing.euro_micros_per_credit') AS price,
 json_extract(g.body,'$.pricing.markup_ppm') AS markup,json_extract(g.body,'$.pricing.eur_per_usd_ppm') AS fx
 FROM drop_offline_grants g LEFT JOIN drop_daily_grant_charges a ON a.grant_id=g.id AND a.day={:d}
 WHERE g.app={:app} AND g.platform_funded=0 AND g.starts<={:start} AND g.ends+86400*json_extract(g.body,'$.retentionDays')>{:start}
 ORDER BY g.starts,g.id`).Bind(p).All(&grants)
	if err != nil {
		return nil, err
	}
	if len(grants) == 0 {
		owner, err := dailyExportOwner(c.App, in.App, in.Day)
		if err != nil {
			return nil, err
		}
		if owner == "" {
			return nil, Invalid("app", "No enrollment covers this app-day.")
		}
		_, err = c.App.DB().NewQuery(`INSERT INTO drop_export_exceptions VALUES({:b},{:d},{:app},'no_funded_grant',{:l},{:c},NULL) ON CONFLICT(bucket,day,app,reason) DO UPDATE SET lens_revision=excluded.lens_revision,cur_revision=excluded.cur_revision`).Bind(p).Execute()
		if err != nil {
			return nil, err
		}
		out := map[string]any{"status": "no_funded_grant", "day": in.Day, "charged_microcredits": 0, "delta_microcredits": 0}
		c.Event(Event{SubjectUser: owner, Detail: out})
		return out, nil
	}
	owner := grants[0].Owner
	settings := dropapi.CreditSettings{EuroMicrosPerCredit: grants[0].Price, MarkupPPM: grants[0].Markup, EURPerUSDPPM: grants[0].FX}
	for _, g := range grants {
		if !g.Closed || g.Owner != owner || g.Price <= 0 || g.Markup <= 0 || g.FX <= 0 ||
			g.Price != settings.EuroMicrosPerCredit || g.Markup != settings.MarkupPPM || g.FX != settings.EURPerUSDPPM {
			return nil, Invalid("app", "Overlapping grants must be closed and have one historical owner and price.")
		}
	}
	enrolled, err := dailyExportOwner(c.App, in.App, in.Day)
	if err != nil {
		return nil, err
	}
	if enrolled != owner {
		return nil, Invalid("app", "App-day lacks matching funded enrollment.")
	}
	var mixed int
	err = c.App.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM drop_export_legacy_days WHERE app={:app} AND day={:d})
`).Bind(p).Row(&mixed)
	if err != nil {
		return nil, err
	}
	if mixed != 0 {
		return nil, Invalid("app", "Legacy activity overlaps this period.")
	}
	var previous, previousLens, previousCUR int64
	var savedOwner string
	err = c.App.DB().NewQuery(`SELECT charged,lens_revision,cur_revision,owner,euro_micros_per_credit,markup_ppm,eur_per_usd_ppm
 FROM drop_daily_settlements WHERE bucket={:b} AND day={:d} AND app={:app}`).Bind(p).Row(&previous, &previousLens, &previousCUR, &savedOwner, &settings.EuroMicrosPerCredit, &settings.MarkupPPM, &settings.EURPerUSDPPM)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if savedOwner != "" && savedOwner != owner {
		return nil, Invalid("app", "Settlement owner changed.")
	}
	priced := dailyCharge(costs, settings, 1<<63-1)
	if in.LensRevision == previousLens && in.CURRevision == previousCUR {
		return map[string]any{"charged_microcredits": previous, "delta_microcredits": 0, "shortfall_microcredits": priced - previous}, nil
	}
	before, err := balanceOf(c.App, owner)
	if err != nil {
		return nil, err
	}
	delta, err := applyDailyCosts(c, in.Day, day.Unix(), costs, settings, grants, before)
	if err != nil {
		return nil, err
	}
	if delta != 0 {
		key := fmt.Sprintf("daily-s3:%s:%s:%s:%d:%d", bucket, in.Day, in.App, in.LensRevision, in.CURRevision)
		if err = appendCredit(c.App, owner, in.App, "s3", key, -delta); err != nil {
			return nil, err
		}
	}
	p["owner"] = owner
	p["charged"] = previous + delta
	p["euro"] = settings.EuroMicrosPerCredit
	p["markup"] = settings.MarkupPPM
	p["fx"] = settings.EURPerUSDPPM
	_, err = c.App.DB().NewQuery(`INSERT INTO drop_daily_settlements VALUES({:b},{:d},{:app},{:owner},{:l},{:c},{:charged},{:euro},{:markup},{:fx}) ON CONFLICT(bucket,day,app) DO UPDATE SET lens_revision=excluded.lens_revision,cur_revision=excluded.cur_revision,charged=excluded.charged`).Bind(p).Execute()
	if err != nil {
		return nil, err
	}
	shortfall := priced - previous - delta
	p["shortfall"] = shortfall
	if shortfall > 0 {
		_, err = c.App.DB().NewQuery(`INSERT INTO drop_export_exceptions VALUES({:b},{:d},{:app},'unfunded_cost',{:l},{:c},{:shortfall}) ON CONFLICT(bucket,day,app,reason) DO UPDATE SET lens_revision=excluded.lens_revision,cur_revision=excluded.cur_revision,shortfall_microcredits=excluded.shortfall_microcredits`).Bind(p).Execute()
	} else {
		_, err = c.App.DB().NewQuery("DELETE FROM drop_export_exceptions WHERE bucket={:b} AND day={:d} AND app={:app} AND reason='unfunded_cost'").Bind(p).Execute()
	}
	if err != nil {
		return nil, err
	}
	// Release only after every covered UTC day still has matching signed-off revisions.
	_, err = c.App.DB().NewQuery(`UPDATE drop_offline_grants AS g SET settled=1 WHERE g.app={:app} AND g.owner={:owner} AND g.platform_funded=0 AND g.closed=1 AND g.settled=0 AND
 (SELECT count(*) FROM drop_daily_settlements s JOIN drop_daily_exports e USING(bucket,day)
 WHERE s.bucket={:b} AND s.app=g.app AND s.owner=g.owner AND s.lens_revision=e.lens_revision AND s.cur_revision=e.cur_revision
 AND NOT EXISTS(SELECT 1 FROM drop_export_legacy_days m WHERE m.app=s.app AND m.day=s.day)
 AND s.day >= date(g.starts,'unixepoch') AND s.day < date(g.ends+86400*json_extract(g.body,'$.retentionDays'),'unixepoch'))
 =1+json_extract(g.body,'$.retentionDays')`).Bind(p).Execute()
	if err != nil {
		return nil, err
	}
	if err = settleWalletChange(c.App, owner, before); err != nil {
		return nil, err
	}
	out := map[string]any{"day": in.Day, "final_lens_revision": in.LensRevision, "final_cur_revision": in.CURRevision, "charged_microcredits": previous + delta, "delta_microcredits": delta, "shortfall_microcredits": shortfall}
	event := Event{SubjectUser: owner, Detail: out}
	// Deleted apps keep their accounting identity in the ledger and enrollment.
	if _, err := c.App.FindRecordById("apps", in.App); err == nil {
		event.App = in.App
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	c.Event(event)
	return out, nil
}

type dailyGrant struct {
	ID          string `db:"id"`
	Owner       string `db:"owner"`
	StorageOnly bool   `db:"storage_only"`
	Starts      int64  `db:"starts"`
	Closed      bool   `db:"closed"`
	Settled     bool   `db:"settled"`
	Remaining   int64  `db:"remaining"`
	Previous    int64  `db:"previous"`
	Price       int64  `db:"price"`
	Markup      int64  `db:"markup"`
	FX          int64  `db:"fx"`
}

// A prior grant's retained collateral can cover storage only. Spend today's
// grants on today's requests/egress before allocating storage to any grant.
// Rebuild only this day's distribution, keeping every other day's charges.
func applyDailyCosts(c *Ctx, day string, start int64, costs []int64, settings dropapi.CreditSettings, grants []dailyGrant, wallet creditAccount) (int64, error) {
	const maxAmount = int64(1<<63 - 1)
	requests := dailyCharge(costs[1:], settings, maxAmount)
	storage := dailyCharge(costs, settings, maxAmount) - requests
	assigned := make([]int64, len(grants))
	available := max(int64(0), wallet.Balance-wallet.Reserved)
	// Prior debits on discharged grants can also be reused by a revision.
	for _, g := range grants {
		if g.Settled {
			available += g.Previous
		}
	}
	consume := func(i int, need *int64) {
		g := grants[i]
		amount := min(g.Remaining+g.Previous-assigned[i], *need)
		if g.Settled {
			amount = min(amount, available)
			available -= amount
		}
		assigned[i] += amount
		*need -= amount
	}
	for i, g := range grants {
		if !g.StorageOnly && g.Starts == start {
			consume(i, &requests)
		}
	}
	for i := range grants {
		consume(i, &storage)
	}
	var delta int64
	for i, g := range grants {
		change := assigned[i] - g.Previous
		if change == 0 {
			continue
		}
		delta += change
		p := dbx.Params{"id": g.ID, "day": day, "amount": assigned[i], "change": change}
		_, err := c.App.DB().NewQuery(`INSERT INTO drop_daily_grant_charges VALUES({:id},{:day},{:amount}) ON CONFLICT(grant_id,day) DO UPDATE SET amount=excluded.amount`).Bind(p).Execute()
		if err != nil {
			return 0, err
		}
		_, err = c.App.DB().NewQuery("UPDATE drop_offline_grants SET s3_charged=s3_charged+{:change} WHERE id={:id}").Bind(p).Execute()
		if err != nil {
			return 0, err
		}
	}
	return delta, nil
}
