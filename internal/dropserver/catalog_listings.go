package dropserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func init() {
	register("catalog.listing_set", catalogListingSet)
	register("catalog.listings_import", catalogListingsImport)
}

const (
	defaultCatalogCategory    = "Hosted app"
	defaultCatalogDescription = "Official hosted app ready to launch on PocketContext Drop."
	defaultCatalogIcon        = "lucide:box"
	maxCatalogImportBatch     = 200
)

type catalogListingRow struct {
	Product                 string `db:"product"`
	DisplayName             string `db:"display_name"`
	Category                string `db:"category"`
	Tagline                 string `db:"tagline"`
	Description             string `db:"description"`
	HighlightsJSON          string `db:"highlights_json"`
	DocsURL                 string `db:"docs_url"`
	Icon                    string `db:"icon"`
	Badge                   string `db:"badge"`
	SortOrder               int    `db:"sort_order"`
	CreateNotice            string `db:"create_notice"`
	CustomDomainNotice      string `db:"custom_domain_notice"`
	CustomDomainPlaceholder string `db:"custom_domain_placeholder"`
	PublicDeepLink          int    `db:"public_deeplink"`
	UpdatedAt               int64  `db:"updated_at"`
	UpdatedBy               string `db:"updated_by"`
}

func (r catalogListingRow) toAPI(includeAudit bool) dropapi.CatalogListing {
	var highlights []string
	if strings.TrimSpace(r.HighlightsJSON) != "" {
		_ = json.Unmarshal([]byte(r.HighlightsJSON), &highlights)
	}
	out := dropapi.CatalogListing{
		Product:                 r.Product,
		DisplayName:             r.DisplayName,
		Category:                r.Category,
		Tagline:                 r.Tagline,
		Description:             r.Description,
		Highlights:              highlights,
		DocsURL:                 r.DocsURL,
		Icon:                    r.Icon,
		Badge:                   r.Badge,
		SortOrder:               r.SortOrder,
		CreateNotice:            r.CreateNotice,
		CustomDomainNotice:      r.CustomDomainNotice,
		CustomDomainPlaceholder: r.CustomDomainPlaceholder,
		PublicDeepLink:          r.PublicDeepLink != 0,
	}
	if includeAudit {
		out.UpdatedAt = r.UpdatedAt
		out.UpdatedBy = r.UpdatedBy
	}
	return out
}

func humanProductName(id string) string {
	parts := strings.Split(id, "-")
	for i, part := range parts {
		if part != "" {
			parts[i] = strings.ToUpper(part[:1]) + part[1:]
		}
	}
	return strings.Join(parts, " ")
}

func resolveCatalogListing(product string, stored *dropapi.CatalogListing, defaults dropapi.CatalogListingDefaults) dropapi.CatalogListingResolved {
	res := dropapi.CatalogListingResolved{
		Product:        product,
		DisplayName:    defaults.DisplayName,
		Category:       defaultCatalogCategory,
		Description:    defaults.Summary,
		Icon:           defaultCatalogIcon,
		SortOrder:      dropapi.DefaultCatalogSortOrder,
		PublicDeepLink: true,
	}
	if stored != nil {
		if stored.DisplayName != "" {
			res.DisplayName = stored.DisplayName
		}
		if stored.Category != "" {
			res.Category = stored.Category
		}
		res.Tagline = stored.Tagline
		if stored.Description != "" {
			res.Description = stored.Description
		}
		if len(stored.Highlights) > 0 {
			res.Highlights = append([]string(nil), stored.Highlights...)
		}
		res.DocsURL = stored.DocsURL
		if stored.Icon != "" {
			res.Icon = stored.Icon
		}
		res.Badge = stored.Badge
		res.SortOrder = stored.SortOrder
		res.CreateNotice = stored.CreateNotice
		res.CustomDomainNotice = stored.CustomDomainNotice
		res.CustomDomainPlaceholder = stored.CustomDomainPlaceholder
		res.PublicDeepLink = stored.PublicDeepLink
	}
	if res.DisplayName == "" {
		res.DisplayName = humanProductName(product)
	}
	if res.Description == "" {
		res.Description = defaultCatalogDescription
	}
	return res
}

func catalogProductExists(app core.App, product string) (bool, error) {
	var exists bool
	err := app.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM drop_official_releases WHERE product={:p})`).
		Bind(dbx.Params{"p": product}).Row(&exists)
	return exists, err
}

func loadCatalogListing(app core.App, product string, includeAudit bool) (*dropapi.CatalogListing, error) {
	var row catalogListingRow
	err := app.DB().NewQuery(`SELECT * FROM drop_catalog_listings WHERE product={:p}`).
		Bind(dbx.Params{"p": product}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := row.toAPI(includeAudit)
	return &out, nil
}

func loadCatalogListingsMap(app core.App, includeAudit bool) (map[string]dropapi.CatalogListing, error) {
	rows := []catalogListingRow{}
	if err := app.DB().NewQuery(`SELECT * FROM drop_catalog_listings`).All(&rows); err != nil {
		return nil, err
	}
	out := make(map[string]dropapi.CatalogListing, len(rows))
	for _, row := range rows {
		out[row.Product] = row.toAPI(includeAudit)
	}
	return out, nil
}

func loadManifestDefaultsForProduct(app core.App, product string) (dropapi.CatalogListingDefaults, error) {
	var row struct {
		DisplayName string `db:"display_name"`
		Summary     string `db:"summary"`
	}
	err := app.DB().NewQuery(`
		SELECT
			COALESCE(json_extract(p.manifest, '$.display_name'), '') AS display_name,
			COALESCE(json_extract(p.manifest, '$.summary'), '') AS summary
		FROM drop_official_releases r
		JOIN drop_beta_probes p ON p.digest = r.digest AND p.state = 'valid'
		WHERE r.product = {:p}
		ORDER BY
			CASE WHEN r.published > 0 AND r.archived = 0 THEN 0 WHEN r.published > 0 THEN 1 ELSE 2 END ASC,
			r.published DESC,
			r.rowid DESC
		LIMIT 1`,
	).Bind(dbx.Params{"p": product}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return dropapi.CatalogListingDefaults{}, nil
	}
	if err != nil {
		return dropapi.CatalogListingDefaults{}, err
	}
	return dropapi.CatalogListingDefaults{
		DisplayName: row.DisplayName,
		Summary:     row.Summary,
	}, nil
}

func loadManifestDefaultsMap(app core.App) (map[string]dropapi.CatalogListingDefaults, error) {
	rows := []struct {
		Product     string `db:"product"`
		DisplayName string `db:"display_name"`
		Summary     string `db:"summary"`
	}{}
	err := app.DB().NewQuery(`
		WITH ranked AS (
			SELECT
				r.product,
				COALESCE(json_extract(p.manifest, '$.display_name'), '') AS display_name,
				COALESCE(json_extract(p.manifest, '$.summary'), '') AS summary,
				ROW_NUMBER() OVER (
					PARTITION BY r.product
					ORDER BY
						CASE WHEN r.published > 0 AND r.archived = 0 THEN 0 WHEN r.published > 0 THEN 1 ELSE 2 END ASC,
						r.published DESC,
						r.rowid DESC
				) AS rn
			FROM drop_official_releases r
			JOIN drop_beta_probes p ON p.digest = r.digest AND p.state = 'valid'
		)
		SELECT product, display_name, summary FROM ranked WHERE rn = 1`,
	).All(&rows)
	if err != nil {
		return nil, err
	}
	out := make(map[string]dropapi.CatalogListingDefaults, len(rows))
	for _, r := range rows {
		out[r.Product] = dropapi.CatalogListingDefaults{
			DisplayName: r.DisplayName,
			Summary:     r.Summary,
		}
	}
	return out, nil
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func validateCatalogText(field, raw string, maxRunes int) (string, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return "", nil
	}
	if !utf8.ValidString(cleaned) || hasControlChars(cleaned) {
		return "", Invalid(field, "Must be single-line plain text without control characters.")
	}
	if utf8.RuneCountInString(cleaned) > maxRunes {
		return "", Invalid(field, "Exceeds the maximum allowed length.")
	}
	return cleaned, nil
}

func validateCatalogParagraph(field, raw string, maxRunes int) (string, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return "", nil
	}
	if !utf8.ValidString(cleaned) {
		return "", Invalid(field, "Must be valid UTF-8 text.")
	}
	// Collapse newlines/tabs to single spaces so cards remain clean plain text.
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if hasControlChars(cleaned) {
		return "", Invalid(field, "Must be plain text without control characters.")
	}
	if utf8.RuneCountInString(cleaned) > maxRunes {
		return "", Invalid(field, "Exceeds the maximum allowed length.")
	}
	return cleaned, nil
}

func validateCatalogHighlights(raw []string) ([]string, error) {
	if len(raw) > dropapi.MaxCatalogHighlights {
		return nil, Invalid("highlights", "Supply at most 6 highlights.")
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		cleaned, err := validateCatalogText("highlights", item, 140)
		if err != nil {
			return nil, err
		}
		if cleaned == "" {
			return nil, Invalid("highlights", "Highlight entries cannot be empty.")
		}
		if seen[cleaned] {
			return nil, Invalid("highlights", "Highlight entries must be unique.")
		}
		seen[cleaned] = true
		out = append(out, cleaned)
	}
	return out, nil
}

func validateCatalogDocsURL(raw string) (string, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return "", nil
	}
	if len(cleaned) > 512 || hasControlChars(cleaned) || strings.ContainsAny(cleaned, " \t\r\n") {
		return "", Invalid("docs_url", "Enter a valid https:// URL up to 512 characters.")
	}
	u, err := url.Parse(cleaned)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return "", Invalid("docs_url", "docs_url must be a valid https:// URL without embedded credentials.")
	}
	return cleaned, nil
}

func validateCatalogIcon(raw string) (string, error) {
	cleaned := strings.TrimSpace(raw)
	if !dropapi.ValidCatalogIcon(cleaned) {
		return "", Invalid("icon", "Choose a supported catalog icon preset (brand:* or lucide:*).")
	}
	return cleaned, nil
}

func validateCatalogPlaceholder(raw string) (string, error) {
	cleaned := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if cleaned == "" {
		return "", nil
	}
	if len(cleaned) > 64 || !customHostnamePattern.MatchString(cleaned) {
		return "", Invalid("custom_domain_placeholder", "Enter a valid example hostname such as www.yourdomain.com.")
	}
	return cleaned, nil
}

func applyCatalogListingPatch(app core.App, actorID string, in *dropapi.CatalogListingSetInput) (dropapi.CatalogListing, []string, error) {
	product := strings.TrimSpace(in.Product)
	if !slugPattern.MatchString(product) {
		return dropapi.CatalogListing{}, nil, Invalid("product", "Choose a valid catalog product slug.")
	}
	if in.Reset {
		if in.DisplayName != nil || in.Category != nil || in.Tagline != nil || in.Description != nil ||
			in.Highlights != nil || in.DocsURL != nil || in.Icon != nil || in.Badge != nil ||
			in.SortOrder != nil || in.CreateNotice != nil || in.CustomDomainNotice != nil ||
			in.CustomDomainPlaceholder != nil || in.PublicDeepLink != nil {
			return dropapi.CatalogListing{}, nil, Invalid("reset", "Pass reset:true alone to clear all listing overrides.")
		}
		if err := waitExec(app, `DELETE FROM drop_catalog_listings WHERE product={:p}`, dbx.Params{"p": product}); err != nil {
			return dropapi.CatalogListing{}, nil, err
		}
		return dropapi.CatalogListing{
			Product:        product,
			SortOrder:      dropapi.DefaultCatalogSortOrder,
			PublicDeepLink: true,
		}, []string{"reset"}, nil
	}

	cur, err := loadCatalogListing(app, product, true)
	if err != nil {
		return dropapi.CatalogListing{}, nil, err
	}
	next := dropapi.CatalogListing{
		Product:        product,
		SortOrder:      dropapi.DefaultCatalogSortOrder,
		PublicDeepLink: true,
	}
	if cur != nil {
		next = *cur
	}

	var changed []string
	if in.DisplayName != nil {
		v, err := validateCatalogText("display_name", *in.DisplayName, 80)
		if err != nil {
			return dropapi.CatalogListing{}, nil, err
		}
		if next.DisplayName != v {
			next.DisplayName = v
			changed = append(changed, "display_name")
		}
	}
	if in.Category != nil {
		v, err := validateCatalogText("category", *in.Category, 48)
		if err != nil {
			return dropapi.CatalogListing{}, nil, err
		}
		if next.Category != v {
			next.Category = v
			changed = append(changed, "category")
		}
	}
	if in.Tagline != nil {
		v, err := validateCatalogText("tagline", *in.Tagline, 140)
		if err != nil {
			return dropapi.CatalogListing{}, nil, err
		}
		if next.Tagline != v {
			next.Tagline = v
			changed = append(changed, "tagline")
		}
	}
	if in.Description != nil {
		v, err := validateCatalogParagraph("description", *in.Description, 600)
		if err != nil {
			return dropapi.CatalogListing{}, nil, err
		}
		if next.Description != v {
			next.Description = v
			changed = append(changed, "description")
		}
	}
	if in.Highlights != nil {
		v, err := validateCatalogHighlights(*in.Highlights)
		if err != nil {
			return dropapi.CatalogListing{}, nil, err
		}
		if !slices.Equal(next.Highlights, v) {
			next.Highlights = v
			changed = append(changed, "highlights")
		}
	}
	if in.DocsURL != nil {
		v, err := validateCatalogDocsURL(*in.DocsURL)
		if err != nil {
			return dropapi.CatalogListing{}, nil, err
		}
		if next.DocsURL != v {
			next.DocsURL = v
			changed = append(changed, "docs_url")
		}
	}
	if in.Icon != nil {
		v, err := validateCatalogIcon(*in.Icon)
		if err != nil {
			return dropapi.CatalogListing{}, nil, err
		}
		if next.Icon != v {
			next.Icon = v
			changed = append(changed, "icon")
		}
	}
	if in.Badge != nil {
		v, err := validateCatalogText("badge", *in.Badge, 24)
		if err != nil {
			return dropapi.CatalogListing{}, nil, err
		}
		if next.Badge != v {
			next.Badge = v
			changed = append(changed, "badge")
		}
	}
	if in.SortOrder != nil {
		v := *in.SortOrder
		if v < 0 || v > dropapi.MaxCatalogSortOrder {
			return dropapi.CatalogListing{}, nil, Invalid("sort_order", "sort_order must be between 0 and 100000.")
		}
		if next.SortOrder != v {
			next.SortOrder = v
			changed = append(changed, "sort_order")
		}
	}
	if in.CreateNotice != nil {
		v, err := validateCatalogParagraph("create_notice", *in.CreateNotice, 600)
		if err != nil {
			return dropapi.CatalogListing{}, nil, err
		}
		if next.CreateNotice != v {
			next.CreateNotice = v
			changed = append(changed, "create_notice")
		}
	}
	if in.CustomDomainNotice != nil {
		v, err := validateCatalogParagraph("custom_domain_notice", *in.CustomDomainNotice, 600)
		if err != nil {
			return dropapi.CatalogListing{}, nil, err
		}
		if next.CustomDomainNotice != v {
			next.CustomDomainNotice = v
			changed = append(changed, "custom_domain_notice")
		}
	}
	if in.CustomDomainPlaceholder != nil {
		v, err := validateCatalogPlaceholder(*in.CustomDomainPlaceholder)
		if err != nil {
			return dropapi.CatalogListing{}, nil, err
		}
		if next.CustomDomainPlaceholder != v {
			next.CustomDomainPlaceholder = v
			changed = append(changed, "custom_domain_placeholder")
		}
	}
	if in.PublicDeepLink != nil {
		v := *in.PublicDeepLink
		if next.PublicDeepLink != v {
			next.PublicDeepLink = v
			changed = append(changed, "public_deeplink")
		}
	}

	highlightsToStore := next.Highlights
	if highlightsToStore == nil {
		highlightsToStore = []string{}
	}
	highlightsJSON, err := json.Marshal(highlightsToStore)
	if err != nil {
		return dropapi.CatalogListing{}, nil, err
	}
	pubDL := 0
	if next.PublicDeepLink {
		pubDL = 1
	}
	if err := waitExec(app, `
		INSERT INTO drop_catalog_listings(
			product, display_name, category, tagline, description, highlights_json,
			docs_url, icon, badge, sort_order, create_notice,
			custom_domain_notice, custom_domain_placeholder, public_deeplink,
			updated_at, updated_by
		) VALUES (
			{:product}, {:display_name}, {:category}, {:tagline}, {:description}, {:highlights_json},
			{:docs_url}, {:icon}, {:badge}, {:sort_order}, {:create_notice},
			{:custom_domain_notice}, {:custom_domain_placeholder}, {:public_deeplink},
			unixepoch(), {:updated_by}
		)
		ON CONFLICT(product) DO UPDATE SET
			display_name = excluded.display_name,
			category = excluded.category,
			tagline = excluded.tagline,
			description = excluded.description,
			highlights_json = excluded.highlights_json,
			docs_url = excluded.docs_url,
			icon = excluded.icon,
			badge = excluded.badge,
			sort_order = excluded.sort_order,
			create_notice = excluded.create_notice,
			custom_domain_notice = excluded.custom_domain_notice,
			custom_domain_placeholder = excluded.custom_domain_placeholder,
			public_deeplink = excluded.public_deeplink,
			updated_at = excluded.updated_at,
			updated_by = excluded.updated_by`,
		dbx.Params{
			"product":                   product,
			"display_name":              next.DisplayName,
			"category":                  next.Category,
			"tagline":                   next.Tagline,
			"description":               next.Description,
			"highlights_json":           string(highlightsJSON),
			"docs_url":                  next.DocsURL,
			"icon":                      next.Icon,
			"badge":                     next.Badge,
			"sort_order":                next.SortOrder,
			"create_notice":             next.CreateNotice,
			"custom_domain_notice":      next.CustomDomainNotice,
			"custom_domain_placeholder": next.CustomDomainPlaceholder,
			"public_deeplink":           pubDL,
			"updated_by":                actorID,
		}); err != nil {
		return dropapi.CatalogListing{}, nil, err
	}
	saved, err := loadCatalogListing(app, product, true)
	if err != nil {
		return dropapi.CatalogListing{}, nil, err
	}
	if saved == nil {
		return next, changed, nil
	}
	return *saved, changed, nil
}

func catalogListingSet(c *Ctx, in *dropapi.CatalogListingSetInput) (any, error) {
	product := strings.TrimSpace(in.Product)
	if !slugPattern.MatchString(product) {
		return nil, Invalid("product", "Choose a valid catalog product slug.")
	}
	exists, err := catalogProductExists(c.App, product)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, NotFound("Catalog product")
	}
	saved, changed, err := applyCatalogListingPatch(c.App, c.Auth.Id, in)
	if err != nil {
		return nil, err
	}
	defaults, err := loadManifestDefaultsForProduct(c.App, product)
	if err != nil {
		return nil, err
	}
	var listingPtr *dropapi.CatalogListing
	if !in.Reset {
		listingPtr = &saved
	}
	resolved := resolveCatalogListing(product, listingPtr, defaults)
	c.Event(Event{Detail: map[string]any{
		"product": product,
		"changed": changed,
		"reset":   in.Reset,
	}})
	return map[string]any{
		"product":           product,
		"listing":           listingPtr,
		"manifest_defaults": defaults,
		"resolved":          resolved,
	}, nil
}

type catalogImportSkip struct {
	Product string `json:"product"`
	Reason  string `json:"reason"`
}

func catalogListingsImport(c *Ctx, in *dropapi.CatalogListingsImportInput) (any, error) {
	if in.Schema != "" && in.Schema != dropapi.CatalogListingsSchema {
		return nil, Invalid("schema", "schema must be "+dropapi.CatalogListingsSchema+".")
	}
	if len(in.Listings) == 0 {
		return nil, Invalid("listings", "Supply at least one catalog listing to import.")
	}
	if len(in.Listings) > maxCatalogImportBatch {
		return nil, Invalid("listings", "Import at most 200 catalog listings per call.")
	}
	onlyExisting := true
	if in.OnlyExisting != nil {
		onlyExisting = *in.OnlyExisting
	}
	seen := make(map[string]bool, len(in.Listings))
	for i := range in.Listings {
		product := strings.TrimSpace(in.Listings[i].Product)
		if !slugPattern.MatchString(product) {
			return nil, Invalid("listings", "Each listing requires a valid product slug.")
		}
		if seen[product] {
			return nil, Invalid("listings", "Duplicate product slug in import bundle: "+product+".")
		}
		if in.Listings[i].Reset {
			return nil, Invalid("listings", "Import entries cannot set reset:true.")
		}
		seen[product] = true
	}

	applied := make([]string, 0, len(in.Listings))
	skipped := make([]catalogImportSkip, 0)
	for i := range in.Listings {
		entry := in.Listings[i]
		product := strings.TrimSpace(entry.Product)
		exists, err := catalogProductExists(c.App, product)
		if err != nil {
			return nil, err
		}
		if !exists {
			if onlyExisting {
				skipped = append(skipped, catalogImportSkip{Product: product, Reason: "product_not_found"})
				continue
			}
			return nil, NotFound("Catalog product")
		}
		existing, err := loadCatalogListing(c.App, product, false)
		if err != nil {
			return nil, err
		}
		if existing != nil && !in.Overwrite {
			skipped = append(skipped, catalogImportSkip{Product: product, Reason: "already_exists"})
			continue
		}
		if _, _, err := applyCatalogListingPatch(c.App, c.Auth.Id, &entry); err != nil {
			return nil, err
		}
		applied = append(applied, product)
	}

	c.Event(Event{Detail: map[string]any{
		"applied_count": len(applied),
		"skipped_count": len(skipped),
		"applied":       applied,
		"only_existing": onlyExisting,
		"overwrite":     in.Overwrite,
	}})
	return map[string]any{
		"schema":        dropapi.CatalogListingsSchema,
		"applied":       applied,
		"skipped":       skipped,
		"applied_count": len(applied),
		"skipped_count": len(skipped),
	}, nil
}

type catalogDeepLinkTarget struct {
	Product     string
	DisplayName string
	Icon        string
}

// catalogPublicDeepLinkTarget resolves a published catalog product for the
// unauthenticated sign-in screen without echoing untrusted slugs or leaking
// internal Enterprise apps.
func catalogPublicDeepLinkTarget(app core.App, product string) *catalogDeepLinkTarget {
	product = strings.TrimSpace(product)
	if !slugPattern.MatchString(product) || isEnterpriseEdition(app) {
		return nil
	}
	var row struct {
		DisplayName string `db:"display_name"`
		Summary     string `db:"summary"`
	}
	err := app.DB().NewQuery(`
		SELECT
			COALESCE((SELECT json_extract(p.manifest, '$.display_name') FROM drop_beta_probes p WHERE p.digest = r.digest AND p.state = 'valid' LIMIT 1), '') AS display_name,
			COALESCE((SELECT json_extract(p.manifest, '$.summary') FROM drop_beta_probes p WHERE p.digest = r.digest AND p.state = 'valid' LIMIT 1), '') AS summary
		FROM drop_official_releases r
		WHERE r.product = {:p} AND r.published > 0 AND r.archived = 0
		ORDER BY r.published DESC
		LIMIT 1`,
	).Bind(dbx.Params{"p": product}).One(&row)
	if err != nil {
		return nil
	}
	stored, err := loadCatalogListing(app, product, false)
	if err != nil {
		return nil
	}
	if stored != nil && !stored.PublicDeepLink {
		return nil
	}
	resolved := resolveCatalogListing(product, stored, dropapi.CatalogListingDefaults{
		DisplayName: row.DisplayName,
		Summary:     row.Summary,
	})
	return &catalogDeepLinkTarget{
		Product:     product,
		DisplayName: resolved.DisplayName,
		Icon:        resolved.Icon,
	}
}
