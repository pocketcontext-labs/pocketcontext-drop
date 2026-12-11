package appconfig

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-core/appserver"
)

func TestAppHTTPPortMigration(t *testing.T) {
	app := newHookApp(t)
	const portMigration = "1820001400_app_http_port.js"
	var previous, upgrade core.MigrationsList
	for _, migration := range core.AppMigrations.Items() {
		if migration.File < portMigration {
			previous.Add(migration)
		} else if migration.File == portMigration {
			upgrade.Add(migration)
		}
	}
	if _, err := core.NewMigrationsRunner(app, previous).Up(); err != nil {
		t.Fatal(err)
	}

	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	owner := core.NewRecord(users)
	owner.SetEmail("owner@example.test")
	owner.SetRandomPassword()
	owner.Set("role", "admin")
	if err := app.Save(owner); err != nil {
		t.Fatal(err)
	}
	apps, err := app.FindCollectionByNameOrId("apps")
	if err != nil {
		t.Fatal(err)
	}
	record := core.NewRecord(apps)
	record.Load(map[string]any{
		"owner": owner.Id, "name": "Existing app", "slug": "existing-app",
		"nib_app_id": "d-aaaaaaaaaaaaaaa", "volume_id": "d-aaaaaaaaaaaaaaa-vol",
		"desired_state": "stopped", "start_state": "running", "idle_timeout_ms": 300000,
		"vcpu": 1, "memory_mib": 512, "disk_mib": 1024, "http_port": 8080,
		"executable_name": "server", "health_kind": "tcp", "deployment_seq": 2,
	})
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
	record, err = app.FindRecordById("apps", record.Id)
	if err != nil {
		t.Fatal(err)
	}
	before := record.FieldsData()
	record.Set("http_port", 80)
	if err := app.Validate(record); err == nil {
		t.Fatal("pre-upgrade schema accepted port 80")
	}

	if _, err := core.NewMigrationsRunner(app, upgrade).Up(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := app.FindRecordById("apps", record.Id)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, upgraded.FieldsData()) {
		t.Fatal("migration changed the existing app")
	}
	upgraded.Set("http_port", 80)
	if err := app.Save(upgraded); err != nil {
		t.Fatalf("saving port 80 after upgrade: %v", err)
	}
}

func migrationsDB(t *testing.T, files ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if files == nil {
		if _, err := db.Exec("CREATE TABLE other(id)"); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if _, err := db.Exec("CREATE TABLE _migrations(file TEXT PRIMARY KEY, applied INTEGER)"); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if _, err := db.Exec("INSERT INTO _migrations VALUES (?, 0)", f); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// TestCheckDatabaseRefusesOtherReleases: a database whose schema came from
// migrations this release does not ship, such as one of another product or an
// earlier schema, is refused before PocketBase
// opens it; a new or current database is accepted.
func TestCheckDatabaseRefusesOtherReleases(t *testing.T) {
	appMigrations := core.AppMigrations.Items()
	if len(appMigrations) == 0 {
		t.Fatal("no compiled app migrations")
	}
	var current []string
	for _, m := range core.SystemMigrations.Items() {
		current = append(current, m.File) // PocketBase's own migrations are Go
	}
	for _, m := range appMigrations {
		current = append(current, m.File)
	}
	for name, path := range map[string]string{
		"empty":   migrationsDB(t),
		"current": migrationsDB(t, current...),
	} {
		if err := Runtime.CheckDatabase(path, "project.db"); err != nil {
			t.Errorf("%s database refused: %v", name, err)
		}
	}
	for name, files := range map[string][]string{
		"other schema": {"1800000000_users.js"},
		"newer":        append(append([]string{}, current...), "1890000000_more.js"),
		"foreign go":   {"1000000000_other.go"},
	} {
		err := Runtime.CheckDatabase(migrationsDB(t, files...), "project.db")
		if !errors.Is(err, appserver.ErrEarlierRelease) {
			t.Errorf("%s database accepted: %v", name, err)
			continue
		}
		if !strings.Contains(err.Error(), "different "+Identity.DisplayName+" release") {
			t.Errorf("%s: unclear refusal: %v", name, err)
		}
	}
}

func TestCreditNativePricingMigration(t *testing.T) {
	app := newHookApp(t)
	const targetMigration = "1820003150_credit_native_pricing.js"
	var previous, upgrade core.MigrationsList
	for _, migration := range core.AppMigrations.Items() {
		if migration.File < targetMigration {
			previous.Add(migration)
		} else if migration.File == targetMigration {
			upgrade.Add(migration)
		}
	}
	if _, err := core.NewMigrationsRunner(app, previous).Up(); err != nil {
		t.Fatal(err)
	}

	// Seed pre-migration custom domain, backup meter, and custom markup.
	if _, err := app.DB().NewQuery(`UPDATE drop_credit_settings SET markup_ppm=1250000, eur_per_usd_ppm=1000000, custom_domain_monthly_euro_cents=100 WHERE id=1`).Execute(); err != nil {
		t.Fatal(err)
	}
	users, _ := app.FindCollectionByNameOrId("users")
	owner := core.NewRecord(users)
	owner.SetEmail("mig-owner@example.test")
	owner.SetRandomPassword()
	owner.Set("role", "user")
	if err := app.Save(owner); err != nil {
		t.Fatal(err)
	}
	apps, _ := app.FindCollectionByNameOrId("apps")
	rec := core.NewRecord(apps)
	rec.Load(map[string]any{
		"owner": owner.Id, "name": "Mig App", "slug": "mig-app",
		"nib_app_id": "d-bbbbbbbbbbbbbbb", "volume_id": "d-bbbbbbbbbbbbbbb-vol",
		"desired_state": "stopped", "start_state": "running", "idle_timeout_ms": 300000,
		"vcpu": 1, "memory_mib": 512, "disk_mib": 1024, "http_port": 8080,
		"executable_name": "server", "health_kind": "tcp", "deployment_seq": 1,
	})
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB().NewQuery(`INSERT INTO drop_custom_domains(id,app,owner,hostname,state,dcv_method,price_euro_cents,provider_cost_euro_cents)
		VALUES('cdmig0000000001', '` + rec.Id + `', '` + owner.Id + `', 'app.mig.example', 'active', 'txt', 100, 10)`).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB().NewQuery(`INSERT INTO drop_backups(id,owner,app,source_app,name,release_sha,multiplier,state,created)
		VALUES('bakmig000000001', '` + owner.Id + `', '` + rec.Id + `', 'src', 'Mig', 'sha', 1, 'ready', 1700000000)`).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB().NewQuery(`INSERT INTO drop_backup_meter(backup,ready_at,through,markup,exchange,price)
		VALUES('bakmig000000001', 1700000000, 1700000000, 2500000, 1000000, 10000)`).Execute(); err != nil {
		t.Fatal(err)
	}

	if _, err := core.NewMigrationsRunner(app, upgrade).Up(); err != nil {
		t.Fatalf("upgrade failed: %v", err)
	}

	// Verify backfilled native microcredit tariffs.
	var compute, s3a, s3b, egress, storage, backup, domain int64
	if err := app.DB().NewQuery(`SELECT
		compute_microcredits_per_unit_hour,
		s3_class_a_microcredits_per_1k,
		s3_class_b_microcredits_per_1k,
		s3_egress_microcredits_per_gib,
		s3_storage_microcredits_per_gib_month,
		backup_microcredits_per_gib_month,
		custom_domain_daily_microcredits
		FROM drop_credit_settings WHERE id=1`).Row(&compute, &s3a, &s3b, &egress, &storage, &backup, &domain); err != nil {
		t.Fatal(err)
	}
	if compute != 1_000_000 || s3a != 625_000 || s3b != 50_000 || egress != 11_250_000 || storage != 2_875_000 || backup != 2_875_000 || domain != 4_000_000 {
		t.Fatalf("unexpected backfilled tariffs: compute=%d s3a=%d s3b=%d egress=%d storage=%d backup=%d domain=%d", compute, s3a, s3b, egress, storage, backup, domain)
	}
	var domDaily int64
	if err := app.DB().NewQuery(`SELECT daily_microcredits FROM drop_custom_domains WHERE id='cdmig0000000001'`).Row(&domDaily); err != nil || domDaily != 4_000_000 {
		t.Fatalf("custom domain daily_microcredits = %d, err=%v", domDaily, err)
	}
	var bakRate int64
	if err := app.DB().NewQuery(`SELECT microcredits_per_gib_month FROM drop_backup_meter WHERE backup='bakmig000000001'`).Row(&bakRate); err != nil || bakRate != 5_750_000 {
		t.Fatalf("backup meter rate = %d, want 5750000 (err=%v)", bakRate, err)
	}
	var carryCount int
	if err := app.DB().NewQuery(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='drop_custom_domain_carry'`).Row(&carryCount); err != nil || carryCount != 0 {
		t.Fatalf("expected drop_custom_domain_carry dropped, count=%d err=%v", carryCount, err)
	}
}
