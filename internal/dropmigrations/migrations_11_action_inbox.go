package dropmigrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

func init() {
	// 1820003500_action_inbox.js
	// Adds the cached per-app Action Inbox projection (inbox_items collection
	// with strict owner-only read rules and closed write rules), per-app sync
	// metadata (drop_inbox_sync_state), and node agent job queue (drop_inbox_jobs)
	// for action_inbox_v1 guests.
	core.AppMigrations.Register(func(app core.App) error {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		apps, err := app.FindCollectionByNameOrId("apps")
		if err != nil {
			return err
		}

		items := core.NewBaseCollection("inbox_items")
		ownerRule := "@request.auth.id != '' && @request.auth.collectionName = 'users' && @request.auth.suspended = false && owner = @request.auth.id"
		items.ListRule = types.Pointer(ownerRule)
		items.ViewRule = types.Pointer(ownerRule)
		items.CreateRule = nil
		items.UpdateRule = nil
		items.DeleteRule = nil

		items.Fields.Add(
			&core.RelationField{Name: "app", CollectionId: apps.Id, Required: true, MaxSelect: 1, CascadeDelete: true},
			&core.RelationField{Name: "owner", CollectionId: users.Id, Required: true, MaxSelect: 1, CascadeDelete: false},
			&core.TextField{Name: "app_slug", Max: 64},
			&core.TextField{Name: "app_name", Max: 120},
			&core.TextField{Name: "app_hostname", Max: 255},
			&core.TextField{Name: "item_id", Required: true, Max: 128},
			&core.SelectField{Name: "kind", Required: true, MaxSelect: 1, Values: []string{"approval", "needs_attention", "failed_run"}},
			&core.SelectField{Name: "status", Required: true, MaxSelect: 1, Values: []string{"pending", "needs_attention", "failed", "resolving", "resolved"}},
			&core.TextField{Name: "title", Max: 256},
			&core.TextField{Name: "description", Max: 600},
			&core.TextField{Name: "summary_json", Max: 8192},
			&core.TextField{Name: "run_id", Max: 128},
			&core.TextField{Name: "step_id", Max: 128},
			&core.TextField{Name: "step_label", Max: 160},
			&core.TextField{Name: "error_message", Max: 1200},
			&core.TextField{Name: "approve_text", Max: 100},
			&core.TextField{Name: "reject_text", Max: 100},
			&core.TextField{Name: "deep_link_path", Max: 512},
			&core.TextField{Name: "actions_json", Max: 512},
			&core.TextField{Name: "item_created_at", Max: 64},
			&core.TextField{Name: "item_updated_at", Max: 64},
			&core.NumberField{Name: "synced_at", Min: f64(0), OnlyInt: true},
		)
		items.AddIndex("idx_inbox_items_app_item", true, "`app`, `item_id`", "")
		items.AddIndex("idx_inbox_items_owner_kind", false, "`owner`, `kind`, `item_updated_at` DESC", "")
		if err := app.Save(items); err != nil {
			return err
		}

		return execAll(app,
			`CREATE TABLE drop_inbox_sync_state (
				app TEXT PRIMARY KEY,
				owner TEXT NOT NULL,
				last_synced_at INTEGER NOT NULL DEFAULT 0,
				last_revision TEXT NOT NULL DEFAULT '',
				last_error TEXT NOT NULL DEFAULT '',
				pending_count INTEGER NOT NULL DEFAULT 0,
				attention_count INTEGER NOT NULL DEFAULT 0,
				failed_count INTEGER NOT NULL DEFAULT 0,
				updated INTEGER NOT NULL DEFAULT 0
			)`,
			"CREATE INDEX drop_inbox_sync_state_owner ON drop_inbox_sync_state(owner)",

			`CREATE TABLE drop_inbox_jobs (
				id TEXT PRIMARY KEY,
				kind TEXT NOT NULL CHECK(kind IN ('inbox_sync','inbox_action')),
				owner TEXT NOT NULL,
				app TEXT NOT NULL,
				node TEXT NOT NULL,
				instance_id TEXT NOT NULL,
				payload_json TEXT NOT NULL DEFAULT '{}',
				state TEXT NOT NULL CHECK(state IN ('pending','complete','failed')),
				status_code INTEGER NOT NULL DEFAULT 0,
				duration_ms INTEGER NOT NULL DEFAULT 0,
				result_json TEXT NOT NULL DEFAULT '',
				error TEXT NOT NULL DEFAULT '',
				created INTEGER NOT NULL,
				finished_at INTEGER NOT NULL DEFAULT 0
			)`,
			"CREATE INDEX drop_inbox_jobs_node_pending ON drop_inbox_jobs(node, state, created, id)",
			"CREATE INDEX drop_inbox_jobs_owner ON drop_inbox_jobs(owner, created DESC)",
		)
	}, noRollback("Restore the pre-upgrade backup to roll back action inbox tables."), "1820003500_action_inbox.js")
}
