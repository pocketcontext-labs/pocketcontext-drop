package dropmigrations

import (
	"errors"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

func init() {
	// 26. 1820002580_archive_provenance.js
	core.AppMigrations.Register(func(app core.App) error {
		releases, err := app.FindCollectionByNameOrId("releases")
		if err != nil {
			return err
		}
		releases.Fields.Add(
			&core.TextField{Name: "archive_sha256", Max: 64},
			&core.TextField{Name: "executable_sha256", Max: 64},
			&core.TextField{Name: "executable_path", Max: 1024},
		)
		return app.Save(releases)
	}, noRollback("Restore a backup to roll back."), "1820002580_archive_provenance.js")

	// 27. 1820002590_private_setup.js
	core.AppMigrations.Register(func(app core.App) error {
		reports, err := app.FindCollectionByNameOrId("node_reports")
		if err != nil {
			return err
		}
		reports.Fields.Add(&core.JSONField{Name: "first_run", MaxSize: 1536, Hidden: true})
		return app.Save(reports)
	}, noRollback("Restore the database backup to roll back."), "1820002590_private_setup.js")

	// 28. 1820002610_credit_buffer.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`UPDATE drop_credit_accounts SET trial_seconds=3600
    WHERE balance=0 AND EXISTS(SELECT 1 FROM drop_credit_holds h JOIN apps a ON a.id=h.app WHERE a.owner=drop_credit_accounts.owner)`,
			"UPDATE drop_credit_accounts SET trial_seconds=0 WHERE paid=1 AND balance>0",
		)
	}, noRollback("Restore the pre-upgrade backup to roll back shared credit buffers."), "1820002610_credit_buffer.js")

	// 29. 1820002620_storage_budget.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_storage_reservations(
    token TEXT PRIMARY KEY, owner TEXT NOT NULL, app TEXT NOT NULL, node TEXT NOT NULL,
    deployment TEXT NOT NULL, class TEXT NOT NULL, byte_limit INTEGER NOT NULL, held INTEGER NOT NULL,
    state TEXT NOT NULL, paid INTEGER NOT NULL DEFAULT 0, markup INTEGER NOT NULL, exchange INTEGER NOT NULL, price INTEGER NOT NULL,
    created INTEGER NOT NULL DEFAULT(unixepoch()))`,
			"CREATE INDEX drop_storage_reserved ON drop_storage_reservations(owner,held) WHERE held>0",
			"CREATE INDEX drop_storage_pending ON drop_storage_reservations(created) WHERE state='pending'",
		)
	}, noRollback("Restore the pre-upgrade backup to roll back storage reservations."), "1820002620_storage_budget.js")

	// 30. 1820002630_compute_pending.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"CREATE TABLE drop_credit_resets(owner TEXT PRIMARY KEY, at INTEGER NOT NULL)",
			`CREATE TABLE drop_credit_pending_compute(source TEXT PRIMARY KEY, owner TEXT NOT NULL,
    app TEXT NOT NULL, at INTEGER NOT NULL, seconds INTEGER NOT NULL CHECK(seconds>0), units INTEGER NOT NULL CHECK(units BETWEEN 1 AND 16))`,
			"CREATE INDEX drop_credit_pending_owner ON drop_credit_pending_compute(owner,at,source)",
		)
	}, noRollback("Restore the pre-upgrade backup to roll back pending compute accounting."), "1820002630_compute_pending.js")

	// 31. 1820002640_official.js
	core.AppMigrations.Register(func(app core.App) error {
		if err := execAll(app,
			"CREATE TABLE drop_official_config (id INTEGER PRIMARY KEY CHECK(id=1), enabled INTEGER NOT NULL DEFAULT 0)",
			"INSERT INTO drop_official_config(id) VALUES(1)",
			`CREATE TABLE drop_official_releases (
    digest TEXT PRIMARY KEY, product TEXT NOT NULL CHECK(product IN ('crew','atlas')), version TEXT NOT NULL,
    size INTEGER NOT NULL, min_size INTEGER NOT NULL CHECK(min_size BETWEEN 1 AND 8), published INTEGER NOT NULL DEFAULT 0, UNIQUE(product,version))`,
			`CREATE TABLE drop_official_uploads (token_hash TEXT PRIMARY KEY, owner TEXT NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
    product TEXT NOT NULL, version TEXT NOT NULL, expires_at INTEGER NOT NULL)`,
			`CREATE TABLE drop_official_rehearsals(candidate TEXT NOT NULL REFERENCES drop_official_releases(digest),baseline TEXT NOT NULL,
    evidence TEXT NOT NULL, receipt TEXT NOT NULL, actor TEXT NOT NULL, PRIMARY KEY(candidate,baseline,evidence))`,
		); err != nil {
			return err
		}
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.Add(
			&core.TextField{Name: "official_product", Hidden: true, Max: 16},
			&core.TextField{Name: "official_target", Hidden: true, Max: 64},
			&core.TextField{Name: "official_installed", Hidden: true, Max: 64},
			&core.TextField{Name: "official_version", Hidden: true, Max: 80},
			&core.NumberField{Name: "official_minimum", Hidden: true, OnlyInt: true, Min: f64(0), Max: f64(8)},
		)
		return app.Save(apps)
	}, noRollback("Restore the database backup to roll back."), "1820002640_official.js")

	// 32. 1820002650_workspace_deletion.js
	core.AppMigrations.Register(func(app core.App) error {
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.Add(&core.BoolField{Name: "deleting", Hidden: true})
		listRule := ""
		if apps.ListRule != nil {
			listRule = *apps.ListRule
		}
		viewRule := ""
		if apps.ViewRule != nil {
			viewRule = *apps.ViewRule
		}
		apps.ListRule = types.Pointer("(" + listRule + ") && deleting = false")
		apps.ViewRule = types.Pointer("(" + viewRule + ") && deleting = false")
		if err := app.Save(apps); err != nil {
			return err
		}
		return execAll(app, "UPDATE apps SET deleting = true WHERE id IN (SELECT app FROM drop_app_deletions)")
	}, noRollback("Restore the database backup to roll back."), "1820002650_workspace_deletion.js")

	// 33. 1820002660_developer_accounts.js
	core.AppMigrations.Register(func(app core.App) error {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		users.Fields.Add(&core.BoolField{Name: "developer"})
		return app.Save(users)
	}, noRollback("Restore the database backup to roll back."), "1820002660_developer_accounts.js")

	// 34. 1820002680_developer_apps.js
	core.AppMigrations.Register(func(app core.App) error {
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.Add(
			&core.BoolField{Name: "developer_private"},
			&core.TextField{Name: "private_release_master", Hidden: true, Max: 64},
		)
		if err := app.Save(apps); err != nil {
			return err
		}
		if err := execAll(app,
			"CREATE TABLE drop_private_slugs (slug TEXT PRIMARY KEY)",
			`CREATE TRIGGER drop_private_slug_guard BEFORE INSERT ON apps
    WHEN EXISTS(SELECT 1 FROM drop_private_slugs WHERE slug=NEW.slug)
      OR (NEW.developer_private=1 AND EXISTS(SELECT 1 FROM drop_app_deletions WHERE slug=NEW.slug))
    BEGIN SELECT RAISE(ABORT,'Retired hostname'); END`,
			`CREATE TRIGGER drop_private_slug_reserve AFTER INSERT ON apps WHEN NEW.developer_private=1
    BEGIN INSERT INTO drop_private_slugs VALUES (NEW.slug); END`,
		); err != nil {
			return err
		}
		releases, err := app.FindCollectionByNameOrId("releases")
		if err != nil {
			return err
		}
		releases.Fields.Add(&core.JSONField{Name: "private_manifest", Hidden: true, MaxSize: 16384})
		return app.Save(releases)
	}, noRollback("Restore a backup to roll back private developer apps."), "1820002680_developer_apps.js")

	// 35. 1820002690_private_ingress.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"CREATE TABLE drop_private_keys (app TEXT PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE, seed BLOB NOT NULL CHECK (length(seed)=32))",
			"CREATE TABLE drop_private_testers (app TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE, account TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE, PRIMARY KEY(app, account))",
			"CREATE INDEX idx_private_testers_account ON drop_private_testers(account)",
			"INSERT INTO drop_private_keys SELECT id, randomblob(32) FROM apps WHERE developer_private=1",
			"CREATE TRIGGER drop_private_key_create AFTER INSERT ON apps WHEN NEW.developer_private=1 BEGIN INSERT INTO drop_private_keys VALUES (NEW.id,randomblob(32)); END",
			"CREATE TRIGGER drop_private_key_enable AFTER UPDATE OF developer_private ON apps WHEN NEW.developer_private=1 AND OLD.developer_private=0 BEGIN INSERT INTO drop_private_keys VALUES (NEW.id,randomblob(32)); END",
		)
	}, noRollback("Restore a backup to roll back private app access."), "1820002690_private_ingress.js")

	// 36. 1820002700_private_visibility.js
	core.AppMigrations.Register(func(app core.App) error {
		if err := restrictRules(app, "apps", "developer_private = false || owner = @request.auth.id"); err != nil {
			return err
		}
		visibleApp := "app.developer_private = false || app.owner = @request.auth.id"
		for _, name := range []string{"releases", "app_secret_names", "app_usage_hourly", "app_usage_daily"} {
			if err := restrictRules(app, name, visibleApp); err != nil {
				return err
			}
		}
		if err := restrictRules(app, "node_reports", "app = '' || "+visibleApp); err != nil {
			return err
		}
		if err := restrictRules(app, "placements", "@request.auth.collectionName = 'nodes' || "+visibleApp); err != nil {
			return err
		}
		events, err := app.FindCollectionByNameOrId("events")
		if err != nil {
			return err
		}
		events.Fields.Add(&core.TextField{Name: "private_owner", Max: 15, Hidden: true})
		if err := app.Save(events); err != nil {
			return err
		}
		if err := execAll(app, "UPDATE events SET private_owner=(SELECT owner FROM apps WHERE id=events.app) WHERE app IN (SELECT id FROM apps WHERE developer_private=1)"); err != nil {
			return err
		}
		if err := restrictRules(app, "events", "private_owner = '' || private_owner = @request.auth.id"); err != nil {
			return err
		}
		return execAll(app,
			"ALTER TABLE drop_app_deletions ADD COLUMN developer_private INTEGER NOT NULL DEFAULT 0",
			"UPDATE drop_app_deletions SET developer_private=1 WHERE app IN (SELECT id FROM apps WHERE developer_private=1)",
		)
	}, noRollback("Restore the database backup to roll back."), "1820002700_private_visibility.js")

	// 37. 1820002710_archive_official.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app, "ALTER TABLE drop_official_releases ADD COLUMN archived INTEGER NOT NULL DEFAULT 0 CHECK(archived IN (0,1))")
	}, noRollback("Restore the database backup to roll back."), "1820002710_archive_official.js")

	// 38. 1820002720_node_memory.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_node_memory (
    node TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    at INTEGER NOT NULL, used_mib INTEGER NOT NULL, running_vms INTEGER NOT NULL,
    PRIMARY KEY(node, at)
  ) WITHOUT ROWID`,
			"CREATE INDEX drop_node_memory_at ON drop_node_memory(at)",
		)
	}, func(app core.App) error {
		return execAll(app, "DROP TABLE drop_node_memory")
	}, "1820002720_node_memory.js")

	// 39. 1820002730_volume_usage.js
	core.AppMigrations.Register(func(app core.App) error {
		reports, err := app.FindCollectionByNameOrId("node_reports")
		if err != nil {
			return err
		}
		reports.Fields.Add(&core.JSONField{Name: "volume_usage", MaxSize: 256})
		return app.Save(reports)
	}, noRollback("Restore the database backup to roll back."), "1820002730_volume_usage.js")

	// 40. 1820002740_workspace_resize.js
	core.AppMigrations.Register(func(app core.App) error {
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.Add(&core.JSONField{Name: "local_resize", MaxSize: 1024, Hidden: true})
		return app.Save(apps)
	}, noRollback("Restore the database backup to roll back."), "1820002740_workspace_resize.js")

	// 41. 1820002750_exclusive_roles.js
	core.AppMigrations.Register(func(app core.App) error {
		owned, err := app.FindRecordsByFilter("apps", "developer_private = true && owner.role = 'admin'", "", 1, 0)
		if err != nil {
			return err
		}
		if len(owned) > 0 {
			return errors.New("A private app belongs to an admin. Resolve its ownership under a separate developer account and retry the migration.")
		}
		if err := execAll(app,
			"UPDATE drop_private_keys SET seed=randomblob(32) WHERE app IN (SELECT t.app FROM drop_private_testers t JOIN users u ON u.id=t.account WHERE u.role='admin')",
			"DELETE FROM drop_private_testers WHERE account IN (SELECT id FROM users WHERE role='admin')",
		); err != nil {
			return err
		}
		for _, name := range []string{"users", "invites"} {
			c, err := app.FindCollectionByNameOrId(name)
			if err != nil {
				return err
			}
			c.Fields.GetByName("role").(*core.SelectField).Values = []string{"user", "developer", "admin"}
			if err := app.Save(c); err != nil {
				return err
			}
		}
		if err := execAll(app, "UPDATE users SET role = 'developer' WHERE role = 'user' AND developer = 1"); err != nil {
			return err
		}
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		users.Fields.RemoveByName("developer")
		return app.Save(users)
	}, noRollback("Restore the database backup to roll back."), "1820002750_exclusive_roles.js")

	// 42. 1820002760_catalog_submissions.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app, `CREATE TABLE drop_catalog_submissions (
    release TEXT PRIMARY KEY REFERENCES releases(id) ON DELETE CASCADE,
    submitted_by TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    product TEXT NOT NULL CHECK(product IN ('crew','atlas')),
    version TEXT NOT NULL, digest TEXT NOT NULL,
    disclosure_approved_by TEXT NOT NULL DEFAULT '',
    submitted_at INTEGER NOT NULL DEFAULT (unixepoch()),
    accepted INTEGER NOT NULL DEFAULT 0 CHECK(accepted IN (0,1))
  )`)
	}, noRollback("Restore the database backup to roll back catalog submissions."), "1820002760_catalog_submissions.js")

	// 43. 1820002770_billing_deferred_deployment.js
	core.AppMigrations.Register(func(app core.App) error {
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.Add(&core.NumberField{Name: "billing_deferred_seq", OnlyInt: true, Min: f64(0), Hidden: true})
		return app.Save(apps)
	}, noRollback("Restore the database backup to roll back."), "1820002770_billing_deferred_deployment.js")

	// 44. 1820002780_catalog_prefixes.js
	core.AppMigrations.Register(func(app core.App) error {
		if err := execAll(app,
			"CREATE TABLE drop_official_products (product TEXT PRIMARY KEY, prefix TEXT NOT NULL UNIQUE CHECK(prefix != 'dev' AND prefix NOT LIKE 'dev-%'))",
			"INSERT INTO drop_official_products VALUES ('crew','crew'), ('atlas','atlas')",
			"CREATE TEMP TABLE saved_rehearsals AS SELECT * FROM drop_official_rehearsals",
			"DROP TABLE drop_official_rehearsals",
			`CREATE TABLE catalog_releases_new (
    digest TEXT PRIMARY KEY, product TEXT NOT NULL, version TEXT NOT NULL,
    size INTEGER NOT NULL, min_size INTEGER NOT NULL CHECK(min_size BETWEEN 1 AND 8),
    published INTEGER NOT NULL DEFAULT 0, archived INTEGER NOT NULL DEFAULT 0 CHECK(archived IN (0,1)), UNIQUE(product,version))`,
			"INSERT INTO catalog_releases_new(rowid,digest,product,version,size,min_size,published,archived) SELECT rowid,digest,product,version,size,min_size,published,archived FROM drop_official_releases",
			"DROP TABLE drop_official_releases",
			"ALTER TABLE catalog_releases_new RENAME TO drop_official_releases",
			`CREATE TABLE drop_official_rehearsals(candidate TEXT NOT NULL REFERENCES drop_official_releases(digest),baseline TEXT NOT NULL,
    evidence TEXT NOT NULL, receipt TEXT NOT NULL, actor TEXT NOT NULL, PRIMARY KEY(candidate,baseline,evidence))`,
			"INSERT INTO drop_official_rehearsals SELECT * FROM saved_rehearsals",
			"DROP TABLE saved_rehearsals",
			`CREATE TABLE catalog_submissions_new (
    release TEXT PRIMARY KEY REFERENCES releases(id) ON DELETE CASCADE,
    submitted_by TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    product TEXT NOT NULL, version TEXT NOT NULL, digest TEXT NOT NULL,
    disclosure_approved_by TEXT NOT NULL DEFAULT '',
    submitted_at INTEGER NOT NULL DEFAULT (unixepoch()),
    accepted INTEGER NOT NULL DEFAULT 0 CHECK(accepted IN (0,1)))`,
			"INSERT INTO catalog_submissions_new SELECT * FROM drop_catalog_submissions",
			"DROP TABLE drop_catalog_submissions",
			"ALTER TABLE catalog_submissions_new RENAME TO drop_catalog_submissions",
		); err != nil {
			return err
		}
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.GetByName("official_product").(*core.TextField).Max = 32
		return app.Save(apps)
	}, noRollback("Restore the database backup to roll back catalog prefixes."), "1820002780_catalog_prefixes.js")

	// 45. 1820002790_private_builds.js
	core.AppMigrations.Register(func(app core.App) error {
		if err := execAll(app, `CREATE TABLE drop_private_build_links (
    owner TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE, account_key TEXT NOT NULL, expires_at INTEGER NOT NULL
  )`); err != nil {
			return err
		}
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.Add(&core.BoolField{Name: "private_tiered", Hidden: true})
		return app.Save(apps)
	}, noRollback("Restore the database backup to roll back."), "1820002790_private_builds.js")

	// 46. 1820002800_owner_only_private_apps.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"UPDATE drop_private_keys SET seed=randomblob(32) WHERE app IN (SELECT app FROM drop_private_testers)",
			"DROP TABLE drop_private_testers",
		)
	}, noRollback("Restore a database backup to roll back."), "1820002800_owner_only_private_apps.js")

	// 47. 1820002810_platform_backups.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"CREATE TABLE drop_backup_policies (app TEXT PRIMARY KEY REFERENCES apps(id) ON DELETE CASCADE, next_at INTEGER NOT NULL)",
			`CREATE TABLE drop_backups (
      id TEXT PRIMARY KEY, owner TEXT NOT NULL, app TEXT NOT NULL, source_app TEXT NOT NULL, name TEXT NOT NULL,
      release_sha TEXT NOT NULL, multiplier INTEGER NOT NULL, state TEXT NOT NULL, created INTEGER NOT NULL,
      sha256 TEXT NOT NULL DEFAULT '', bytes INTEGER NOT NULL DEFAULT 0)`,
			"CREATE INDEX drop_backups_owner ON drop_backups(owner,created DESC)",
			`CREATE TABLE drop_backup_jobs (id TEXT PRIMARY KEY, backup_id TEXT NOT NULL REFERENCES drop_backups(id) ON DELETE CASCADE,
      kind TEXT NOT NULL, target TEXT NOT NULL, node TEXT NOT NULL, instance_id TEXT NOT NULL, state TEXT NOT NULL, error TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL)`,
			"CREATE UNIQUE INDEX drop_backup_jobs_active ON drop_backup_jobs(target) WHERE state='pending'",
			"CREATE INDEX drop_backup_jobs_node ON drop_backup_jobs(node,state)",
		)
	}, noRollback("Restore the control-plane database backup to roll back."), "1820002810_platform_backups.js")

	// 48. 1820002820_backup_billing.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_backup_meter (
    backup TEXT PRIMARY KEY REFERENCES drop_backups(id) ON DELETE CASCADE,
    ready_at INTEGER NOT NULL, through INTEGER NOT NULL, markup INTEGER NOT NULL, exchange INTEGER NOT NULL, price INTEGER NOT NULL)`,
			"CREATE INDEX drop_backup_meter_due ON drop_backup_meter(through)",
			"CREATE TABLE drop_backup_carry(owner TEXT PRIMARY KEY, fraction TEXT NOT NULL)",
			`CREATE TRIGGER drop_backup_begin_billing AFTER UPDATE OF state ON drop_backups
    WHEN NEW.state='ready' AND OLD.state='pending' BEGIN
    INSERT INTO drop_backup_meter SELECT NEW.id,unixepoch(),unixepoch(),markup_ppm,eur_per_usd_ppm,euro_micros_per_credit FROM drop_credit_settings WHERE id=1;
    END`,
			`INSERT INTO drop_backup_meter SELECT b.id,unixepoch(),unixepoch(),s.markup_ppm,s.eur_per_usd_ppm,s.euro_micros_per_credit
    FROM drop_backups b CROSS JOIN drop_credit_settings s WHERE b.state='ready' AND s.id=1`,
		)
	}, noRollback("Restore the control-plane database backup to roll back."), "1820002820_backup_billing.js")

	// 49. 1820002830_catalog_sources.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"CREATE TABLE drop_source_submissions(commit_url TEXT PRIMARY KEY, submitted_by TEXT NOT NULL, submitted_at INTEGER NOT NULL DEFAULT(unixepoch()))",
			"DELETE FROM drop_official_uploads",
			"ALTER TABLE drop_official_uploads ADD COLUMN commit_url TEXT NOT NULL DEFAULT ''",
			"ALTER TABLE drop_official_releases RENAME TO drop_legacy_catalog_releases",
			`CREATE TABLE drop_official_releases(digest TEXT PRIMARY KEY,product TEXT NOT NULL,version TEXT NOT NULL,
    size INTEGER NOT NULL,min_size INTEGER NOT NULL CHECK(min_size BETWEEN 1 AND 8),published INTEGER NOT NULL DEFAULT 0,
    archived INTEGER NOT NULL DEFAULT 0, commit_url TEXT NOT NULL DEFAULT '', built_by TEXT NOT NULL DEFAULT '', UNIQUE(product,version))`,
			`INSERT INTO drop_official_releases(digest,product,version,size,min_size,published,archived)
    SELECT digest,product,version,size,min_size,published,archived FROM drop_legacy_catalog_releases WHERE published>0`,
			"CREATE TABLE drop_upgrade_sources(candidate TEXT NOT NULL REFERENCES drop_official_releases(digest), baseline TEXT NOT NULL REFERENCES drop_official_releases(digest), PRIMARY KEY(candidate,baseline))",
			`INSERT OR IGNORE INTO drop_upgrade_sources SELECT h.candidate,h.baseline FROM drop_official_rehearsals h
    JOIN drop_official_releases c ON c.digest=h.candidate JOIN drop_official_releases b ON b.digest=h.baseline`,
		)
	}, noRollback("Restore the pre-upgrade backup to roll back catalog submissions."), "1820002830_catalog_sources.js")

	// 50. 1820002840_customer_credit_accounts.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"DROP TRIGGER drop_credit_create",
			`CREATE TRIGGER drop_credit_create AFTER INSERT ON users
    WHEN NEW.role IN ('user','developer') OR NEW.email='account@drop.invalid' BEGIN
      INSERT INTO drop_credit_accounts(owner) VALUES(NEW.id);
      INSERT INTO drop_credit_ledger(owner,kind,delta,source)
        SELECT NEW.id,'adjustment',starting*1000000,'initial:'||NEW.id FROM drop_credit_settings WHERE starting>0;
    END`,
			`DELETE FROM drop_credit_accounts WHERE owner IN (SELECT id FROM users WHERE role='admin' AND email!='account@drop.invalid')
    AND balance=0 AND NOT EXISTS (SELECT 1 FROM apps WHERE apps.owner=drop_credit_accounts.owner)
    AND NOT EXISTS (SELECT 1 FROM drop_credit_ledger WHERE drop_credit_ledger.owner=drop_credit_accounts.owner)`,
		)
	}, noRollback("Restore the pre-upgrade backup."), "1820002840_customer_credit_accounts.js")
}
