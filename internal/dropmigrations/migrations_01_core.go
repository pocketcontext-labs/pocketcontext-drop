package dropmigrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

func init() {
	// 1. 1810000000_users.js
	core.AppMigrations.Register(func(app core.App) error {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		users.ListRule = nil
		users.ViewRule = types.Pointer("id = @request.auth.id")
		users.CreateRule = nil
		users.UpdateRule = nil
		users.DeleteRule = nil
		users.ManageRule = nil
		users.AuthRule = types.Pointer("")
		users.PasswordAuth.Enabled = true
		users.PasswordAuth.IdentityFields = []string{"email"}
		users.OAuth2.Enabled = false
		users.OTP.Enabled = false
		users.MFA.Enabled = false
		users.AuthToken.Duration = 604800
		users.AuthAlert.Enabled = false
		return app.Save(users)
	}, noRollback("Account policy rollback requires a deliberate backup restore."), "1810000000_users.js")

	// 2. 1820000000_drop_users.js
	core.AppMigrations.Register(func(app core.App) error {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		signedIn := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false"
		users.Fields.Add(
			&core.SelectField{Name: "role", Values: []string{"admin", "user"}, MaxSelect: 1, Required: true},
			&core.NumberField{Name: "app_quota", Min: f64(0), Max: f64(100), OnlyInt: true},
			&core.BoolField{Name: "suspended"},
			&core.RelationField{Name: "invited_by", CollectionId: users.Id, MaxSelect: 1, CascadeDelete: false},
		)
		users.ListRule = nil
		users.ViewRule = types.Pointer(signedIn + " && id = @request.auth.id")
		users.CreateRule = nil
		users.UpdateRule = nil
		users.DeleteRule = nil
		users.ManageRule = nil
		users.AuthRule = types.Pointer("suspended = false")
		if err := app.Save(users); err != nil {
			return err
		}
		return execAll(app,
			"UPDATE users SET role = 'user', app_quota = 3 WHERE role = ''",
			"UPDATE users SET role = 'admin' WHERE LOWER(email) = 'account@drop.invalid'",
		)
	}, noRollback("Account policy rollback requires a deliberate backup restore."), "1820000000_drop_users.js")

	// 3. 1820000100_invites.js
	core.AppMigrations.Register(func(app core.App) error {
		admin := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && @request.auth.role = 'admin'"
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		col := core.NewBaseCollection("invites")
		col.ListRule = types.Pointer(admin)
		col.ViewRule = types.Pointer(admin)
		col.Fields.Add(
			&core.TextField{Name: "email", Required: true, Max: 254},
			&core.TextField{Name: "email_lower", Required: true, Max: 254},
			&core.SelectField{Name: "role", Required: true, Values: []string{"admin", "user"}, MaxSelect: 1},
			&core.NumberField{Name: "app_quota", Min: f64(0), Max: f64(100), OnlyInt: true},
			&core.RelationField{Name: "invited_by", Required: true, CollectionId: users.Id, MaxSelect: 1, CascadeDelete: false},
			&core.DateField{Name: "expires_at", Required: true},
			&core.DateField{Name: "used_at"},
			&core.RelationField{Name: "used_by", CollectionId: users.Id, MaxSelect: 1, CascadeDelete: false},
			&core.DateField{Name: "revoked_at"},
			&core.AutodateField{Name: "created", OnCreate: true},
			&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
		)
		col.Indexes = types.JSONArray[string]{
			"CREATE UNIQUE INDEX idx_invites_open ON invites (email_lower) WHERE used_at = '' AND revoked_at = ''",
			"CREATE INDEX idx_invites_created ON invites (created)",
			"CREATE INDEX idx_invites_used_by ON invites (used_by)",
		}
		return app.Save(col)
	}, deleteCollection("invites"), "1820000100_invites.js")

	// 4. 1820000200_apps.js
	core.AppMigrations.Register(func(app core.App) error {
		visible := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && (@request.auth.role = 'admin' || owner = @request.auth.id)"
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		col := core.NewBaseCollection("apps")
		col.ListRule = types.Pointer(visible)
		col.ViewRule = types.Pointer(visible)
		col.Fields.Add(
			&core.RelationField{Name: "owner", Required: true, CollectionId: users.Id, MaxSelect: 1, CascadeDelete: false},
			&core.TextField{Name: "name", Required: true, Max: 80},
			&core.TextField{Name: "slug", Required: true, Min: 3, Max: 32, Pattern: "^[a-z][a-z0-9-]{1,30}[a-z0-9]$"},
			&core.TextField{Name: "nib_app_id", Required: true, Min: 17, Max: 17, Pattern: "^d-[a-z0-9]{15}$"},
			&core.TextField{Name: "volume_id", Required: true, Min: 21, Max: 21, Pattern: "^d-[a-z0-9]{15}-vol$"},
			&core.TextField{Name: "hostname", Max: 253},
			&core.SelectField{Name: "desired_state", Required: true, Values: []string{"running", "on-request", "stopped"}, MaxSelect: 1},
			&core.SelectField{Name: "start_state", Required: true, Values: []string{"running", "on-request"}, MaxSelect: 1},
			&core.NumberField{Name: "idle_timeout_ms", Required: true, Min: f64(60000), Max: f64(86400000), OnlyInt: true},
			&core.NumberField{Name: "vcpu", Required: true, Min: f64(1), Max: f64(2), OnlyInt: true},
			&core.NumberField{Name: "memory_mib", Required: true, Min: f64(128), Max: f64(4096), OnlyInt: true},
			&core.NumberField{Name: "disk_mib", Required: true, Min: f64(256), Max: f64(16384), OnlyInt: true},
			&core.NumberField{Name: "http_port", Required: true, Min: f64(1024), Max: f64(65535), OnlyInt: true},
			&core.TextField{Name: "executable_name", Required: true, Max: 32, Pattern: "^[a-z][a-z0-9-]{0,31}$"},
			&core.JSONField{Name: "args", MaxSize: 4096},
			&core.JSONField{Name: "env", MaxSize: 32768},
			&core.SelectField{Name: "health_kind", Required: true, Values: []string{"tcp", "http"}, MaxSelect: 1},
			&core.TextField{Name: "health_path", Max: 1024},
			&core.NumberField{Name: "deployment_seq", Required: true, Min: f64(1), Max: f64(999999999), OnlyInt: true},
			&core.BoolField{Name: "archived"},
			&core.DateField{Name: "archived_at"},
			&core.AutodateField{Name: "created", OnCreate: true},
			&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
		)
		col.Indexes = types.JSONArray[string]{
			"CREATE UNIQUE INDEX idx_apps_slug ON apps (slug)",
			"CREATE UNIQUE INDEX idx_apps_nib_app_id ON apps (nib_app_id)",
			"CREATE INDEX idx_apps_owner_created ON apps (owner, created)",
		}
		return app.Save(col)
	}, deleteCollection("apps"), "1820000200_apps.js")

	// 5. 1820000300_releases.js
	core.AppMigrations.Register(func(app core.App) error {
		visible := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && (@request.auth.role = 'admin' || app.owner = @request.auth.id)"
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		releases := core.NewBaseCollection("releases")
		releases.ListRule = types.Pointer(visible)
		releases.ViewRule = types.Pointer(visible)
		releases.Fields.Add(
			&core.RelationField{Name: "app", Required: true, CollectionId: apps.Id, MaxSelect: 1, CascadeDelete: false},
			&core.TextField{Name: "sha256", Required: true, Min: 64, Max: 64, Pattern: "^[0-9a-f]{64}$"},
			&core.NumberField{Name: "size_bytes", Required: true, Min: f64(1), Max: f64(94371840), OnlyInt: true},
			&core.TextField{Name: "s3_key", Required: true, Min: 73, Max: 73, Pattern: "^releases/[0-9a-f]{64}$"},
			&core.TextField{Name: "note", Max: 500},
			&core.RelationField{Name: "created_by", CollectionId: users.Id, MaxSelect: 1, CascadeDelete: false},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		releases.Indexes = types.JSONArray[string]{
			"CREATE UNIQUE INDEX idx_releases_app_sha256 ON releases (app, sha256)",
			"CREATE INDEX idx_releases_app_created ON releases (app, created)",
		}
		if err := app.Save(releases); err != nil {
			return err
		}
		apps.Fields.Add(&core.RelationField{Name: "current_release", CollectionId: releases.Id, MaxSelect: 1, CascadeDelete: false})
		return app.Save(apps)
	}, func(app core.App) error {
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.RemoveByName("current_release")
		if err := app.Save(apps); err != nil {
			return err
		}
		return deleteCollection("releases")(app)
	}, "1820000300_releases.js")

	// 6. 1820000400_app_secret_names.js
	core.AppMigrations.Register(func(app core.App) error {
		visible := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && (@request.auth.role = 'admin' || app.owner = @request.auth.id)"
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		col := core.NewBaseCollection("app_secret_names")
		col.ListRule = types.Pointer(visible)
		col.ViewRule = types.Pointer(visible)
		col.Fields.Add(
			&core.RelationField{Name: "app", Required: true, CollectionId: apps.Id, MaxSelect: 1, CascadeDelete: false},
			&core.TextField{Name: "name", Required: true, Max: 64, Pattern: "^[A-Z][A-Z0-9_]{0,63}$"},
			&core.NumberField{Name: "ssm_version", Required: true, Min: f64(1), OnlyInt: true},
			&core.NumberField{Name: "length", Required: true, Min: f64(1), Max: f64(4096), OnlyInt: true},
			&core.SelectField{Name: "set_via", Required: true, Values: []string{"ui", "mcp"}, MaxSelect: 1},
			&core.RelationField{Name: "updated_by", CollectionId: users.Id, MaxSelect: 1, CascadeDelete: false},
			&core.AutodateField{Name: "created", OnCreate: true},
			&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
		)
		col.Indexes = types.JSONArray[string]{
			"CREATE UNIQUE INDEX idx_app_secret_names_app_name ON app_secret_names (app, name)",
		}
		return app.Save(col)
	}, deleteCollection("app_secret_names"), "1820000400_app_secret_names.js")

	// 7. 1820000500_upload_links.js
	core.AppMigrations.Register(func(app core.App) error {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		releases, err := app.FindCollectionByNameOrId("releases")
		if err != nil {
			return err
		}
		col := core.NewBaseCollection("upload_links")
		col.Fields.Add(
			&core.RelationField{Name: "app", Required: true, CollectionId: apps.Id, MaxSelect: 1, CascadeDelete: false},
			&core.TextField{Name: "token_hash", Required: true, Min: 64, Max: 64, Pattern: "^[0-9a-f]{64}$", Hidden: true},
			&core.RelationField{Name: "created_by", Required: true, CollectionId: users.Id, MaxSelect: 1, CascadeDelete: false},
			&core.TextField{Name: "note", Max: 500},
			&core.BoolField{Name: "activate"},
			&core.DateField{Name: "expires_at", Required: true},
			&core.DateField{Name: "used_at"},
			&core.RelationField{Name: "release", CollectionId: releases.Id, MaxSelect: 1, CascadeDelete: false},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		col.Indexes = types.JSONArray[string]{
			"CREATE UNIQUE INDEX idx_upload_links_token_hash ON upload_links (token_hash)",
			"CREATE INDEX idx_upload_links_expires_at ON upload_links (expires_at)",
		}
		return app.Save(col)
	}, deleteCollection("upload_links"), "1820000500_upload_links.js")

	// 8. 1820000900_events.js
	core.AppMigrations.Register(func(app core.App) error {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		visible := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && (@request.auth.role = 'admin' || (app != '' && app.owner = @request.auth.id))"
		col := core.NewBaseCollection("events")
		col.ListRule = types.Pointer(visible)
		col.ViewRule = types.Pointer(visible)
		col.Fields.Add(
			&core.RelationField{Name: "actor", CollectionId: users.Id, MaxSelect: 1, CascadeDelete: false},
			&core.RelationField{Name: "app", CollectionId: apps.Id, MaxSelect: 1, CascadeDelete: false},
			&core.RelationField{Name: "subject_user", CollectionId: users.Id, MaxSelect: 1, CascadeDelete: false},
			&core.TextField{Name: "action", Required: true, Max: 64, Pattern: `^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`},
			&core.JSONField{Name: "detail", MaxSize: 8192},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		col.Indexes = types.JSONArray[string]{
			"CREATE INDEX idx_events_app_created ON events (app, created)",
			"CREATE INDEX idx_events_created ON events (created)",
		}
		return app.Save(col)
	}, deleteCollection("events"), "1820000900_events.js")

	// 9. 1820000950_op_keys.js
	core.AppMigrations.Register(func(app core.App) error {
		col := core.NewBaseCollection("op_keys")
		col.Fields.Add(
			&core.TextField{Name: "key_hash", Required: true, Min: 64, Max: 64, Hidden: true},
			&core.TextField{Name: "op", Required: true, Max: 64},
			&core.TextField{Name: "input_hash", Required: true, Min: 64, Max: 64, Hidden: true},
			&core.JSONField{Name: "result", MaxSize: 1048576, Hidden: true},
			&core.BoolField{Name: "stored"},
			&core.AutodateField{Name: "created", OnCreate: true},
		)
		col.Indexes = types.JSONArray[string]{
			"CREATE UNIQUE INDEX idx_op_keys_key ON op_keys (key_hash)",
			"CREATE INDEX idx_op_keys_created ON op_keys (created)",
		}
		return app.Save(col)
	}, deleteCollection("op_keys"), "1820000950_op_keys.js")

	// 10. 1820001000_nodes.js
	core.AppMigrations.Register(func(app core.App) error {
		admin := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && @request.auth.role = 'admin'"
		self := "@request.auth.id != '' && @request.auth.collectionName = 'nodes' && id = @request.auth.id"
		nodes := core.NewAuthCollection("nodes")
		nodes.ListRule = types.Pointer(admin)
		nodes.ViewRule = types.Pointer("(" + admin + ") || (" + self + ")")
		nodes.CreateRule = nil
		nodes.UpdateRule = nil
		nodes.DeleteRule = nil
		nodes.ManageRule = nil
		nodes.AuthRule = types.Pointer("state != 'disabled'")
		nodes.PasswordAuth.Enabled = true
		nodes.PasswordAuth.IdentityFields = []string{"name"}
		nodes.OAuth2.Enabled = false
		nodes.OTP.Enabled = false
		nodes.MFA.Enabled = false
		nodes.AuthAlert.Enabled = false
		nodes.AuthToken.Duration = 3600
		nodes.Fields.Add(
			&core.TextField{Name: "name", Required: true, Min: 2, Max: 31, Pattern: "^[a-z][a-z0-9-]{1,30}$"},
			&core.TextField{Name: "host_id", Required: true, Max: 63, Pattern: "^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$"},
			&core.TextField{Name: "ec2_instance_id", Max: 32},
			&core.TextField{Name: "private_ip", Max: 45},
			&core.SelectField{Name: "state", Required: true, Values: []string{"active", "draining", "disabled"}, MaxSelect: 1},
			&core.NumberField{Name: "desired_seq", Min: f64(0), Max: f64(999999999), OnlyInt: true},
			&core.TextField{Name: "desired_hash", Max: 64},
			&core.JSONField{Name: "capacity", MaxSize: 2048},
			&core.JSONField{Name: "allocatable", MaxSize: 2048},
			&core.JSONField{Name: "versions", MaxSize: 2048},
			&core.TextField{Name: "host_state", Max: 32},
			&core.TextField{Name: "agent_version", Max: 64},
			&core.TextField{Name: "accepted_revision", Max: 128},
			&core.DateField{Name: "last_heartbeat"},
			&core.DateField{Name: "last_report_at"},
			&core.AutodateField{Name: "created", OnCreate: true},
			&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
		)
		nodes.Indexes = append(nodes.Indexes, "CREATE UNIQUE INDEX idx_nodes_name ON nodes (name)")
		if err := app.Save(nodes); err != nil {
			return err
		}
		saved, err := app.FindCollectionByNameOrId("nodes")
		if err != nil {
			return err
		}
		saved.Fields.GetByName("email").(*core.EmailField).Required = false
		saved.Fields.GetByName("password").(*core.PasswordField).Min = 32
		if err := app.Save(saved); err != nil {
			return err
		}
		events, err := app.FindCollectionByNameOrId("events")
		if err != nil {
			return err
		}
		events.Fields.Add(&core.RelationField{Name: "actor_node", CollectionId: saved.Id, MaxSelect: 1, CascadeDelete: false})
		return app.Save(events)
	}, func(app core.App) error {
		events, err := app.FindCollectionByNameOrId("events")
		if err != nil {
			return err
		}
		events.Fields.RemoveByName("actor_node")
		if err := app.Save(events); err != nil {
			return err
		}
		return deleteCollection("nodes")(app)
	}, "1820001000_nodes.js")

	// 11. 1820001100_placements.js
	core.AppMigrations.Register(func(app core.App) error {
		admin := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && @request.auth.role = 'admin'"
		self := "@request.auth.id != '' && @request.auth.collectionName = 'nodes' && node = @request.auth.id"
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		nodes, err := app.FindCollectionByNameOrId("nodes")
		if err != nil {
			return err
		}
		col := core.NewBaseCollection("placements")
		rule := "(" + admin + ") || (" + self + ")"
		col.ListRule = types.Pointer(rule)
		col.ViewRule = types.Pointer(rule)
		col.Fields.Add(
			&core.RelationField{Name: "app", Required: true, CollectionId: apps.Id, MaxSelect: 1, CascadeDelete: false},
			&core.RelationField{Name: "node", Required: true, CollectionId: nodes.Id, MaxSelect: 1, CascadeDelete: false},
			&core.NumberField{Name: "generation", Required: true, Min: f64(1), OnlyInt: true},
			&core.RelationField{Name: "created_by", CollectionId: users.Id, MaxSelect: 1, CascadeDelete: false},
			&core.AutodateField{Name: "created", OnCreate: true},
			&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
		)
		col.Indexes = types.JSONArray[string]{
			"CREATE UNIQUE INDEX idx_placements_app ON placements (app)",
			"CREATE INDEX idx_placements_node ON placements (node)",
		}
		if err := app.Save(col); err != nil {
			return err
		}
		apps.Fields.Add(&core.DateField{Name: "first_placed_at"})
		return app.Save(apps)
	}, func(app core.App) error {
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.RemoveByName("first_placed_at")
		if err := app.Save(apps); err != nil {
			return err
		}
		return deleteCollection("placements")(app)
	}, "1820001100_placements.js")

	// 12. 1820001200_node_reports.js
	core.AppMigrations.Register(func(app core.App) error {
		visible := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && (@request.auth.role = 'admin' || app.owner = @request.auth.id)"
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		nodes, err := app.FindCollectionByNameOrId("nodes")
		if err != nil {
			return err
		}
		col := core.NewBaseCollection("node_reports")
		col.ListRule = types.Pointer(visible)
		col.ViewRule = types.Pointer(visible)
		col.Fields.Add(
			&core.RelationField{Name: "node", Required: true, CollectionId: nodes.Id, MaxSelect: 1, CascadeDelete: false},
			&core.RelationField{Name: "app", CollectionId: apps.Id, MaxSelect: 1, CascadeDelete: false},
			&core.TextField{Name: "nib_app_id", Required: true, Min: 17, Max: 17, Pattern: "^d-[a-z0-9]{15}$"},
			&core.TextField{Name: "deployment_id", Max: 40},
			&core.SelectField{Name: "phase", Required: true, MaxSelect: 1, Values: []string{
				"pending", "staging", "staging_failed", "secret_failed", "deploying", "starting",
				"running", "sleeping", "unhealthy", "stopped", "failed", "unknown",
			}},
			&core.TextField{Name: "message", Max: 2000},
			&core.NumberField{Name: "restart_count", Min: f64(0), OnlyInt: true},
			&core.NumberField{Name: "last_exit_code", OnlyInt: true},
			&core.BoolField{Name: "has_exit_code"},
			&core.TextField{Name: "converged_at", Max: 40},
			&core.DateField{Name: "observed_at"},
		)
		col.Indexes = types.JSONArray[string]{
			"CREATE UNIQUE INDEX idx_node_reports_node_app ON node_reports (node, nib_app_id)",
			"CREATE INDEX idx_node_reports_app ON node_reports (app)",
		}
		return app.Save(col)
	}, deleteCollection("node_reports"), "1820001200_node_reports.js")

	// 13. 1820001300_secret_cleanup.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"CREATE TABLE drop_secret_deletions (parameter TEXT PRIMARY KEY NOT NULL)",
			"UPDATE events SET detail = json_remove(detail, '$.stored') WHERE action = 'release.upload' AND json_type(detail, '$.stored') IS NOT NULL",
		)
	}, noRollback("Rollback requires restoring the database backup."), "1820001300_secret_cleanup.js")

	// 14. 1820001400_app_http_port.js
	core.AppMigrations.Register(func(app core.App) error {
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.GetByName("http_port").(*core.NumberField).Min = f64(1)
		return app.Save(apps)
	}, noRollback("Rollback requires restoring the database backup."), "1820001400_app_http_port.js")

	// 15. 1820001500_crew_signin.js
	core.AppMigrations.Register(func(app core.App) error {
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.Add(
			&core.TextField{Name: "crew_owner_email", Max: 254},
			&core.BoolField{Name: "sign_in_email_enabled"},
		)
		return app.Save(apps)
	}, noRollback("Rollback requires restoring the database backup."), "1820001500_crew_signin.js")

	// 16. 1820001600_lifecycle.js
	core.AppMigrations.Register(func(app core.App) error {
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.Add(
			&core.NumberField{Name: "hook_port", Min: f64(0), Max: f64(65535), OnlyInt: true},
			&core.SelectField{Name: "crew_enrollment", Values: []string{"fresh", "established"}, MaxSelect: 1},
		)
		if err := app.Save(apps); err != nil {
			return err
		}
		reports, err := app.FindCollectionByNameOrId("node_reports")
		if err != nil {
			return err
		}
		reports.Fields.Add(&core.JSONField{Name: "last_hook", MaxSize: 512})
		return app.Save(reports)
	}, noRollback("Rollback requires restoring the database backup."), "1820001600_lifecycle.js")

	// 17. 1820001700_usage.js
	core.AppMigrations.Register(func(app core.App) error {
		visible := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && (@request.auth.role = 'admin' || app.owner = @request.auth.id)"
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		count := func(name string) *core.NumberField {
			return &core.NumberField{Name: name, Min: f64(0), OnlyInt: true}
		}
		hourly := core.NewBaseCollection("app_usage_hourly")
		hourly.ListRule = types.Pointer(visible)
		hourly.ViewRule = types.Pointer(visible)
		hourly.Fields.Add(
			&core.RelationField{Name: "app", Required: true, CollectionId: apps.Id, MaxSelect: 1, CascadeDelete: false},
			&core.TextField{Name: "hour", Required: true, Min: 20, Max: 20, Pattern: "^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:00:00Z$"},
			&core.SelectField{Name: "source", Required: true, MaxSelect: 1, Values: []string{"s3log"}},
			count("class_a"), count("class_b"), count("deletes"), count("bytes_in"), count("bytes_out"),
			count("status_4xx"), count("status_5xx"), count("denied"),
			&core.AutodateField{Name: "created", OnCreate: true, OnUpdate: false},
			&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
		)
		hourly.Indexes = types.JSONArray[string]{
			"CREATE UNIQUE INDEX idx_app_usage_hourly_key ON app_usage_hourly (app, hour, source)",
			"CREATE INDEX idx_app_usage_hourly_hour ON app_usage_hourly (hour)",
		}
		if err := app.Save(hourly); err != nil {
			return err
		}
		daily := core.NewBaseCollection("app_usage_daily")
		daily.ListRule = types.Pointer(visible)
		daily.ViewRule = types.Pointer(visible)
		daily.Fields.Add(
			&core.RelationField{Name: "app", Required: true, CollectionId: apps.Id, MaxSelect: 1, CascadeDelete: false},
			&core.TextField{Name: "day", Required: true, Min: 10, Max: 10, Pattern: "^[0-9]{4}-[0-9]{2}-[0-9]{2}$"},
			count("current_bytes"), count("noncurrent_bytes"), count("objects"), count("versions"),
			&core.AutodateField{Name: "created", OnCreate: true, OnUpdate: false},
			&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
		)
		daily.Indexes = types.JSONArray[string]{
			"CREATE UNIQUE INDEX idx_app_usage_daily_key ON app_usage_daily (app, day)",
		}
		if err := app.Save(daily); err != nil {
			return err
		}
		apps.Fields.Add(
			&core.JSONField{Name: "usage_limits", MaxSize: 1024},
			&core.NumberField{Name: "replica_sync_seconds", Min: f64(0), Max: f64(300), OnlyInt: true},
		)
		if err := app.Save(apps); err != nil {
			return err
		}
		return execAll(app,
			"CREATE TABLE drop_usage_log_objects (key TEXT PRIMARY KEY NOT NULL, processed_at TEXT NOT NULL, lines INTEGER NOT NULL DEFAULT 0, malformed INTEGER NOT NULL DEFAULT 0)",
			"CREATE INDEX idx_drop_usage_log_objects_processed ON drop_usage_log_objects (processed_at)",
			"CREATE TABLE drop_usage_state (name TEXT PRIMARY KEY NOT NULL, value TEXT NOT NULL)",
			"CREATE TABLE drop_usage_alerts (app TEXT NOT NULL, month TEXT NOT NULL, metric TEXT NOT NULL, level TEXT NOT NULL, created TEXT NOT NULL, PRIMARY KEY (app, month, metric, level))",
		)
	}, noRollback("Rollback requires restoring the database backup."), "1820001700_usage.js")

	// 18. 1820001900_host_usage.js
	core.AppMigrations.Register(func(app core.App) error {
		reports, err := app.FindCollectionByNameOrId("node_reports")
		if err != nil {
			return err
		}
		reports.Fields.Add(
			&core.TextField{Name: "host_usage_deployment", Max: 64},
			&core.NumberField{Name: "host_usage_seq", Min: f64(0), OnlyInt: true},
			&core.JSONField{Name: "host_usage", MaxSize: 1024},
			&core.JSONField{Name: "host_usage_total", MaxSize: 1024},
			&core.DateField{Name: "host_usage_at"},
		)
		return app.Save(reports)
	}, noRollback("Rollback requires restoring the database backup."), "1820001900_host_usage.js")

	// 19. 1820002000_beta.js
	core.AppMigrations.Register(func(app core.App) error {
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.Add(&core.TextField{Name: "beta_digest", Max: 64, Hidden: true})
		if err := app.Save(apps); err != nil {
			return err
		}
		return execAll(app,
			"CREATE TABLE drop_beta_catalog (digest TEXT PRIMARY KEY, approved INTEGER NOT NULL)",
			`CREATE TABLE drop_beta_probes (
    digest TEXT NOT NULL REFERENCES drop_beta_catalog(digest),
    contract INTEGER NOT NULL, state TEXT NOT NULL, attempt TEXT NOT NULL DEFAULT '',
    expires_at INTEGER NOT NULL DEFAULT 0, manifest TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (digest, contract))`,
		)
	}, noRollback("Rollback requires restoring the database backup."), "1820002000_beta.js")

	// 20. 1820002100_beta_terms.js
	core.AppMigrations.Register(func(app core.App) error {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		users.Fields.Add(
			&core.BoolField{Name: "beta_terms_pending", Hidden: true},
			&core.TextField{Name: "beta_terms_version", Max: 80, Hidden: true},
			&core.DateField{Name: "beta_terms_accepted_at", Hidden: true},
		)
		return app.Save(users)
	}, noRollback("Rollback requires restoring the database backup."), "1820002100_beta_terms.js")

	// 21. 1820002200_waitlist.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			"CREATE TABLE drop_waitlist_key (secret BLOB NOT NULL)",
			"INSERT INTO drop_waitlist_key VALUES(randomblob(32))",
			`CREATE TABLE drop_waitlist (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL,
      terms TEXT NOT NULL, requested INTEGER NOT NULL, attempts INTEGER NOT NULL DEFAULT 0,
      verified_at TEXT NOT NULL DEFAULT '', activated_at TEXT NOT NULL DEFAULT '', invite_id TEXT NOT NULL DEFAULT '')`,
			`CREATE TABLE drop_waitlist_mail (id TEXT PRIMARY KEY, entry TEXT NOT NULL,
      kind TEXT NOT NULL, generation INTEGER NOT NULL, due INTEGER NOT NULL,
      attempts INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL DEFAULT 'queued')`,
			`CREATE TRIGGER drop_waitlist_activated AFTER UPDATE OF verified,beta_terms_pending ON users
      WHEN NEW.verified=1 AND NEW.beta_terms_pending=0 BEGIN
        UPDATE drop_waitlist SET activated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
        WHERE activated_at='' AND invite_id IN (SELECT id FROM invites WHERE used_by=NEW.id);
      END`,
			"CREATE INDEX drop_waitlist_mail_due ON drop_waitlist_mail(state,due)",
		)
	}, noRollback("Restore the pre-upgrade backup."), "1820002200_waitlist.js")

	// 22. 1820002400_credits.js
	core.AppMigrations.Register(func(app core.App) error {
		const identityNames = "'AWS_ROLE_ARN','AWS_WEB_IDENTITY_TOKEN_FILE','AWS_ROLE_SESSION_NAME','AWS_WORKLOAD_IDENTITY'"
		return execAll(app,
			`CREATE TABLE drop_credit_settings (
    id INTEGER PRIMARY KEY CHECK(id=1), euro_micros_per_credit INTEGER NOT NULL CHECK(euro_micros_per_credit BETWEEN 1 AND 1000000),
    pack INTEGER NOT NULL CHECK(pack BETWEEN 1 AND cap), cap INTEGER NOT NULL CHECK(cap BETWEEN 1 AND 1000000),
    starting INTEGER NOT NULL CHECK(starting BETWEEN 0 AND cap), markup_ppm INTEGER NOT NULL CHECK(markup_ppm BETWEEN 1 AND 10000000),
    eur_per_usd_ppm INTEGER NOT NULL CHECK(eur_per_usd_ppm BETWEEN 1 AND 10000000))`,
			"INSERT INTO drop_credit_settings VALUES(1,10000,500,10000,0,1250000,1000000)",
			`CREATE TABLE drop_credit_accounts (
    owner TEXT PRIMARY KEY, balance INTEGER NOT NULL DEFAULT 0 CHECK(balance >= 0),
    funded_at INTEGER NOT NULL DEFAULT 0, paid INTEGER NOT NULL DEFAULT 0, trial_seconds INTEGER NOT NULL DEFAULT 0 CHECK(trial_seconds BETWEEN 0 AND 3600))`,
			`CREATE TABLE drop_credit_ledger (
    id INTEGER PRIMARY KEY, owner TEXT NOT NULL, app TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL,
    delta INTEGER NOT NULL, source TEXT NOT NULL UNIQUE, created INTEGER NOT NULL DEFAULT(unixepoch()))`,
			"CREATE TRIGGER drop_credit_no_update BEFORE UPDATE ON drop_credit_ledger BEGIN SELECT RAISE(ABORT,'append-only ledger'); END",
			"CREATE TRIGGER drop_credit_no_delete BEFORE DELETE ON drop_credit_ledger BEGIN SELECT RAISE(ABORT,'append-only ledger'); END",
			"CREATE TABLE drop_credit_s3_receipts(source TEXT PRIMARY KEY)",
			"CREATE TABLE drop_credit_s3_carry(app TEXT PRIMARY KEY,fraction TEXT NOT NULL)",
			"CREATE INDEX drop_credit_history ON drop_credit_ledger(owner,id)",
			`CREATE TRIGGER drop_credit_apply AFTER INSERT ON drop_credit_ledger BEGIN
     UPDATE drop_credit_accounts SET balance=balance+NEW.delta,paid=MAX(paid,NEW.delta>0) WHERE owner=NEW.owner;
     SELECT CASE WHEN changes()<>1 THEN RAISE(ABORT,'missing credit account') END; END`,
			`CREATE TRIGGER drop_credit_create AFTER INSERT ON users BEGIN
    INSERT INTO drop_credit_accounts(owner) VALUES(NEW.id);
    INSERT INTO drop_credit_ledger(owner,kind,delta,source) SELECT NEW.id,'adjustment',starting*1000000,'initial:'||NEW.id FROM drop_credit_settings WHERE starting>0;
    END`,
			"INSERT INTO drop_credit_accounts(owner) SELECT id FROM users",
			`CREATE TABLE drop_credit_executions(app TEXT NOT NULL, deployment TEXT NOT NULL, units INTEGER NOT NULL CHECK(units BETWEEN 1 AND 16),
    started INTEGER NOT NULL DEFAULT(unixepoch()), legacy INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(app,deployment))`,
			`INSERT INTO drop_credit_executions(app,deployment,units,legacy)
    SELECT id,nib_app_id||'-dep-'||CAST(deployment_seq AS INTEGER),CASE WHEN beta_digest<>'' THEN max(1,CAST(memory_mib/256 AS INTEGER)) ELSE vcpu END,1 FROM apps WHERE current_release<>''`,
			`CREATE TRIGGER drop_credit_execution_create AFTER INSERT ON apps WHEN NEW.current_release<>'' BEGIN
      INSERT OR IGNORE INTO drop_credit_executions(app,deployment,units)
      VALUES(NEW.id,NEW.nib_app_id||'-dep-'||CAST(NEW.deployment_seq AS INTEGER),
        CASE WHEN NEW.beta_digest<>'' THEN max(1,CAST(NEW.memory_mib/256 AS INTEGER)) ELSE NEW.vcpu END);
      END`,
			`CREATE TRIGGER drop_credit_execution_update AFTER UPDATE OF deployment_seq,current_release ON apps WHEN NEW.current_release<>'' BEGIN
      INSERT OR IGNORE INTO drop_credit_executions(app,deployment,units)
      VALUES(NEW.id,NEW.nib_app_id||'-dep-'||CAST(NEW.deployment_seq AS INTEGER),
        CASE WHEN NEW.beta_digest<>'' THEN max(1,CAST(NEW.memory_mib/256 AS INTEGER)) ELSE NEW.vcpu END);
      END`,
			`UPDATE apps SET deployment_seq=deployment_seq+1 WHERE current_release<>'' AND (
    crew_enrollment<>'' OR EXISTS(SELECT 1 FROM json_each(CASE WHEN json_valid(apps.env) THEN apps.env ELSE '{}' END) WHERE key IN (`+identityNames+`))
    OR EXISTS(SELECT 1 FROM app_secret_names s WHERE s.app=apps.id AND s.name IN (`+identityNames+`)))`,
			`CREATE TABLE drop_credit_meter(app TEXT NOT NULL,node TEXT NOT NULL,deployment TEXT NOT NULL,
    measured INTEGER NOT NULL DEFAULT -1,billable INTEGER NOT NULL DEFAULT -1,
    at INTEGER NOT NULL, awake INTEGER NOT NULL,units INTEGER NOT NULL,PRIMARY KEY(app,node,deployment))`,
			"CREATE TABLE drop_credit_compute_carry(app TEXT PRIMARY KEY,remainder INTEGER NOT NULL)",
			`CREATE TABLE drop_credit_comparison(node TEXT NOT NULL, app TEXT NOT NULL, deployment TEXT NOT NULL, since INTEGER NOT NULL, until INTEGER NOT NULL,
    sampled INTEGER NOT NULL, measured INTEGER NOT NULL,billable INTEGER NOT NULL, PRIMARY KEY(node,app,deployment,until))`,
			"CREATE TABLE drop_credit_local_deploy(app TEXT PRIMARY KEY,seq INTEGER NOT NULL)",
			"CREATE TABLE drop_credit_holds(app TEXT PRIMARY KEY, reason TEXT NOT NULL, previous_state TEXT NOT NULL)",
		)
	}, noRollback("Restore the pre-upgrade backup to roll back credit accounting."), "1820002400_credits.js")

	// 23. 1820002500_app_deletions.js
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_app_deletions (
    app TEXT PRIMARY KEY, owner TEXT NOT NULL, slug TEXT NOT NULL,
    nib TEXT NOT NULL UNIQUE, completed INTEGER NOT NULL DEFAULT 0)`,
			`CREATE TABLE drop_volume_deletions (
    node TEXT NOT NULL, nib TEXT NOT NULL, PRIMARY KEY(node,nib))`,
		)
	}, noRollback("Restore a database snapshot to roll back."), "1820002500_app_deletions.js")

	// 24. 1820002550_manifest_upload.js
	core.AppMigrations.Register(func(app core.App) error {
		if err := execAll(app, `INSERT INTO drop_beta_probes(digest,contract,state,manifest)
    SELECT digest,2,state,manifest FROM drop_beta_probes WHERE contract=1 AND state='valid'`); err != nil {
			return err
		}
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.Add(&core.BoolField{Name: "generic_beta", Hidden: true})
		if err := app.Save(apps); err != nil {
			return err
		}
		reports, err := app.FindCollectionByNameOrId("node_reports")
		if err != nil {
			return err
		}
		reports.Fields.Add(&core.TextField{Name: "log_tail", Max: 1024, Hidden: true})
		if err := app.Save(reports); err != nil {
			return err
		}
		return execAll(app, `CREATE TABLE drop_manifest_uploads (
    token_hash TEXT PRIMARY KEY, owner TEXT NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
    digest TEXT NOT NULL, expires_at INTEGER NOT NULL)`)
	}, noRollback("Restore the database backup to roll back."), "1820002550_manifest_upload.js")

	// 25. 1820002560_independent_services.js
	core.AppMigrations.Register(func(app core.App) error {
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.Add(
			&core.BoolField{Name: "private_owner_email", Hidden: true},
			&core.BoolField{Name: "required_s3", Hidden: true},
		)
		if err := app.Save(apps); err != nil {
			return err
		}
		return execAll(app, `UPDATE apps SET required_s3=1 WHERE beta_digest IN (
    SELECT p.digest FROM drop_beta_probes p,
      json_each(CASE WHEN json_valid(p.manifest) THEN p.manifest ELSE '{}' END,'$.requires') f
    WHERE p.state='valid' AND f.value='s3_replica')`)
	}, noRollback("Restore the database backup to roll back."), "1820002560_independent_services.js")
}
