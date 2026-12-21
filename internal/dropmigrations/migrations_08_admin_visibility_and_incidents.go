package dropmigrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

func init() {
	// 1820003200_admin_visibility_and_incidents.js
	// Unifies admin read visibility across catalog and custom apps, adds the
	// per-app admin suspension kill-switch fields, and extends drop_incidents
	// with origin/owner for the unified Admin + Developer incident queue.
	core.AppMigrations.Register(func(app core.App) error {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}

		// 1. Add per-app admin kill-switch fields and restore full admin read rule on apps.
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}
		apps.Fields.Add(
			&core.BoolField{Name: "admin_suspended"},
			&core.TextField{Name: "admin_suspended_reason", Max: 300},
			&core.DateField{Name: "admin_suspended_at"},
			&core.RelationField{Name: "admin_suspended_by", CollectionId: users.Id, MaxSelect: 1, CascadeDelete: false},
		)
		appsRule := "deleting = false && @request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && (@request.auth.role = 'admin' || owner = @request.auth.id)"
		apps.ListRule = types.Pointer(appsRule)
		apps.ViewRule = types.Pointer(appsRule)
		if err := app.Save(apps); err != nil {
			return err
		}

		// 2. Restore full admin read rules across app-owned collections.
		appChildRule := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && (@request.auth.role = 'admin' || app.owner = @request.auth.id)"
		for _, name := range []string{"releases", "app_secret_names", "app_usage_hourly", "app_usage_daily", "node_reports"} {
			col, err := app.FindCollectionByNameOrId(name)
			if err != nil {
				return err
			}
			col.ListRule = types.Pointer(appChildRule)
			col.ViewRule = types.Pointer(appChildRule)
			if err := app.Save(col); err != nil {
				return err
			}
		}

		placements, err := app.FindCollectionByNameOrId("placements")
		if err != nil {
			return err
		}
		placementsAdmin := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && @request.auth.role = 'admin'"
		placementsNode := "@request.auth.id != '' && @request.auth.collectionName = 'nodes' && @request.auth.state != 'disabled' && node = @request.auth.id"
		placementsRule := "(" + placementsAdmin + ") || (" + placementsNode + ")"
		placements.ListRule = types.Pointer(placementsRule)
		placements.ViewRule = types.Pointer(placementsRule)
		if err := app.Save(placements); err != nil {
			return err
		}

		events, err := app.FindCollectionByNameOrId("events")
		if err != nil {
			return err
		}
		eventsRule := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && (@request.auth.role = 'admin' || (app != '' && app.owner = @request.auth.id))"
		events.ListRule = types.Pointer(eventsRule)
		events.ViewRule = types.Pointer(eventsRule)
		if err := app.Save(events); err != nil {
			return err
		}

		// 3. Extend drop_incidents with origin & owner, backfill existing rows, and index.
		return execAll(app,
			"ALTER TABLE drop_incidents ADD COLUMN origin TEXT NOT NULL DEFAULT 'platform' CHECK(origin IN ('platform','catalog','custom'))",
			"ALTER TABLE drop_incidents ADD COLUMN owner TEXT NOT NULL DEFAULT ''",
			`UPDATE drop_incidents
			 SET origin = CASE WHEN (SELECT developer_private FROM apps WHERE id = drop_incidents.app) = 1 THEN 'custom' ELSE 'catalog' END,
			     owner  = COALESCE((SELECT owner FROM apps WHERE id = drop_incidents.app), '')
			 WHERE app != '' AND EXISTS (SELECT 1 FROM apps WHERE id = drop_incidents.app)`,
			`UPDATE drop_incidents
			 SET origin = CASE WHEN (SELECT developer_private FROM drop_app_deletions WHERE app = drop_incidents.app) = 1 THEN 'custom' ELSE 'catalog' END,
			     owner  = COALESCE((SELECT owner FROM drop_app_deletions WHERE app = drop_incidents.app), '')
			 WHERE app != ''
			   AND NOT EXISTS (SELECT 1 FROM apps WHERE id = drop_incidents.app)
			   AND EXISTS (SELECT 1 FROM drop_app_deletions WHERE app = drop_incidents.app)`,
			`UPDATE drop_incidents
			 SET origin = 'catalog'
			 WHERE app != '' AND origin = 'platform'`,
			"CREATE INDEX drop_incidents_origin_owner_status_seen ON drop_incidents(origin, owner, status, last_seen DESC, id DESC)",
		)
	}, noRollback("Restore the pre-upgrade backup to roll back admin visibility and incident origin schema changes."), "1820003200_admin_visibility_and_incidents.js")
}
