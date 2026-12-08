package dropapi

// CustomDomainSummary is the compact custom domain status embedded on App.
type CustomDomainSummary struct {
	Hostname   string `json:"hostname"`
	State      string `json:"state"`
	GraceUntil int64  `json:"grace_until,omitempty"`
}

// CustomDomainGetInput reads an app's custom domain configuration and pricing.
type CustomDomainGetInput struct {
	App string `json:"app"`
}

// CustomDomainSetInput attaches a custom domain to an app (or revalidates the same hostname).
type CustomDomainSetInput struct {
	App      string `json:"app"`
	Hostname string `json:"hostname"`
}

// CustomDomainCheckInput polls Cloudflare for SaaS and live DNS for an app's custom domain.
type CustomDomainCheckInput struct {
	App string `json:"app"`
}

// CustomDomainDeleteInput detaches and removes an app's custom domain.
type CustomDomainDeleteInput struct {
	App string `json:"app"`
}

// CustomDomainDNSRecord describes one DNS record the app owner needs to create.
type CustomDomainDNSRecord struct {
	Type         string `json:"type"`
	Name         string `json:"name"`
	RelativeName string `json:"relative_name,omitempty"`
	Target       string `json:"target"`
	Purpose      string `json:"purpose"`
	Verified     *bool  `json:"verified,omitempty"`
	Observed     string `json:"observed,omitempty"`
}

// DNSProviderInfo describes the detected authoritative DNS provider for a custom domain.
type DNSProviderInfo struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	SupportsApexCNAME bool     `json:"supports_apex_cname"`
	ProxyNote         string   `json:"proxy_note,omitempty"`
	ApexNote          string   `json:"apex_note,omitempty"`
	Nameservers       []string `json:"nameservers,omitempty"`
}

// CustomDomainDetail is one configured custom domain on an app.
type CustomDomainDetail struct {
	ID                    string                  `json:"id"`
	App                   string                  `json:"app"`
	Hostname              string                  `json:"hostname"`
	ApexDomain            string                  `json:"apex_domain,omitempty"`
	IsApex                bool                    `json:"is_apex,omitempty"`
	State                 string                  `json:"state"`
	DCVMethod             string                  `json:"dcv_method"`
	CNAMETarget           string                  `json:"cname_target"`
	DCVTarget             string                  `json:"dcv_target,omitempty"`
	CFStatus              string                  `json:"cf_status,omitempty"`
	SSLStatus             string                  `json:"ssl_status,omitempty"`
	EdgeErrors            []string                `json:"edge_errors,omitempty"`
	RequiredRecords       []CustomDomainDNSRecord `json:"required_records"`
	DNSProvider           *DNSProviderInfo        `json:"dns_provider,omitempty"`
	DNSSetupPrompt        string                  `json:"dns_setup_prompt,omitempty"`
	Created               int64                   `json:"created"`
	ActivatedAt           int64                   `json:"activated_at,omitempty"`
	BilledThrough         int64                   `json:"billed_through,omitempty"`
	GraceUntil            int64                   `json:"grace_until,omitempty"`
	PriceEuroCents        int64                   `json:"price_euro_cents"`
	ProviderCostEuroCents int64                   `json:"provider_cost_euro_cents"`
}

// CustomDomainView is returned by custom_domain.get / set / check.
type CustomDomainView struct {
	Domain                *CustomDomainDetail `json:"domain"`
	Supported             bool                `json:"supported"`
	UnsupportedReason     string              `json:"unsupported_reason,omitempty"`
	ProviderAvailable     bool                `json:"provider_available"`
	ProviderMode          string              `json:"provider_mode"`
	CNAMETarget           string              `json:"cname_target,omitempty"`
	MonthlyPriceEuroCents int64               `json:"monthly_price_euro_cents"`
	ProviderCostEuroCents int64               `json:"provider_cost_euro_cents"`
	MonthlyMicrocredits   int64               `json:"monthly_microcredits"`
	GraceDays             int                 `json:"grace_days"`
}
