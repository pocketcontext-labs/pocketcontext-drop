package dropapi

type DigestInput struct {
	SHA256 string `json:"sha256"`
}
type AppManifest struct {
	Schema            string   `json:"schema"`
	App               string   `json:"app"`
	Version           string   `json:"version"`
	DisplayName       string   `json:"display_name,omitempty"`
	Summary           string   `json:"summary,omitempty"`
	ReadinessPath     string   `json:"readiness_path,omitempty"`
	IdentityLoginPath string   `json:"identity_login_path,omitempty"`
	EnvContract       string   `json:"env_contract,omitempty"`
	HTTPPort          int      `json:"http_port"`
	HookPort          int      `json:"hook_port"`
	Health            string   `json:"health"`
	Hooks             []string `json:"hooks"`
	Optional          []string `json:"optional,omitempty"`
	Requires          []string `json:"requires"`
	Minimum           struct {
		MemoryMiB   int `json:"memory_mib"`
		CPUQuarters int `json:"cpu_quarters"`
		DiskMiB     int `json:"disk_mib"`
	} `json:"minimum"`
}

type ImportURLInput struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256,omitempty"`
}
