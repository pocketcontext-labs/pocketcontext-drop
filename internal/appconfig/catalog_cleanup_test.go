package appconfig

import (
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

func TestCatalogCleanupMigrationWithExistingNodesAndRehearsals(t *testing.T) {
	app := newHookApp(t)
	const filename = "1820002970_catalog_cleanup.js"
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
	for _, stmt := range []string{
		`INSERT INTO nodes(id, email, tokenKey, password, name, host_id, state, pool) VALUES('node11111111111', 'node1@nodes.invalid', 'tok123456789012345678901234567890', 'hash', 'node-a', 'host-a', 'active', 'beta')`,
		`INSERT INTO drop_node_memory(node, at, used_mib, running_vms) VALUES('node11111111111', 1000, 128, 1)`,
		`INSERT INTO drop_node_holdings(node, nib, deployment) VALUES('node11111111111', 'd-app111111111111', 'd-app111111111111-dep-1')`,
		`INSERT INTO drop_legacy_catalog_releases(digest, product, version, size, min_size, published, archived) VALUES('aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'crew', '0.45.4-drop.6', 1024, 1, 1000, 0)`,
		`INSERT INTO drop_official_rehearsals(candidate, baseline, evidence, receipt, actor) VALUES('aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', '', 'ev', '{}', 'owner')`,
	} {
		if _, err := app.DB().NewQuery(stmt).Execute(); err != nil {
			t.Fatalf("seed %s: %v", stmt, err)
		}
	}
	if _, err := core.NewMigrationsRunner(app, upgrade).Up(); err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	var pool string
	if err := app.DB().NewQuery("SELECT pool FROM nodes WHERE id='node11111111111'").Row(&pool); err != nil || pool != "shared" {
		t.Fatalf("pool=%q err=%v; want shared", pool, err)
	}
	for _, tbl := range []string{"drop_official_config", "drop_manifest_uploads", "drop_official_rehearsals", "drop_legacy_catalog_releases"} {
		var n int
		if err := app.DB().NewQuery("SELECT count(*) FROM sqlite_master WHERE type='table' AND name={:n}").Bind(dbx.Params{"n": tbl}).Row(&n); err != nil || n != 0 {
			t.Fatalf("table %s still exists (n=%d err=%v)", tbl, n, err)
		}
	}
	var fk []dbx.NullStringMap
	if err := app.DB().NewQuery("PRAGMA foreign_key_check").All(&fk); err != nil || len(fk) != 0 {
		t.Fatalf("foreign_key_check: %v err=%v", fk, err)
	}
}
