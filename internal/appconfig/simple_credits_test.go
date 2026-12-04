package appconfig

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func TestSimpleCreditsMigration(t *testing.T) {
	app := newHookApp(t)
	const filename = "1820003020_simple_credits.js"
	var old, upgrade core.MigrationsList
	for _, m := range core.AppMigrations.Items() {
		if m.File < filename {
			old.Add(m)
		} else {
			upgrade.Add(m)
		}
	}
	if _, err := core.NewMigrationsRunner(app, old).Up(); err != nil {
		t.Fatal(err)
	}

	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	mkUser := func(email string) *core.Record {
		u := core.NewRecord(users)
		u.SetEmail(email)
		u.SetRandomPassword()
		u.Set("role", "user")
		if err := app.Save(u); err != nil {
			t.Fatal(err)
		}
		return u
	}
	funded := mkUser("funded@example.test")
	trial := mkUser("trial@example.test")

	appsCol, err := app.FindCollectionByNameOrId("apps")
	if err != nil {
		t.Fatal(err)
	}
	relsCol, err := app.FindCollectionByNameOrId("releases")
	if err != nil {
		t.Fatal(err)
	}
	mkApp := func(owner, slug, nib, desired, digest string) *core.Record {
		a := core.NewRecord(appsCol)
		a.Load(map[string]any{
			"owner": owner, "name": slug, "slug": slug,
			"nib_app_id": nib, "volume_id": nib + "-vol",
			"desired_state": desired, "start_state": "on-request", "idle_timeout_ms": 300000,
			"vcpu": 1, "memory_mib": 512, "disk_mib": 2048, "http_port": 8080,
			"executable_name": "server", "health_kind": "tcp", "deployment_seq": 2,
			"crew_enrollment": "fresh",
		})
		if err := app.Save(a); err != nil {
			t.Fatal(err)
		}
		rel := core.NewRecord(relsCol)
		rel.Load(map[string]any{
			"app": a.Id, "sha256": digest, "size_bytes": 4096,
			"s3_key": "releases/" + digest, "created_by": owner,
		})
		if err := app.Save(rel); err != nil {
			t.Fatal(err)
		}
		a.Set("current_release", rel.Id)
		if err := app.Save(a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	aFunded := mkApp(funded.Id, "funded-app", "d-111111111111111", "on-request", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	aTrial := mkApp(trial.Id, "trial-app", "d-222222222222222", "stopped", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")

	for _, q := range []string{
		`INSERT INTO drop_credit_ledger(owner,kind,delta,source) VALUES('` + funded.Id + `','purchase',500000000,'p1')`,
		`UPDATE drop_credit_executions SET offline_mode=1 WHERE app='` + aFunded.Id + `'`,
		`INSERT INTO drop_credit_holds(app,reason,previous_state) VALUES('` + aTrial.Id + `','buffer','on-request')`,
		`INSERT INTO drop_credit_local_deploy(app,seq) VALUES('` + aTrial.Id + `',2)`,
	} {
		if _, err := app.DB().NewQuery(q).Execute(); err != nil {
			t.Fatal(q, err)
		}
	}

	if _, err := core.NewMigrationsRunner(app, upgrade).Up(); err != nil {
		t.Fatal(err)
	}

	// Default overdraft_limit is 500 credits (€5.00).
	var overdraft int64
	if err := app.DB().NewQuery("SELECT overdraft_limit FROM drop_credit_settings WHERE id=1").Row(&overdraft); err != nil || overdraft != 500 {
		t.Fatalf("overdraft_limit = %d, %v", overdraft, err)
	}

	// Previously offline_mode=1 execution is baselined (legacy=1, offline_mode=0).
	var legacy, offlineMode int
	if err := app.DB().NewQuery("SELECT legacy,offline_mode FROM drop_credit_executions WHERE app='" + aFunded.Id + "'").Row(&legacy, &offlineMode); err != nil || legacy != 1 || offlineMode != 0 {
		t.Fatalf("funded execution legacy=%d offline_mode=%d err=%v", legacy, offlineMode, err)
	}

	// Trial app's credit hold was released and its deployment bumped to enable S3.
	trialAfter, err := app.FindRecordById("apps", aTrial.Id)
	if err != nil {
		t.Fatal(err)
	}
	if trialAfter.GetString("desired_state") != "on-request" || trialAfter.GetInt("deployment_seq") != 3 {
		t.Fatalf("trial app after migration: state=%s seq=%d", trialAfter.GetString("desired_state"), trialAfter.GetInt("deployment_seq"))
	}

	// Negative balances now commit cleanly through the ledger trigger and stay
	// unblocked above -overdraft_limit, latch blocked at <= -overdraft_limit,
	// and unblock only when balance > 0.
	if _, err := app.DB().NewQuery("INSERT INTO drop_credit_ledger(owner,app,kind,delta,source) VALUES('" + trial.Id + "','" + aTrial.Id + "','compute',-100000000,'c1')").Execute(); err != nil {
		t.Fatalf("negative ledger debit failed: %v", err)
	}
	var bal int64
	var blocked int
	if err := app.DB().NewQuery("SELECT balance, blocked FROM drop_credit_accounts WHERE owner='" + trial.Id + "'").Row(&bal, &blocked); err != nil || bal != -100000000 || blocked != 0 {
		t.Fatalf("negative balance = %d blocked = %d, %v", bal, blocked, err)
	}
	if _, err := app.DB().NewQuery("INSERT INTO drop_credit_ledger(owner,app,kind,delta,source) VALUES('" + trial.Id + "','" + aTrial.Id + "','s3',-450000000,'s1')").Execute(); err != nil {
		t.Fatalf("overdraft debit failed: %v", err)
	}
	if err := app.DB().NewQuery("SELECT balance, blocked FROM drop_credit_accounts WHERE owner='" + trial.Id + "'").Row(&bal, &blocked); err != nil || bal != -550000000 || blocked != 1 {
		t.Fatalf("blocked balance = %d blocked = %d, %v", bal, blocked, err)
	}
	// Partial top-up leaving balance <= 0 keeps blocked = 1.
	if _, err := app.DB().NewQuery("INSERT INTO drop_credit_ledger(owner,app,kind,delta,source) VALUES('" + trial.Id + "','','purchase',500000000,'p2')").Execute(); err != nil {
		t.Fatalf("partial top-up failed: %v", err)
	}
	if err := app.DB().NewQuery("SELECT balance, blocked FROM drop_credit_accounts WHERE owner='" + trial.Id + "'").Row(&bal, &blocked); err != nil || bal != -50000000 || blocked != 1 {
		t.Fatalf("partial top-up balance = %d blocked = %d, %v", bal, blocked, err)
	}
	// Top-up bringing balance > 0 clears blocked.
	if _, err := app.DB().NewQuery("INSERT INTO drop_credit_ledger(owner,app,kind,delta,source) VALUES('" + trial.Id + "','','purchase',100000000,'p3')").Execute(); err != nil {
		t.Fatalf("positive top-up failed: %v", err)
	}
	if err := app.DB().NewQuery("SELECT balance, blocked FROM drop_credit_accounts WHERE owner='" + trial.Id + "'").Row(&bal, &blocked); err != nil || bal != 50000000 || blocked != 0 {
		t.Fatalf("positive top-up balance = %d blocked = %d, %v", bal, blocked, err)
	}
	// S3 billing state & cutover baseline exist.
	var startDay string
	if err := app.DB().NewQuery("SELECT value FROM drop_usage_state WHERE name='s3_billing_start_day'").Row(&startDay); err != nil || len(startDay) != 10 {
		t.Fatalf("s3_billing_start_day = %q, %v", startDay, err)
	}
	var s3Table int
	if err := app.DB().NewQuery("SELECT COUNT(*) FROM sqlite_schema WHERE name='drop_s3_billing'").Row(&s3Table); err != nil || s3Table != 1 {
		t.Fatalf("drop_s3_billing missing: %d, %v", s3Table, err)
	}

	// Obsolete tables are dropped.
	var leftovers int
	if err := app.DB().NewQuery(`SELECT COUNT(*) FROM sqlite_schema WHERE name IN (
		'drop_offline_grants','drop_credit_pending_compute','drop_credit_resets',
		'drop_credit_local_deploy','drop_credit_comparison','drop_daily_exports',
		'drop_daily_prefix_costs','drop_daily_settlements','drop_daily_grant_charges',
		'drop_export_enrollment','drop_export_legacy_days','drop_export_exceptions',
		'drop_retention','drop_retention_fences','drop_retention_inventory'
	)`).Row(&leftovers); err != nil || leftovers != 0 {
		t.Fatalf("leftover tables = %d, %v", leftovers, err)
	}
}
