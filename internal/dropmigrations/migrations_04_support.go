package dropmigrations

import "ganigeorgiev.com/pocketbase/pocketbase/core"

func init() {
	// 1820003160_support_and_incidents.js
	// Adds private SQLite tables for Drop Help Desk / Bug Reporting,
	// transactional user reply notifications, platform incident detection,
	// and privacy-safe per-app HTTP status metrics.
	core.AppMigrations.Register(func(app core.App) error {
		return execAll(app,
			`CREATE TABLE drop_support_tickets (
				id TEXT PRIMARY KEY,
				owner TEXT NOT NULL,
				owner_email TEXT NOT NULL DEFAULT '',
				app TEXT NOT NULL DEFAULT '',
				app_slug TEXT NOT NULL DEFAULT '',
				product TEXT NOT NULL DEFAULT '',
				kind TEXT NOT NULL DEFAULT 'bug' CHECK(kind IN ('bug','help','billing','feature')),
				status TEXT NOT NULL DEFAULT 'open' CHECK(status IN ('open','waiting_on_user','resolved','closed')),
				subject TEXT NOT NULL,
				diagnostics_json TEXT NOT NULL DEFAULT '{}',
				request_id TEXT NOT NULL DEFAULT '',
				notify_email INTEGER NOT NULL DEFAULT 1 CHECK(notify_email IN (0,1)),
				message_count INTEGER NOT NULL DEFAULT 0,
				last_actor TEXT NOT NULL DEFAULT 'user' CHECK(last_actor IN ('user','admin')),
				last_message_at INTEGER NOT NULL,
				created INTEGER NOT NULL,
				updated INTEGER NOT NULL
			)`,
			"CREATE INDEX drop_support_tickets_owner_idx ON drop_support_tickets(owner, updated DESC, id DESC)",
			"CREATE INDEX drop_support_tickets_status_idx ON drop_support_tickets(status, updated DESC, id DESC)",
			"CREATE INDEX drop_support_tickets_app_idx ON drop_support_tickets(app, updated DESC)",

			`CREATE TABLE drop_support_messages (
				id TEXT PRIMARY KEY,
				ticket TEXT NOT NULL REFERENCES drop_support_tickets(id) ON DELETE CASCADE,
				author TEXT NOT NULL,
				author_email TEXT NOT NULL DEFAULT '',
				author_role TEXT NOT NULL DEFAULT 'user',
				body TEXT NOT NULL,
				internal_note INTEGER NOT NULL DEFAULT 0 CHECK(internal_note IN (0,1)),
				created INTEGER NOT NULL
			)`,
			"CREATE INDEX drop_support_messages_ticket_idx ON drop_support_messages(ticket, created ASC, id ASC)",

			`CREATE TABLE drop_support_mail (
				id TEXT PRIMARY KEY,
				ticket TEXT NOT NULL REFERENCES drop_support_tickets(id) ON DELETE CASCADE,
				message_id TEXT NOT NULL,
				recipient TEXT NOT NULL,
				state TEXT NOT NULL DEFAULT 'queued' CHECK(state IN ('queued','sent','failed','cancelled')),
				attempts INTEGER NOT NULL DEFAULT 0,
				due INTEGER NOT NULL,
				created INTEGER NOT NULL
			)`,
			"CREATE INDEX drop_support_mail_due_idx ON drop_support_mail(state, due, id)",

			`CREATE TABLE drop_incidents (
				id TEXT PRIMARY KEY,
				dedup_key TEXT NOT NULL,
				kind TEXT NOT NULL,
				severity TEXT NOT NULL DEFAULT 'warning' CHECK(severity IN ('warning','critical')),
				status TEXT NOT NULL DEFAULT 'open' CHECK(status IN ('open','acknowledged','resolved')),
				app TEXT NOT NULL DEFAULT '',
				app_slug TEXT NOT NULL DEFAULT '',
				product TEXT NOT NULL DEFAULT '',
				product_version TEXT NOT NULL DEFAULT '',
				node TEXT NOT NULL DEFAULT '',
				node_name TEXT NOT NULL DEFAULT '',
				summary TEXT NOT NULL,
				detail_json TEXT NOT NULL DEFAULT '{}',
				count INTEGER NOT NULL DEFAULT 1,
				first_seen INTEGER NOT NULL,
				last_seen INTEGER NOT NULL,
				last_woke_at INTEGER NOT NULL DEFAULT 0,
				ack_by TEXT NOT NULL DEFAULT '',
				ack_at INTEGER NOT NULL DEFAULT 0,
				resolved_by TEXT NOT NULL DEFAULT '',
				resolved_at INTEGER NOT NULL DEFAULT 0
			)`,
			"CREATE UNIQUE INDEX drop_incidents_active_key ON drop_incidents(dedup_key) WHERE status != 'resolved'",
			"CREATE INDEX drop_incidents_status_seen ON drop_incidents(status, last_seen DESC, id DESC)",
			"CREATE INDEX drop_incidents_app_seen ON drop_incidents(app, last_seen DESC)",

			`CREATE TABLE drop_app_http_metrics (
				app TEXT NOT NULL,
				hour INTEGER NOT NULL,
				product TEXT NOT NULL DEFAULT '',
				product_version TEXT NOT NULL DEFAULT '',
				total INTEGER NOT NULL DEFAULT 0,
				status_4xx INTEGER NOT NULL DEFAULT 0,
				status_5xx INTEGER NOT NULL DEFAULT 0,
				status_502_503_504 INTEGER NOT NULL DEFAULT 0,
				updated INTEGER NOT NULL,
				PRIMARY KEY (app, hour)
			)`,
			"CREATE INDEX drop_app_http_metrics_product_idx ON drop_app_http_metrics(product, product_version, hour DESC)",
		)
	}, noRollback("Restore the pre-upgrade backup to roll back support and incident tables."), "1820003160_support_and_incidents.js")
}
