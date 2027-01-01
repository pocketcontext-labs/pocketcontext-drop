package dropapi

import "slices"

const (
	CatalogListingsSchema   = "drop.catalog-listings/v1"
	DefaultCatalogSortOrder = 1000
	MaxCatalogSortOrder     = 100000
	MaxCatalogHighlights    = 6
)

// CatalogIconPresets is the server-enforced allowlist of safe named icon
// presets for catalog cards (10 PocketContext brand glyphs + curated Lucide
// icons). Keeping icons strictly preset-based prevents XSS and preserves
// light/dark theme alignment.
var CatalogIconPresets = []string{
	"brand:atlas",
	"brand:crew",
	"brand:echo",
	"brand:forms",
	"brand:links",
	"brand:mail",
	"brand:pulse",
	"brand:sites",
	"brand:tape",
	"brand:wire",
	"lucide:activity",
	"lucide:archive",
	"lucide:bar-chart-3",
	"lucide:bell",
	"lucide:book-open",
	"lucide:bot",
	"lucide:box",
	"lucide:briefcase",
	"lucide:calendar",
	"lucide:check-square",
	"lucide:clipboard-list",
	"lucide:clock",
	"lucide:code-2",
	"lucide:cpu",
	"lucide:database",
	"lucide:file-text",
	"lucide:folder",
	"lucide:globe",
	"lucide:inbox",
	"lucide:key-round",
	"lucide:layers",
	"lucide:layout-grid",
	"lucide:life-buoy",
	"lucide:link",
	"lucide:lock",
	"lucide:mail",
	"lucide:message-circle",
	"lucide:package",
	"lucide:rocket",
	"lucide:search",
	"lucide:send",
	"lucide:server",
	"lucide:share-2",
	"lucide:shield",
	"lucide:sparkles",
	"lucide:store",
	"lucide:terminal",
	"lucide:users",
	"lucide:workflow",
	"lucide:wrench",
	"lucide:zap",
}

// ValidCatalogIcon reports whether icon is empty (use default) or a known safe
// preset in CatalogIconPresets.
func ValidCatalogIcon(icon string) bool {
	return icon == "" || slices.Contains(CatalogIconPresets, icon)
}

// CatalogListing holds admin-managed presentation metadata for one catalog
// product. Empty fields fall back to the release's drop.manifest/v1 defaults.
type CatalogListing struct {
	Product                 string   `json:"product"`
	DisplayName             string   `json:"display_name,omitempty"`
	Category                string   `json:"category,omitempty"`
	Tagline                 string   `json:"tagline,omitempty"`
	Description             string   `json:"description,omitempty"`
	Highlights              []string `json:"highlights,omitempty"`
	DocsURL                 string   `json:"docs_url,omitempty"`
	Icon                    string   `json:"icon,omitempty"`
	Badge                   string   `json:"badge,omitempty"`
	SortOrder               int      `json:"sort_order"`
	CreateNotice            string   `json:"create_notice,omitempty"`
	CustomDomainNotice      string   `json:"custom_domain_notice,omitempty"`
	CustomDomainPlaceholder string   `json:"custom_domain_placeholder,omitempty"`
	PublicDeepLink          bool     `json:"public_deeplink"`
	UpdatedAt               int64    `json:"updated_at,omitempty"`
	UpdatedBy               string   `json:"updated_by,omitempty"`
}

// CatalogListingDefaults carries the presentation values read from the latest
// verified drop.manifest/v1 for a product.
type CatalogListingDefaults struct {
	DisplayName string `json:"display_name,omitempty"`
	Summary     string `json:"summary,omitempty"`
}

// CatalogListingResolved is the effective presentation of one catalog product
// after layering admin overrides on top of manifest defaults and built-in
// fallbacks.
type CatalogListingResolved struct {
	Product                 string   `json:"product"`
	DisplayName             string   `json:"display_name"`
	Category                string   `json:"category"`
	Tagline                 string   `json:"tagline,omitempty"`
	Description             string   `json:"description"`
	Highlights              []string `json:"highlights,omitempty"`
	DocsURL                 string   `json:"docs_url,omitempty"`
	Icon                    string   `json:"icon"`
	Badge                   string   `json:"badge,omitempty"`
	SortOrder               int      `json:"sort_order"`
	CreateNotice            string   `json:"create_notice,omitempty"`
	CustomDomainNotice      string   `json:"custom_domain_notice,omitempty"`
	CustomDomainPlaceholder string   `json:"custom_domain_placeholder,omitempty"`
	PublicDeepLink          bool     `json:"public_deeplink"`
}

// CatalogListingSetInput updates or resets admin-managed presentation metadata
// for one catalog product. Pointer fields left omitted keep their stored value;
// setting a string field to "" (or highlights to []) clears that override back
// to the manifest default. Setting Reset: true removes all overrides.
type CatalogListingSetInput struct {
	Product                 string    `json:"product"`
	DisplayName             *string   `json:"display_name,omitempty"`
	Category                *string   `json:"category,omitempty"`
	Tagline                 *string   `json:"tagline,omitempty"`
	Description             *string   `json:"description,omitempty"`
	Highlights              *[]string `json:"highlights,omitempty"`
	DocsURL                 *string   `json:"docs_url,omitempty"`
	Icon                    *string   `json:"icon,omitempty"`
	Badge                   *string   `json:"badge,omitempty"`
	SortOrder               *int      `json:"sort_order,omitempty"`
	CreateNotice            *string   `json:"create_notice,omitempty"`
	CustomDomainNotice      *string   `json:"custom_domain_notice,omitempty"`
	CustomDomainPlaceholder *string   `json:"custom_domain_placeholder,omitempty"`
	PublicDeepLink          *bool     `json:"public_deeplink,omitempty"`
	Reset                   bool      `json:"reset,omitempty"`
}

// CatalogListingsImportInput imports a portable drop.catalog-listings/v1
// bundle of catalog listings. By default (only_existing omitted or true,
// overwrite false) it applies entries only to products that already have a
// staged or published release and preserves listings already customized by an
// admin.
type CatalogListingsImportInput struct {
	Schema       string                   `json:"schema,omitempty"`
	Listings     []CatalogListingSetInput `json:"listings"`
	OnlyExisting *bool                    `json:"only_existing,omitempty"`
	Overwrite    bool                     `json:"overwrite,omitempty"`
}

type CommitSubmission struct {
	CommitURL string `json:"commit_url"`
}

type CatalogPublish struct {
	SHA256 string `json:"sha256"`
	Prefix string `json:"prefix,omitempty"`
}

type CatalogUpload struct {
	CommitURL string `json:"commit_url"`
	Product   string `json:"product"`
	Version   string `json:"version"`
}

type CatalogListInput struct {
	Product         string `json:"product,omitempty"`
	Search          string `json:"search,omitempty"`
	Limit           int    `json:"limit,omitempty"`
	Offset          int    `json:"offset,omitempty"`
	AllVersions     bool   `json:"all_versions,omitempty"`
	IncludeArchived bool   `json:"include_archived,omitempty"`
}

type CatalogAppsInput struct {
	Search string `json:"search,omitempty"`
	Status string `json:"status,omitempty"`
	Sort   string `json:"sort,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

type CatalogReleasesInput struct {
	Product string `json:"product,omitempty"`
	State   string `json:"state,omitempty"`
	Search  string `json:"search,omitempty"`
	Limit   int    `json:"limit,omitempty"`
	Offset  int    `json:"offset,omitempty"`
}

type CatalogSubmissionsInput struct {
	Search string `json:"search,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

type CatalogInstall struct {
	SHA256        string `json:"sha256,omitempty"`
	AllowArchived bool   `json:"allow_archived,omitempty"`
	Product       string `json:"product"`
	Name          string `json:"name"`
	Multiplier    *int   `json:"multiplier,omitempty"`
}

type AppResize struct {
	App        string `json:"app"`
	Multiplier int    `json:"multiplier"`
}

type AppUpgrade struct {
	App    string `json:"app"`
	SHA256 string `json:"sha256,omitempty"`
}

type DirectoryInput struct {
	Search  string `json:"search,omitempty"`
	Status  string `json:"status,omitempty"`
	Role    string `json:"role,omitempty"`
	Apps    string `json:"apps,omitempty"`
	Credits string `json:"credits,omitempty"`
	Sort    string `json:"sort,omitempty"`
	Limit   int    `json:"limit,omitempty"`
	Offset  int    `json:"offset,omitempty"`
}
