package dropserver

import (
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func init() {
	register("catalog.apps", catalogApps)
	register("catalog.releases", catalogReleases)
}

type catalogAppRow struct {
	Product           string                          `db:"product" json:"product"`
	Prefix            string                          `db:"prefix" json:"prefix,omitempty"`
	DisplayName       string                          `db:"-" json:"display_name,omitempty"`
	Category          string                          `db:"-" json:"category,omitempty"`
	Icon              string                          `db:"-" json:"icon,omitempty"`
	SortOrder         int                             `db:"sort_order" json:"sort_order"`
	HasCustomListing  bool                            `db:"-" json:"has_custom_listing,omitempty"`
	Listing           *dropapi.CatalogListing         `db:"-" json:"listing,omitempty"`
	ManifestDefaults  *dropapi.CatalogListingDefaults `db:"-" json:"manifest_defaults,omitempty"`
	CurrentVersion    string                          `db:"current_version" json:"current_version,omitempty"`
	CurrentSHA256     string                          `db:"current_sha256" json:"current_sha256,omitempty"`
	CurrentSizeBytes  int64                           `db:"current_size_bytes" json:"current_size_bytes,omitempty"`
	CurrentPublished  int64                           `db:"current_published" json:"current_published,omitempty"`
	MinimumMultiplier int                             `db:"minimum_multiplier" json:"minimum_multiplier,omitempty"`
	Retired           bool                            `db:"retired" json:"retired,omitempty"`
	StagedCount       int                             `db:"staged_count" json:"staged_count,omitempty"`
	StagedVersion     string                          `db:"staged_version" json:"staged_version,omitempty"`
	TotalReleases     int                             `db:"total_releases" json:"total_releases,omitempty"`
	ActiveInstalls    int                             `db:"active_installs" json:"active_installs,omitempty"`
	BehindCount       int                             `db:"behind_count" json:"behind_count,omitempty"`
	Updated           int64                           `db:"updated" json:"updated,omitempty"`
	Total             int                             `db:"total" json:"-"`
}

type catalogAppsSummary struct {
	TotalApps          int `db:"total_apps" json:"total_apps"`
	ActiveApps         int `db:"active_apps" json:"active_apps"`
	StagedApps         int `db:"staged_apps" json:"staged_apps"`
	RetiredApps        int `db:"retired_apps" json:"retired_apps"`
	TotalReleases      int `db:"total_releases" json:"total_releases"`
	StagedReleases     int `db:"staged_releases" json:"staged_releases"`
	PendingSubmissions int `db:"pending_submissions" json:"pending_submissions"`
}

func catalogApps(c *Ctx, in *dropapi.CatalogAppsInput) (any, error) {
	limit := in.Limit
	if limit == 0 {
		limit = 25
	}
	limit, _, err := page(limit, 0)
	if err != nil {
		return nil, err
	}
	if in.Offset < 0 || in.Offset > 10_000_000 || len(in.Search) > 254 {
		return nil, Invalid("filters", "Choose a supported catalog filter.")
	}
	if !slices.Contains([]string{"", "active", "staged", "retired"}, in.Status) {
		return nil, Invalid("status", "Choose a supported catalog status filter.")
	}
	if !slices.Contains([]string{"", "updated", "name", "order", "installs", "behind"}, in.Sort) {
		return nil, Invalid("sort", "Choose a supported catalog sort order.")
	}
	if !c.Admin {
		if in.Status != "" && in.Status != "active" {
			return nil, Forbidden("Only administrators can filter staged or retired apps.")
		}
		if in.Sort == "installs" || in.Sort == "behind" {
			return nil, Forbidden("Only administrators can sort by install counts.")
		}
	}

	search := strings.ToLower(strings.TrimSpace(in.Search))
	rows := []catalogAppRow{}

	if !c.Admin {
		orderBy := "COALESCE(l.sort_order, 1000) ASC, r.published DESC, r.product ASC"
		if in.Sort == "name" {
			orderBy = "r.product ASC"
		} else if in.Sort == "updated" {
			orderBy = "r.published DESC, r.product ASC"
		}
		err = c.App.DB().NewQuery(`
			SELECT
				r.product,
				COALESCE(p.prefix, '') AS prefix,
				COALESCE(l.sort_order, 1000) AS sort_order,
				r.version AS current_version,
				r.digest AS current_sha256,
				r.size AS current_size_bytes,
				r.published AS current_published,
				r.min_size AS minimum_multiplier,
				r.published AS updated,
				COUNT(*) OVER() AS total
			FROM drop_official_releases r
			LEFT JOIN drop_official_products p ON p.product = r.product
			LEFT JOIN drop_catalog_listings l ON l.product = r.product
			WHERE r.published > 0 AND r.archived = 0
			  AND ({:search} = '' OR instr(lower(r.product), {:search}) > 0 OR instr(lower(COALESCE(p.prefix, '')), {:search}) > 0 OR instr(lower(r.version), {:search}) > 0 OR instr(lower(COALESCE(l.display_name, '')), {:search}) > 0 OR instr(lower(COALESCE(l.category, '')), {:search}) > 0)
			ORDER BY `+orderBy+`
			LIMIT {:limit} OFFSET {:offset}`).
			Bind(dbx.Params{"search": search, "limit": limit, "offset": in.Offset}).All(&rows)
		if err != nil {
			return nil, err
		}
		listings, err := loadCatalogListingsMap(c.App, false)
		if err != nil {
			return nil, err
		}
		defaultsMap, err := loadManifestDefaultsMap(c.App)
		if err != nil {
			return nil, err
		}
		for i := range rows {
			var stored *dropapi.CatalogListing
			if l, ok := listings[rows[i].Product]; ok {
				copyL := l
				stored = &copyL
			}
			resolved := resolveCatalogListing(rows[i].Product, stored, defaultsMap[rows[i].Product])
			rows[i].DisplayName = resolved.DisplayName
			rows[i].Category = resolved.Category
			rows[i].Icon = resolved.Icon
			rows[i].SortOrder = resolved.SortOrder
		}
		total := 0
		if len(rows) > 0 {
			total = rows[0].Total
		}
		return map[string]any{"apps": rows, "total": total}, nil
	}

	orderBy := "updated DESC, product ASC"
	switch in.Sort {
	case "name":
		orderBy = "product ASC"
	case "order":
		orderBy = "sort_order ASC, updated DESC, product ASC"
	case "installs":
		orderBy = "active_installs DESC, updated DESC, product ASC"
	case "behind":
		orderBy = "behind_count DESC, active_installs DESC, product ASC"
	}

	err = c.App.DB().NewQuery(`
		WITH rel_agg AS (
			SELECT
				product,
				COUNT(*) AS total_releases,
				SUM(CASE WHEN published = 0 THEN 1 ELSE 0 END) AS staged_count,
				MAX(CASE WHEN published = 0 THEN rowid ELSE 0 END) AS latest_staged_rowid,
				MAX(published) AS latest_published,
				MAX(rowid) AS latest_rowid
			FROM drop_official_releases
			GROUP BY product
		),
		install_agg AS (
			SELECT
				official_product AS product,
				COUNT(*) AS active_installs
			FROM apps
			WHERE deleting = 0 AND official_product != ''
			GROUP BY official_product
		),
		cur_install_agg AS (
			SELECT
				a.official_product AS product,
				COUNT(*) AS current_installs
			FROM apps a
			JOIN drop_official_releases r
				ON r.product = a.official_product AND r.digest = a.official_target AND r.published > 0 AND r.archived = 0
			WHERE a.deleting = 0 AND a.official_product != ''
			GROUP BY a.official_product
		),
		directory AS (
			SELECT
				ra.product,
				COALESCE(p.prefix, '') AS prefix,
				COALESCE(l.sort_order, 1000) AS sort_order,
				COALESCE(l.display_name, '') AS listing_display_name,
				COALESCE(l.category, '') AS listing_category,
				COALESCE(cur.version, last_pub.version, '') AS current_version,
				COALESCE(cur.digest, last_pub.digest, '') AS current_sha256,
				COALESCE(cur.size, last_pub.size, 0) AS current_size_bytes,
				COALESCE(cur.published, last_pub.published, 0) AS current_published,
				COALESCE(cur.min_size, last_pub.min_size, 0) AS minimum_multiplier,
				CASE WHEN cur.digest IS NULL THEN 1 ELSE 0 END AS retired,
				ra.staged_count,
				COALESCE(stg.version, '') AS staged_version,
				ra.total_releases,
				COALESCE(ia.active_installs, 0) AS active_installs,
				CASE WHEN cur.digest IS NULL THEN 0 ELSE COALESCE(ia.active_installs, 0) - COALESCE(cia.current_installs, 0) END AS behind_count,
				CASE WHEN ra.latest_published > 0 THEN ra.latest_published ELSE ra.latest_rowid END AS updated
			FROM rel_agg ra
			LEFT JOIN drop_official_products p ON p.product = ra.product
			LEFT JOIN drop_catalog_listings l ON l.product = ra.product
			LEFT JOIN drop_official_releases cur ON cur.product = ra.product AND cur.published > 0 AND cur.archived = 0
			LEFT JOIN drop_official_releases last_pub ON last_pub.product = ra.product AND ra.latest_published > 0 AND last_pub.published = ra.latest_published
			LEFT JOIN drop_official_releases stg ON ra.latest_staged_rowid > 0 AND stg.rowid = ra.latest_staged_rowid
			LEFT JOIN install_agg ia ON ia.product = ra.product
			LEFT JOIN cur_install_agg cia ON cia.product = ra.product
		)
		SELECT
			product, prefix, sort_order, current_version, current_sha256, current_size_bytes,
			current_published, minimum_multiplier, retired, staged_count, staged_version,
			total_releases, active_installs, behind_count, updated,
			COUNT(*) OVER() AS total
		FROM directory
		WHERE ({:search} = '' OR instr(lower(product), {:search}) > 0 OR instr(lower(prefix), {:search}) > 0 OR instr(lower(current_version), {:search}) > 0 OR instr(lower(staged_version), {:search}) > 0 OR instr(lower(listing_display_name), {:search}) > 0 OR instr(lower(listing_category), {:search}) > 0)
		  AND (
			{:status} = ''
			OR ({:status} = 'active' AND retired = 0)
			OR ({:status} = 'staged' AND staged_count > 0)
			OR ({:status} = 'retired' AND retired = 1)
		  )
		ORDER BY `+orderBy+`
		LIMIT {:limit} OFFSET {:offset}`).
		Bind(dbx.Params{"search": search, "status": in.Status, "limit": limit, "offset": in.Offset}).All(&rows)
	if err != nil {
		return nil, err
	}

	listings, err := loadCatalogListingsMap(c.App, true)
	if err != nil {
		return nil, err
	}
	defaultsMap, err := loadManifestDefaultsMap(c.App)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		var stored *dropapi.CatalogListing
		if l, ok := listings[rows[i].Product]; ok {
			copyL := l
			stored = &copyL
			rows[i].HasCustomListing = true
			rows[i].Listing = stored
		}
		defs := defaultsMap[rows[i].Product]
		defsCopy := defs
		rows[i].ManifestDefaults = &defsCopy
		resolved := resolveCatalogListing(rows[i].Product, stored, defs)
		rows[i].DisplayName = resolved.DisplayName
		rows[i].Category = resolved.Category
		rows[i].Icon = resolved.Icon
		rows[i].SortOrder = resolved.SortOrder
	}

	var summary catalogAppsSummary
	err = c.App.DB().NewQuery(`
		WITH products AS (
			SELECT
				product,
				MAX(CASE WHEN published > 0 AND archived = 0 THEN 1 ELSE 0 END) AS has_current,
				MAX(CASE WHEN published = 0 THEN 1 ELSE 0 END) AS has_staged
			FROM drop_official_releases
			GROUP BY product
		)
		SELECT
			(SELECT COUNT(*) FROM products) AS total_apps,
			(SELECT COUNT(*) FROM products WHERE has_current = 1) AS active_apps,
			(SELECT COUNT(*) FROM products WHERE has_staged = 1) AS staged_apps,
			(SELECT COUNT(*) FROM products WHERE has_current = 0) AS retired_apps,
			(SELECT COUNT(*) FROM drop_official_releases) AS total_releases,
			(SELECT COUNT(*) FROM drop_official_releases WHERE published = 0) AS staged_releases,
			(SELECT COUNT(*) FROM drop_source_submissions s WHERE NOT EXISTS(SELECT 1 FROM drop_official_releases r WHERE r.commit_url = s.commit_url)) AS pending_submissions`).
		One(&summary)
	if err != nil {
		return nil, err
	}

	total := 0
	if len(rows) > 0 {
		total = rows[0].Total
	}
	return map[string]any{"apps": rows, "total": total, "summary": summary}, nil
}

type catalogReleaseRow struct {
	Product           string `db:"product" json:"product"`
	Prefix            string `db:"prefix" json:"prefix,omitempty"`
	Version           string `db:"version" json:"version"`
	Digest            string `db:"digest" json:"sha256"`
	Size              int64  `db:"size" json:"size_bytes"`
	Minimum           int    `db:"min_size" json:"minimum_multiplier"`
	Published         int64  `db:"published" json:"published"`
	Archived          bool   `db:"archived" json:"archived"`
	State             string `db:"state" json:"state"`
	CommitURL         string `db:"commit_url" json:"commit_url,omitempty"`
	BuiltBy           string `db:"built_by" json:"built_by,omitempty"`
	Installs          int    `db:"installs" json:"installs"`
	Total             int    `db:"total" json:"-"`
}

type catalogReleaseCounts struct {
	InUse    int `db:"in_use" json:"in_use"`
	Staged   int `db:"staged" json:"staged"`
	Current  int `db:"current" json:"current"`
	Previous int `db:"previous" json:"previous"`
	All      int `db:"all_count" json:"all"`
}

func catalogReleases(c *Ctx, in *dropapi.CatalogReleasesInput) (any, error) {
	limit := in.Limit
	if limit == 0 {
		limit = 25
	}
	limit, _, err := page(limit, 0)
	if err != nil {
		return nil, err
	}
	if in.Offset < 0 || in.Offset > 10_000_000 || len(in.Search) > 254 || len(in.Product) > 64 {
		return nil, Invalid("filters", "Choose a supported release filter.")
	}
	if !slices.Contains([]string{"", "all", "in_use", "staged", "current", "previous"}, in.State) {
		return nil, Invalid("state", "Choose a supported release state filter.")
	}

	product := strings.TrimSpace(in.Product)
	search := strings.ToLower(strings.TrimSpace(in.Search))
	state := in.State
	if state == "" {
		state = "all"
	}

	rows := []catalogReleaseRow{}
	err = c.App.DB().NewQuery(`
		WITH inst AS (
			SELECT official_target AS digest, COUNT(*) AS installs
			FROM apps
			WHERE deleting = 0 AND official_product != '' AND ({:product} = '' OR official_product = {:product})
			GROUP BY official_target
		),
		base AS (
			SELECT
				r.rowid AS rid,
				r.product,
				COALESCE(p.prefix, '') AS prefix,
				r.version,
				r.digest,
				r.size,
				r.min_size,
				r.published,
				r.archived,
				CASE
					WHEN r.published = 0 THEN 'staged'
					WHEN r.archived = 0 THEN 'current'
					ELSE 'previous'
				END AS state,
				r.commit_url,
				r.built_by,
				COALESCE(i.installs, 0) AS installs
			FROM drop_official_releases r
			LEFT JOIN drop_official_products p ON p.product = r.product
			LEFT JOIN inst i ON i.digest = r.digest
			WHERE ({:product} = '' OR r.product = {:product})
		)
		SELECT
			product, prefix, version, digest, size, min_size, published, archived, state, commit_url, built_by, installs,
			COUNT(*) OVER() AS total
		FROM base
		WHERE (
			{:state} = 'all'
			OR ({:state} = 'in_use' AND (state IN ('staged', 'current') OR installs > 0))
			OR state = {:state}
		)
		AND (
			{:search} = ''
			OR instr(lower(version), {:search}) > 0
			OR instr(lower(digest), {:search}) > 0
			OR instr(lower(product), {:search}) > 0
			OR instr(lower(commit_url), {:search}) > 0
		)
		ORDER BY
			CASE state WHEN 'staged' THEN 0 WHEN 'current' THEN 1 ELSE 2 END ASC,
			published DESC,
			rid DESC
		LIMIT {:limit} OFFSET {:offset}`).
		Bind(dbx.Params{"product": product, "state": state, "search": search, "limit": limit, "offset": in.Offset}).All(&rows)
	if err != nil {
		return nil, err
	}

	total := 0
	if len(rows) > 0 {
		total = rows[0].Total
	}
	out := map[string]any{"releases": rows, "total": total}

	if product != "" {
		var counts catalogReleaseCounts
		err = c.App.DB().NewQuery(`
			WITH inst AS (
				SELECT official_target AS digest, COUNT(*) AS installs
				FROM apps
				WHERE deleting = 0 AND official_product = {:product}
				GROUP BY official_target
			)
			SELECT
				COALESCE(SUM(CASE WHEN r.published = 0 OR r.archived = 0 OR COALESCE(i.installs, 0) > 0 THEN 1 ELSE 0 END), 0) AS in_use,
				COALESCE(SUM(CASE WHEN r.published = 0 THEN 1 ELSE 0 END), 0) AS staged,
				COALESCE(SUM(CASE WHEN r.published > 0 AND r.archived = 0 THEN 1 ELSE 0 END), 0) AS current,
				COALESCE(SUM(CASE WHEN r.published > 0 AND r.archived = 1 THEN 1 ELSE 0 END), 0) AS previous,
				COUNT(*) AS all_count
			FROM drop_official_releases r
			LEFT JOIN inst i ON i.digest = r.digest
			WHERE r.product = {:product}`).Bind(dbx.Params{"product": product}).One(&counts)
		if err != nil {
			return nil, err
		}
		out["counts"] = counts

		var prefix string
		_ = c.App.DB().NewQuery("SELECT prefix FROM drop_official_products WHERE product={:product}").Bind(dbx.Params{"product": product}).Row(&prefix)

		var activeInstalls, currentInstalls int
		_ = c.App.DB().NewQuery("SELECT COUNT(*) FROM apps WHERE deleting=0 AND official_product={:product}").Bind(dbx.Params{"product": product}).Row(&activeInstalls)
		_ = c.App.DB().NewQuery(`SELECT COUNT(*) FROM apps a
			JOIN drop_official_releases r ON r.product=a.official_product AND r.digest=a.official_target AND r.published>0 AND r.archived=0
			WHERE a.deleting=0 AND a.official_product={:product}`).Bind(dbx.Params{"product": product}).Row(&currentInstalls)

		pinned := []catalogReleaseRow{}
		err = c.App.DB().NewQuery(`
			WITH inst AS (
				SELECT official_target AS digest, COUNT(*) AS installs
				FROM apps
				WHERE deleting = 0 AND official_product = {:product}
				GROUP BY official_target
			)
			SELECT
				r.product,
				{:prefix} AS prefix,
				r.version,
				r.digest,
				r.size,
				r.min_size,
				r.published,
				r.archived,
				CASE WHEN r.published = 0 THEN 'staged' ELSE 'current' END AS state,
				r.commit_url,
				r.built_by,
				COALESCE(i.installs, 0) AS installs
			FROM drop_official_releases r
			LEFT JOIN inst i ON i.digest = r.digest
			WHERE r.product = {:product} AND (r.published = 0 OR r.archived = 0)
			ORDER BY CASE WHEN r.published = 0 THEN 0 ELSE 1 END, r.rowid DESC`).
			Bind(dbx.Params{"product": product, "prefix": prefix}).All(&pinned)
		if err != nil {
			return nil, err
		}
		var current *catalogReleaseRow
		staged := []catalogReleaseRow{}
		for i := range pinned {
			if pinned[i].State == "current" {
				cRow := pinned[i]
				current = &cRow
			} else {
				staged = append(staged, pinned[i])
			}
		}
		behind := 0
		if current != nil {
			behind = activeInstalls - currentInstalls
		}
		storedListing, err := loadCatalogListing(c.App, product, true)
		if err != nil {
			return nil, err
		}
		manifestDefaults, err := loadManifestDefaultsForProduct(c.App, product)
		if err != nil {
			return nil, err
		}
		resolvedListing := resolveCatalogListing(product, storedListing, manifestDefaults)
		out["app"] = map[string]any{
			"product":           product,
			"prefix":            prefix,
			"display_name":      resolvedListing.DisplayName,
			"active_installs":   activeInstalls,
			"behind_count":      behind,
			"retired":           current == nil,
			"listing":           storedListing,
			"manifest_defaults": manifestDefaults,
			"resolved":          resolvedListing,
		}
		out["current"] = current
		out["staged"] = staged
	}

	return out, nil
}
