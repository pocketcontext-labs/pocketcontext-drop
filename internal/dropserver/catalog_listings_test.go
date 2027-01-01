package dropserver_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func seedPublishedCatalogProduct(t *testing.T, h *droptest.Hosted, product, version, displayName, summary string, published int64) string {
	t.Helper()
	sum := sha256.Sum256([]byte(product + ":" + version + ":" + displayName))
	digest := hex.EncodeToString(sum[:])
	manifestObj := map[string]any{
		"schema":       "drop.manifest/v1",
		"app":          product,
		"version":      version,
		"display_name": displayName,
		"summary":      summary,
		"http_port":    8080,
		"hook_port":    8081,
		"health":       "tcp",
		"hooks":        []string{"resume", "suspend", "terminate"},
		"requires":     []string{"persistent_volume", "custom_domain_v1"},
		"minimum": map[string]any{
			"memory_mib":   256,
			"cpu_quarters": 1,
			"disk_mib":     2048,
		},
	}
	manifestBytes, err := json.Marshal(manifestObj)
	if err != nil {
		t.Fatal(err)
	}
	db := h.App.DB()
	if _, err := db.NewQuery(`INSERT OR IGNORE INTO drop_official_products(product, prefix) VALUES({:p}, {:p})`).
		Bind(dbx.Params{"p": product}).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.NewQuery(`INSERT INTO drop_official_releases(digest, product, version, size, min_size, published, archived, commit_url, built_by)
		VALUES({:d}, {:p}, {:v}, 4096, 1, {:pub}, 0, {:commit}, {:owner})`).
		Bind(dbx.Params{
			"d":      digest,
			"p":      product,
			"v":      version,
			"pub":    published,
			"commit": "https://github.com/pocketcontext-labs/pocketcontext-" + product + "/commit/" + digest[:40],
			"owner":  h.Owner().Id,
		}).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.NewQuery(`INSERT OR REPLACE INTO drop_beta_catalog(digest, approved) VALUES({:d}, 1)`).
		Bind(dbx.Params{"d": digest}).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.NewQuery(`INSERT OR REPLACE INTO drop_beta_probes(digest, contract, state, manifest) VALUES({:d}, 2, 'valid', {:m})`).
		Bind(dbx.Params{"d": digest, "m": string(manifestBytes)}).Execute(); err != nil {
		t.Fatal(err)
	}
	return digest
}

func TestCatalogListingsLifecycleValidationAndIsolation(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	userRec, user := h.User("alice@example.test", "user")
	_, builder := h.User("bob@example.test", "builder")
	node := h.MustOp(admin, "node.create", map[string]any{"name": "listing-node", "host_id": hostA})
	_, nodeToken := h.NodeLogin("listing-node", node["password"].(string))

	seedPublishedCatalogProduct(t, h, "alpha", "1.0.0", "Alpha Manifest Name", "Alpha manifest summary.", 100)
	betaDigest := seedPublishedCatalogProduct(t, h, "beta", "1.0.0", "Beta Manifest Name", "Beta manifest summary.", 200)

	// Non-admin callers (user, builder, node) are refused on listing_set & listings_import.
	for name, tok := range map[string]string{"user": user, "builder": builder, "node": nodeToken} {
		for _, opName := range []string{"catalog.listing_set", "catalog.listings_import"} {
			r := h.Op(tok, opName, map[string]any{"product": "alpha"})
			if r.Status != http.StatusForbidden {
				t.Errorf("%s %s = %d %s, want 403", name, opName, r.Status, r.Raw)
			}
		}
	}

	// Unknown product is rejected with 404 (prevents orphan rows/typos).
	if r := h.Op(admin, "catalog.listing_set", map[string]any{"product": "no-such-app", "tagline": "x"}); r.Status != http.StatusNotFound {
		t.Fatalf("unknown product = %d %s, want 404", r.Status, r.Raw)
	}

	// Strict validation: non-https docs_url, unknown icon preset, >6 highlights, out-of-range sort_order, reset+fields.
	badInputs := []map[string]any{
		{"product": "alpha", "docs_url": "javascript:alert(1)"},
		{"product": "alpha", "docs_url": "http://example.com/docs"},
		{"product": "alpha", "docs_url": "https://user:pass@example.com/docs"},
		{"product": "alpha", "icon": "svg:<script>"},
		{"product": "alpha", "icon": "lucide:not-a-real-icon"},
		{"product": "alpha", "highlights": []string{"1", "2", "3", "4", "5", "6", "7"}},
		{"product": "alpha", "highlights": []string{"dup", "dup"}},
		{"product": "alpha", "highlights": []string{"   "}},
		{"product": "alpha", "sort_order": -1},
		{"product": "alpha", "sort_order": 100001},
		{"product": "alpha", "custom_domain_placeholder": "not a hostname!"},
		{"product": "alpha", "reset": true, "tagline": "conflict"},
	}
	for i, input := range badInputs {
		if r := h.Op(admin, "catalog.listing_set", input); r.Status != http.StatusBadRequest {
			t.Errorf("badInput[%d] %v = %d %s, want 400", i, input, r.Status, r.Raw)
		}
	}

	// Customize beta with lower sort_order than alpha so beta appears first.
	setRes := h.MustOp(admin, "catalog.listing_set", map[string]any{
		"product":                   "beta",
		"display_name":              "Beta Curated",
		"category":                  "Internal tools",
		"tagline":                   "Curated tagline for Beta.",
		"description":               "Full curated description for Beta.",
		"highlights":                []string{"First highlight", "Second highlight"},
		"docs_url":                  "https://docs.example.test/beta/",
		"icon":                      "lucide:database",
		"badge":                     "New",
		"sort_order":                5,
		"create_notice":             "Custom domain required before going live.",
		"custom_domain_notice":      "Attach a custom domain below to serve Beta publicly.",
		"custom_domain_placeholder": "beta.example.com",
	})
	resolved, _ := setRes["resolved"].(map[string]any)
	if resolved["display_name"] != "Beta Curated" || resolved["icon"] != "lucide:database" {
		t.Fatalf("unexpected resolved listing: %+v", resolved)
	}

	// Non-admin catalog.list returns beta first (sort_order 5 < alpha default 1000),
	// with resolved metadata and without admin-only fields.
	listRes := h.MustOp(user, "catalog.list", map[string]any{})
	releases, _ := listRes["releases"].([]any)
	if len(releases) != 2 {
		t.Fatalf("releases count = %d, want 2", len(releases))
	}
	first := releases[0].(map[string]any)
	second := releases[1].(map[string]any)
	if first["product"] != "beta" || first["display_name"] != "Beta Curated" || first["category"] != "Internal tools" || first["badge"] != "New" || first["create_notice"] != "Custom domain required before going live." {
		t.Fatalf("first release mismatch: %+v", first)
	}
	if second["product"] != "alpha" || second["display_name"] != "Alpha Manifest Name" || second["description"] != "Alpha manifest summary." || second["icon"] != "lucide:box" {
		t.Fatalf("second release mismatch (manifest fallback): %+v", second)
	}
	if _, hasAudit := first["updated_by"]; hasAudit {
		t.Fatalf("non-admin catalog.list leaked updated_by: %+v", first)
	}

	// Non-admin catalog.apps hides raw admin listing object; admin catalog.apps includes listing & manifest_defaults.
	userApps := h.MustOp(user, "catalog.apps", map[string]any{})
	if apps, _ := userApps["apps"].([]any); len(apps) != 2 {
		t.Fatalf("user catalog.apps = %+v", userApps)
	} else if _, hasListing := apps[0].(map[string]any)["listing"]; hasListing {
		t.Fatalf("non-admin catalog.apps should not expose raw listing audit object")
	}
	adminApps := h.MustOp(admin, "catalog.apps", map[string]any{"sort": "order"})
	if apps, _ := adminApps["apps"].([]any); len(apps) != 2 || apps[0].(map[string]any)["product"] != "beta" {
		t.Fatalf("admin catalog.apps sort=order = %+v", adminApps)
	}

	// Batch import with safe defaults (only_existing=true, overwrite=false):
	// beta is skipped (already_exists), alpha is applied, ghost is skipped (product_not_found).
	imp := h.MustOp(admin, "catalog.listings_import", map[string]any{
		"schema": dropapi.CatalogListingsSchema,
		"listings": []map[string]any{
			{"product": "beta", "tagline": "Should not overwrite"},
			{"product": "alpha", "category": "Imported", "tagline": "Alpha imported", "icon": "lucide:sparkles", "sort_order": 20},
			{"product": "ghost", "tagline": "Not installed"},
		},
	})
	if int(imp["applied_count"].(float64)) != 1 || int(imp["skipped_count"].(float64)) != 2 {
		t.Fatalf("unexpected default import result: %+v", imp)
	}

	// With overwrite=true, beta is updated; with only_existing=false, ghost fails with 404 atomically.
	impOver := h.MustOp(admin, "catalog.listings_import", map[string]any{
		"schema":    dropapi.CatalogListingsSchema,
		"overwrite": true,
		"listings": []map[string]any{
			{"product": "beta", "tagline": "Overwritten tagline"},
		},
	})
	if int(impOver["applied_count"].(float64)) != 1 {
		t.Fatalf("overwrite import = %+v", impOver)
	}
	if r := h.Op(admin, "catalog.listings_import", map[string]any{
		"only_existing": false,
		"listings":      []map[string]any{{"product": "ghost", "tagline": "Missing"}},
	}); r.Status != http.StatusNotFound {
		t.Fatalf("only_existing=false missing product = %d %s, want 404", r.Status, r.Raw)
	}

	// Verify app.get and custom_domain.get surface custom_domain_notice & placeholder.
	appsCol, err := h.App.FindCollectionByNameOrId("apps")
	if err != nil {
		t.Fatal(err)
	}
	betaApp := newSyntheticCatalogApp(appsCol, userRec.Id, "beta-inst1", "beta", betaDigest)
	if err := h.App.Save(betaApp); err != nil {
		t.Fatal(err)
	}
	appDetail := h.MustOp(user, "app.get", map[string]any{"app": betaApp.Id})
	appObj := appDetail["app"].(map[string]any)
	if appObj["custom_domain_notice"] != "Attach a custom domain below to serve Beta publicly." || appObj["custom_domain_placeholder"] != "beta.example.com" {
		t.Fatalf("app.get missing custom domain listing hints: %+v", appObj)
	}
	cdView := h.MustOp(user, "custom_domain.get", map[string]any{"app": betaApp.Id})
	if cdView["notice"] != "Attach a custom domain below to serve Beta publicly." || cdView["placeholder"] != "beta.example.com" {
		t.Fatalf("custom_domain.get missing listing hints: %+v", cdView)
	}

	// Reset beta back to manifest defaults.
	resetRes := h.MustOp(admin, "catalog.listing_set", map[string]any{"product": "beta", "reset": true})
	if resetRes["listing"] != nil {
		t.Fatalf("expected nil listing after reset: %+v", resetRes)
	}
	if resetRes["resolved"].(map[string]any)["display_name"] != "Beta Manifest Name" {
		t.Fatalf("expected manifest fallback after reset: %+v", resetRes)
	}
}

func TestCatalogPublicDeepLinkAuthModeHeaders(t *testing.T) {
	// Standard edition: emits X-Drop-Target-* only for active published products with public_deeplink=true.
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	seedPublishedCatalogProduct(t, h, "echo", "0.6.0", "PocketContext Echo", "WhatsApp mirror", 100)
	h.MustOp(admin, "catalog.listing_set", map[string]any{
		"product":      "echo",
		"display_name": "PocketContext Echo",
		"icon":         "brand:echo",
	})

	w := h.Request(http.MethodGet, "/api/bundle/auth-mode?product=echo", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("auth-mode?product=echo: %d %s", w.Code, w.Body)
	}
	if w.Header().Get("X-Drop-Target-Product") != "echo" ||
		w.Header().Get("X-Drop-Target-Name") != "PocketContext%20Echo" ||
		w.Header().Get("X-Drop-Target-Icon") != "brand:echo" {
		t.Fatalf("unexpected target headers: %v", w.Header())
	}

	// Unknown or malformed slug never echoes headers.
	for _, q := range []string{"untrusted-slug", "../etc", "INVALID"} {
		w2 := h.Request(http.MethodGet, "/api/bundle/auth-mode?product="+q, "", "")
		if w2.Code != http.StatusOK || w2.Header().Get("X-Drop-Target-Product") != "" {
			t.Fatalf("query %q should not emit target headers: %d %v", q, w2.Code, w2.Header())
		}
	}

	// Disabling public_deeplink hides the target headers immediately.
	h.MustOp(admin, "catalog.listing_set", map[string]any{
		"product":         "echo",
		"public_deeplink": false,
	})
	w3 := h.Request(http.MethodGet, "/api/bundle/auth-mode?product=echo", "", "")
	if w3.Header().Get("X-Drop-Target-Product") != "" {
		t.Fatalf("public_deeplink=false should suppress headers: %v", w3.Header())
	}

	// Enterprise Demo edition: never emits target headers (anti-enumeration), AND demo_admin is allowed to edit listings.
	ent := droptest.NewHosted(t, droptest.Options{
		EnterpriseDemo: dropserver.EnterpriseDemoConfig{
			Enabled:         true,
			JITDomains:      []string{"acme.example"},
			StartingCredits: 5000,
			AppLimit:        10,
			OrgName:         "Acme",
		},
	})
	seedPublishedCatalogProduct(t, ent, "payroll", "1.0.0", "Internal Payroll", "Private HR app", 100)
	wEnt := ent.Request(http.MethodGet, "/api/bundle/auth-mode?product=payroll", "", "")
	if wEnt.Header().Get("X-Drop-Target-Product") != "" {
		t.Fatalf("enterprise_demo must never leak catalog products on auth-mode: %v", wEnt.Header())
	}

	// Demo user switches to demo_admin and can customize catalog listings per design decision.
	alice := ent.SignIn("alice@acme.example").Token
	ent.MustOp(alice, "demo.set_role", map[string]any{"role": "admin"})
	demoSet := ent.MustOp(alice, "catalog.listing_set", map[string]any{
		"product": "payroll",
		"tagline": "Demo admin edited tagline",
	})
	if demoSet["resolved"].(map[string]any)["tagline"] != "Demo admin edited tagline" {
		t.Fatalf("demo_admin catalog.listing_set failed: %+v", demoSet)
	}
}

func TestCatalogListingsBundleMatchesServerValidation(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "catalog", "listings.json"))
	if err != nil {
		t.Fatalf("read catalog/listings.json: %v", err)
	}
	var bundle dropapi.CatalogListingsImportInput
	if err := json.Unmarshal(raw, &bundle); err != nil {
		t.Fatalf("unmarshal catalog/listings.json: %v", err)
	}
	if bundle.Schema != dropapi.CatalogListingsSchema || len(bundle.Listings) < 10 {
		t.Fatalf("unexpected bundle: schema=%q count=%d", bundle.Schema, len(bundle.Listings))
	}
	if !dropapi.ValidCatalogIcon("brand:tape") {
		t.Fatalf("brand:tape must be allowed in CatalogIconPresets")
	}
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	seedPublishedCatalogProduct(t, h, "sites", "0.3.10", "PocketContext Sites", "Static sites", 100)
	seedPublishedCatalogProduct(t, h, "echo", "0.6.0", "PocketContext Echo", "WhatsApp mirror", 200)
	seedPublishedCatalogProduct(t, h, "tape", "0.1.2", "PocketContext Tape", "YouTube mirror", 300)

	// Importing the real shipped bundle applies to published products and skips others cleanly.
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	res := h.MustOp(admin, "catalog.listings_import", payload)
	if int(res["applied_count"].(float64)) != 3 || int(res["skipped_count"].(float64)) != len(bundle.Listings)-3 {
		t.Fatalf("unexpected shipped bundle import result: %+v", res)
	}
	tapeApps := h.MustOp(admin, "catalog.apps", map[string]any{"search": "tape"})
	if rows, _ := tapeApps["apps"].([]any); len(rows) != 1 || rows[0].(map[string]any)["icon"] != "brand:tape" {
		t.Fatalf("expected tape listing to resolve brand:tape, got %+v", tapeApps)
	}
}
