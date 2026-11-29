package appconfig

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func TestRetireLegacyStorageMigration(t *testing.T) {
	app := newHookApp(t)
	const filename = "1820002950_retire_request_accounting.js"
	var old, upgrade core.MigrationsList
	for _, m := range core.AppMigrations.Items() {
		if m.File < filename {
			old.Add(m)
		} else if m.File == filename {
			upgrade.Add(m)
		}
	}
	if _, err := core.NewMigrationsRunner(app, old).Up(); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO drop_storage_reservations(token,owner,app,node,deployment,class,byte_limit,held,state,paid,markup,exchange,price,created)
		 VALUES('r1','owner','app','node','dep','write',10,25,'pending',0,1,1,1,unixepoch(date('now','-2 days'))),
		 ('r2','owner','app','node','dep','write',10,0,'observed',15,1,1,1,unixepoch(date('now','-1 day')))`,
		`INSERT INTO drop_credit_s3_receipts VALUES('receipt')`,
		`INSERT INTO drop_credit_s3_carry VALUES('app','1/3')`,
		`INSERT INTO drop_legacy_reservation_intervals VALUES('historical','app',date('now','-5 days'),date('now','-3 days'))`,
	} {
		if _, err := app.DB().NewQuery(q).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := core.NewMigrationsRunner(app, upgrade).Up(); err != nil {
		t.Fatal(err)
	}
	check := func(q string, want int) {
		t.Helper()
		var got int
		if err := app.DB().NewQuery(q).Row(&got); err != nil || got != want {
			t.Fatalf("%s = %d (want %d), %v", q, got, want, err)
		}
	}
	check("SELECT count(*) FROM sqlite_schema WHERE name IN ('drop_storage_reservations','drop_legacy_reservation_intervals','drop_credit_s3_receipts','drop_credit_s3_carry','drop_mark_legacy_finish','drop_mark_legacy_reserve')", 0)
	check("SELECT count(*) FROM drop_export_legacy_days WHERE app='app'", 6)
	check("SELECT CAST(value AS INTEGER) FROM drop_usage_state WHERE name='retired-s3-hold:owner'", 25)
}
