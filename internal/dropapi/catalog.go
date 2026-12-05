package dropapi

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
