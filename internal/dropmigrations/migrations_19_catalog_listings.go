package dropmigrations

import (
	"encoding/json"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

type seedCatalogListing struct {
	Product                 string
	DisplayName             string
	Category                string
	Tagline                 string
	Description             string
	Highlights              []string
	DocsURL                 string
	Icon                    string
	SortOrder               int
	CreateNotice            string
	CustomDomainNotice      string
	CustomDomainPlaceholder string
}

// 1820004200_catalog_listings creates the private drop_catalog_listings table
// for admin-managed catalog presentation metadata and conditionally backfills
// any of the 9 existing PocketContext products already present in
// drop_official_releases so live environments upgrade with zero visual drift
// while fresh/Enterprise installations start clean.
func init() {
	core.AppMigrations.Register(func(app core.App) error {
		if err := execAll(app,
			`CREATE TABLE drop_catalog_listings (
				product TEXT PRIMARY KEY,
				display_name TEXT NOT NULL DEFAULT '',
				category TEXT NOT NULL DEFAULT '',
				tagline TEXT NOT NULL DEFAULT '',
				description TEXT NOT NULL DEFAULT '',
				highlights_json TEXT NOT NULL DEFAULT '[]',
				docs_url TEXT NOT NULL DEFAULT '',
				icon TEXT NOT NULL DEFAULT '',
				badge TEXT NOT NULL DEFAULT '',
				sort_order INTEGER NOT NULL DEFAULT 1000,
				create_notice TEXT NOT NULL DEFAULT '',
				custom_domain_notice TEXT NOT NULL DEFAULT '',
				custom_domain_placeholder TEXT NOT NULL DEFAULT '',
				public_deeplink INTEGER NOT NULL DEFAULT 1 CHECK(public_deeplink IN (0,1)),
				updated_at INTEGER NOT NULL DEFAULT 0,
				updated_by TEXT NOT NULL DEFAULT ''
			)`,
			"CREATE INDEX idx_drop_catalog_listings_sort ON drop_catalog_listings(sort_order ASC, product ASC)",
		); err != nil {
			return err
		}

		seeds := []seedCatalogListing{
			{
				Product:     "crew",
				DisplayName: "PocketContext Crew",
				Category:    "AI agent board",
				Tagline:     "One board for you and your AI agents.",
				Description: "Write down what your agents should know, once. Put work on a shared board — agents pick it up, read your notes, and bring drafts back to you so nothing goes out without your approval.",
				Highlights: []string{
					"Versioned notes in folders so every agent shares context",
					"Task board with columns, comments, files, and screenshots",
					"Human review queue where finished drafts wait for your say",
				},
				DocsURL:   "https://www.pocketcontext.com/crew/",
				Icon:      "brand:crew",
				SortOrder: 10,
			},
			{
				Product:     "atlas",
				DisplayName: "PocketContext Atlas",
				Category:    "Knowledge base",
				Tagline:     "Your knowledge base, with receipts.",
				Description: "Turn scattered notes and project files into cited pages you own. Your AI agents connect the dots across sources and show where every answer came from.",
				Highlights: []string{
					"Cited pages linked back to your original notes and files",
					"Full-text search and read-only SQL via MCP, CLI, or skill",
					"Private and portable — read from desktop or mobile",
				},
				DocsURL:   "https://www.pocketcontext.com/atlas/",
				Icon:      "brand:atlas",
				SortOrder: 20,
			},
			{
				Product:     "forms",
				DisplayName: "PocketContext Forms",
				Category:    "Conversational forms",
				Tagline:     "Conversational forms, owned by you.",
				Description: "Build clean one-question-at-a-time forms, publish public links or embeds, and track completion and drop-off. Your AI agents can draft, publish, and query responses directly.",
				Highlights: []string{
					"9 screen types, 9 themes, live preview, and iframe embeds",
					"Step-by-step response saving with drop-off analytics and CSV export",
					"Draft, publish, and query responses via MCP, CLI, or read-only SQL",
				},
				DocsURL:   "https://www.pocketcontext.com/forms/",
				Icon:      "brand:forms",
				SortOrder: 30,
			},
			{
				Product:     "links",
				DisplayName: "PocketContext Links",
				Category:    "Short links & analytics",
				Tagline:     "Branded short links with real-time click analytics.",
				Description: "Create short links on your custom domain with QR codes, UTM templates, password protection, expiration, geo/device targeting, custom OG cards, and privacy-first click analytics.",
				Highlights: []string{
					"Dedicated custom short-link domain with configurable root, 404, and expiry redirects",
					"Real-time click analytics by country, device, OS, browser, referrer, UTM, and QR scans",
					"Manage short links and query click data via the Links app, CLI, MCP, or read-only SQL",
				},
				DocsURL:   "https://www.pocketcontext.com/links/",
				Icon:      "brand:links",
				SortOrder: 40,
			},
			{
				Product:     "sites",
				DisplayName: "PocketContext Sites",
				Category:    "Static sites & analytics",
				Tagline:     "Static websites with first-party analytics and forms.",
				Description: "Host static websites exclusively on your own custom domain (your Drop URL stays private for the Sites app & MCP) with immutable releases, 1-click rollbacks, cookie-free SQLite analytics, built-in contact form endpoints, and a drag-and-drop media library.",
				Highlights: []string{
					"Custom domain required to serve publicly — preview locally with your agent; Drop URL is the private Sites app & MCP only",
					"First-party cookie-free analytics with live visitors, pages, country, and referrers",
					"Built-in contact form inbox and MCP OAuth 2.1 for AI-native publishing",
				},
				DocsURL:                 "https://www.pocketcontext.com/sites/",
				Icon:                    "brand:sites",
				SortOrder:               50,
				CreateNotice:            "Custom domain required to publish publicly: For domain security and accountability, PocketContext Sites never serves public websites or previews on Drop's shared app domain—your Drop URL opens only your private PocketContext Sites app and MCP. Preview locally with your agent, publish via Sites MCP, then attach your custom domain here on Drop (requires positive Drop credits; overdraft cannot be used).",
				CustomDomainNotice:      "Private PocketContext Sites app & MCP only — custom domain required to go live: For domain security and accountability, PocketContext Sites never serves public static websites or previews on this Drop URL. Build and preview locally with your agent, publish via Sites MCP, then connect your custom domain below (or ask your agent via Drop MCP; requires positive Drop credits).",
				CustomDomainPlaceholder: "www.yourdomain.com",
			},
			{
				Product:     "echo",
				DisplayName: "PocketContext Echo",
				Category:    "Mirror · WhatsApp",
				Tagline:     "Your WhatsApp Web conversations, searchable by AI.",
				Description: "Passively mirror WhatsApp Web chats as you browse and backfill full chat histories from standard .txt exports. Everything is indexed in your private SQLite FTS5 archive and exposed over OAuth 2.1 MCP.",
				Highlights: []string{
					"Passive Chrome extension capture — no phone bridges or risky automation",
					"Import standard WhatsApp .txt chat exports with duplicate protection",
					"Instant SQLite FTS5 search and read-only SQL via UI, API, or MCP",
				},
				DocsURL:   "https://www.pocketcontext.com/echo/",
				Icon:      "brand:echo",
				SortOrder: 60,
			},
			{
				Product:     "wire",
				DisplayName: "PocketContext Wire",
				Category:    "Mirror · Telegram",
				Tagline:     "Your Telegram Web archive, indexed in SQLite FTS5.",
				Description: "Passively mirror Telegram Web chats, channels, and threads as you read, and backfill years of history from Telegram Desktop result.json exports — searchable via SQLite FTS5 and OAuth 2.1 MCP.",
				Highlights: []string{
					"Passive Chrome extension captures active chats, channels, and replies",
					"Deterministic Telegram Desktop result.json backfill with deduplication",
					"Instant SQLite FTS5 search and read-only SQL via UI, API, or MCP",
				},
				DocsURL:   "https://www.pocketcontext.com/wire/",
				Icon:      "brand:wire",
				SortOrder: 70,
			},
			{
				Product:     "pulse",
				DisplayName: "PocketContext Pulse",
				Category:    "Mirror · LinkedIn",
				Tagline:     "Your LinkedIn memory archive, searchable by SQL & AI.",
				Description: "Passively mirror LinkedIn posts, profiles, messages, and network updates as you browse, with opt-in rate-limited Autopilot and official CSV archive backfill — indexed in SQLite FTS5 for your AI agents.",
				Highlights: []string{
					"Passive Chrome extension capture plus opt-in rate-limited Autopilot",
					"Import official LinkedIn CSV exports for connections, messages, and posts",
					"Full-text FTS5 search and read-only SQL via UI, API, or OAuth 2.1 MCP",
				},
				DocsURL:   "https://www.pocketcontext.com/pulse/",
				Icon:      "brand:pulse",
				SortOrder: 80,
			},
			{
				Product:     "mail",
				DisplayName: "PocketContext Mail",
				Category:    "Mirror · Gmail",
				Tagline:     "Your Gmail Web archive with explicit ON/OFF control.",
				Description: "Passively mirror Gmail Web threads into your own single-binary SQLite FTS5 archive with an explicit ON/OFF Autopilot toggle — no brittle IMAP credentials or third-party cloud inbox access.",
				Highlights: []string{
					"Passive Gmail Web Chrome extension with an explicit ON/OFF Autopilot switch",
					"Structured thread, sender, and body indexing with SQLite FTS5 ranking",
					"Scoped AI agent access and read-only SQL via UI, API, or OAuth 2.1 MCP",
				},
				DocsURL:   "https://www.pocketcontext.com/mail/",
				Icon:      "brand:mail",
				SortOrder: 90,
			},
		}

		for _, s := range seeds {
			highlightsJSON, err := json.Marshal(s.Highlights)
			if err != nil {
				return err
			}
			if _, err := app.DB().NewQuery(`
				INSERT OR IGNORE INTO drop_catalog_listings(
					product, display_name, category, tagline, description, highlights_json,
					docs_url, icon, badge, sort_order, create_notice,
					custom_domain_notice, custom_domain_placeholder, public_deeplink,
					updated_at, updated_by
				)
				SELECT
					{:product}, {:display_name}, {:category}, {:tagline}, {:description}, {:highlights_json},
					{:docs_url}, {:icon}, '', {:sort_order}, {:create_notice},
					{:custom_domain_notice}, {:custom_domain_placeholder}, 1,
					unixepoch(), ''
				WHERE EXISTS (SELECT 1 FROM drop_official_releases WHERE product = {:product})`,
			).Bind(dbx.Params{
				"product":                   s.Product,
				"display_name":              s.DisplayName,
				"category":                  s.Category,
				"tagline":                   s.Tagline,
				"description":               s.Description,
				"highlights_json":           string(highlightsJSON),
				"docs_url":                  s.DocsURL,
				"icon":                      s.Icon,
				"sort_order":                s.SortOrder,
				"create_notice":             s.CreateNotice,
				"custom_domain_notice":      s.CustomDomainNotice,
				"custom_domain_placeholder": s.CustomDomainPlaceholder,
			}).Execute(); err != nil {
				return err
			}
		}
		return nil
	}, func(app core.App) error {
		return execAll(app, "DROP TABLE IF EXISTS drop_catalog_listings")
	}, "1820004200_catalog_listings.js")
}
