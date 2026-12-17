// Package polarx integrates Polar.sh (sandbox and production) for prepaid
// credit pack checkouts and Standard Webhooks verification using only the Go
// standard library.
package polarx

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

const (
	EnvEnvironment    = "POLAR_ENVIRONMENT"
	EnvAPIBaseURL     = "POLAR_API_BASE_URL"
	EnvAPIVersion     = "POLAR_API_VERSION"
	EnvAccessToken    = "POLAR_ACCESS_TOKEN"
	EnvWebhookSecret  = "POLAR_WEBHOOK_SECRET"
	EnvPacks          = "POLAR_PACKS"
	EnvProductID5EUR  = "POLAR_PRODUCT_ID_5EUR"
	EnvProductID15EUR = "POLAR_PRODUCT_ID_15EUR"
	EnvProductID50EUR = "POLAR_PRODUCT_ID_50EUR"

	EnvironmentSandbox    = "sandbox"
	EnvironmentProduction = "production"

	SandboxAPIBaseURL    = "https://sandbox-api.polar.sh/v1"
	ProductionAPIBaseURL = "https://api.polar.sh/v1"

	HeaderAPIVersion  = "Polar-Version"
	DefaultAPIVersion = "2027-01"

	Pack5EUR  = "5eur"
	Pack15EUR = "15eur"
	Pack50EUR = "50eur"
)

// Pack describes one prepaid EUR credit pack mapped to a Polar product ID.
type Pack struct {
	Slug        string `json:"pack"`
	ProductID   string `json:"product_id"`
	AmountCents int64  `json:"amount_cents"`
}

// Config holds the Polar API and webhook configuration loaded from the
// environment. Secret fields are never formatted into errors or logs.
type Config struct {
	Environment    string
	APIBaseURL     string
	APIVersion     string
	AccessToken    string
	WebhookSecret  string
	CustomPacks    []Pack
	ProductID5EUR  string
	ProductID15EUR string
	ProductID50EUR string
}

// ConfigFromEnv loads and validates Polar configuration from getenv. It
// returns (nil, nil) when no POLAR_* variable is set so deployments without
// Polar billing continue to work unchanged.
func ConfigFromEnv(getenv func(string) string) (*Config, error) {
	cfg := &Config{
		Environment:    strings.TrimSpace(getenv(EnvEnvironment)),
		APIBaseURL:     strings.TrimSpace(getenv(EnvAPIBaseURL)),
		APIVersion:     strings.TrimSpace(getenv(EnvAPIVersion)),
		AccessToken:    strings.TrimSpace(getenv(EnvAccessToken)),
		WebhookSecret:  strings.TrimSpace(getenv(EnvWebhookSecret)),
		ProductID5EUR:  strings.TrimSpace(getenv(EnvProductID5EUR)),
		ProductID15EUR: strings.TrimSpace(getenv(EnvProductID15EUR)),
		ProductID50EUR: strings.TrimSpace(getenv(EnvProductID50EUR)),
	}
	rawPacks := strings.TrimSpace(getenv(EnvPacks))
	if rawPacks != "" {
		if err := json.Unmarshal([]byte(rawPacks), &cfg.CustomPacks); err != nil {
			return nil, fmt.Errorf("%s must be a JSON array of {pack, product_id, amount_cents}", EnvPacks)
		}
	}
	if cfg.Environment == "" && cfg.APIBaseURL == "" && cfg.APIVersion == "" && cfg.AccessToken == "" &&
		cfg.WebhookSecret == "" && len(cfg.CustomPacks) == 0 && cfg.ProductID5EUR == "" && cfg.ProductID15EUR == "" && cfg.ProductID50EUR == "" {
		return nil, nil
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Validate checks every field and fills defaults for Environment and APIBaseURL.
// Error messages never echo secret values.
func (c *Config) Validate() error {
	if c == nil {
		return errors.New("polar config is nil")
	}
	if c.Environment == "" {
		c.Environment = EnvironmentSandbox
	}
	switch c.Environment {
	case EnvironmentSandbox, EnvironmentProduction:
	default:
		return fmt.Errorf("%s must be %q or %q", EnvEnvironment, EnvironmentSandbox, EnvironmentProduction)
	}

	if c.APIBaseURL == "" {
		if c.Environment == EnvironmentSandbox {
			c.APIBaseURL = SandboxAPIBaseURL
		} else {
			c.APIBaseURL = ProductionAPIBaseURL
		}
	}
	c.APIBaseURL = strings.TrimRight(c.APIBaseURL, "/")
	u, err := url.Parse(c.APIBaseURL)
	if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%s must be a valid base URL", EnvAPIBaseURL)
	}
	host := strings.ToLower(u.Hostname())
	switch u.Scheme {
	case "https":
	case "http":
		if c.Environment != EnvironmentSandbox || !isLoopbackHost(host) {
			return fmt.Errorf("%s must use https (http is allowed only for loopback in sandbox)", EnvAPIBaseURL)
		}
	default:
		return fmt.Errorf("%s must use https", EnvAPIBaseURL)
	}
	if c.Environment == EnvironmentSandbox && host == "api.polar.sh" {
		return fmt.Errorf("%s cannot point at production api.polar.sh when %s=%s", EnvAPIBaseURL, EnvEnvironment, EnvironmentSandbox)
	}
	if c.Environment == EnvironmentProduction && host == "sandbox-api.polar.sh" {
		return fmt.Errorf("%s cannot point at sandbox-api.polar.sh when %s=%s", EnvAPIBaseURL, EnvEnvironment, EnvironmentProduction)
	}

	if c.APIVersion == "" {
		c.APIVersion = DefaultAPIVersion
	}
	if !validAPIVersion(c.APIVersion) {
		return fmt.Errorf("%s must be in YYYY-MM format (for example %s)", EnvAPIVersion, DefaultAPIVersion)
	}

	if !validToken(c.AccessToken) {
		return fmt.Errorf("%s is required and must not contain whitespace or control characters", EnvAccessToken)
	}
	if !validToken(c.WebhookSecret) {
		return fmt.Errorf("%s is required and must not contain whitespace or control characters", EnvWebhookSecret)
	}
	if len(c.CustomPacks) > 0 {
		for _, p := range c.CustomPacks {
			if p.Slug == "" || !validToken(p.Slug) || !validToken(p.ProductID) || p.AmountCents <= 0 {
				return fmt.Errorf("%s entries need valid pack slug, product_id, and positive amount_cents", EnvPacks)
			}
		}
	} else {
		if !validToken(c.ProductID5EUR) {
			return fmt.Errorf("%s is required when Polar billing is enabled", EnvProductID5EUR)
		}
		if c.ProductID15EUR != "" && !validToken(c.ProductID15EUR) {
			return fmt.Errorf("%s must not contain whitespace or control characters", EnvProductID15EUR)
		}
		if c.ProductID50EUR != "" && !validToken(c.ProductID50EUR) {
			return fmt.Errorf("%s must not contain whitespace or control characters", EnvProductID50EUR)
		}
	}

	seen := map[string]string{}
	seenSlug := map[string]bool{}
	for _, p := range c.Packs() {
		if seenSlug[p.Slug] {
			return fmt.Errorf("duplicate Polar pack slug %q", p.Slug)
		}
		seenSlug[p.Slug] = true
		if prev, dup := seen[p.ProductID]; dup {
			return fmt.Errorf("duplicate Polar product ID between %s and %s packs", prev, p.Slug)
		}
		seen[p.ProductID] = p.Slug
	}
	return nil
}

// Packs returns the configured credit packs in configured/ascending order.
func (c *Config) Packs() []Pack {
	if c == nil {
		return nil
	}
	if len(c.CustomPacks) > 0 {
		return append([]Pack(nil), c.CustomPacks...)
	}
	packs := make([]Pack, 0, 3)
	if c.ProductID5EUR != "" {
		packs = append(packs, Pack{Slug: Pack5EUR, ProductID: c.ProductID5EUR, AmountCents: 500})
	}
	if c.ProductID15EUR != "" {
		packs = append(packs, Pack{Slug: Pack15EUR, ProductID: c.ProductID15EUR, AmountCents: 1500})
	}
	if c.ProductID50EUR != "" {
		packs = append(packs, Pack{Slug: Pack50EUR, ProductID: c.ProductID50EUR, AmountCents: 5000})
	}
	return packs
}

// PackBySlug resolves a pack slug ("5eur", "15eur", "50eur") to its configured Pack.
func (c *Config) PackBySlug(slug string) (Pack, bool) {
	for _, p := range c.Packs() {
		if p.Slug == slug {
			return p, true
		}
	}
	return Pack{}, false
}

// PackByProductID resolves a Polar product ID to its configured Pack.
func (c *Config) PackByProductID(productID string) (Pack, bool) {
	if productID == "" {
		return Pack{}, false
	}
	for _, p := range c.Packs() {
		if p.ProductID == productID {
			return p, true
		}
	}
	return Pack{}, false
}

func validAPIVersion(v string) bool {
	if len(v) != 7 || v[4] != '-' {
		return false
	}
	for i := 0; i < 7; i++ {
		if i == 4 {
			continue
		}
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	month := (v[5]-'0')*10 + (v[6] - '0')
	return month >= 1 && month <= 12
}

func validToken(v string) bool {
	if v == "" || len(v) > 512 {
		return false
	}
	for _, r := range v {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
