package dnsx

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

const DCVDelegationSuffix = "dcv.cloudflare.com"

// CustomHostname is Cloudflare for SaaS's view of one custom hostname on the zone.
type CustomHostname struct {
	ID                  string   `json:"id"`
	Hostname            string   `json:"hostname"`
	Status              string   `json:"status"`
	SSLStatus           string   `json:"ssl_status"`
	CustomOriginServer  string   `json:"custom_origin_server,omitempty"`
	VerificationErrors  []string `json:"verification_errors,omitempty"`
	SSLValidationErrors []string `json:"ssl_validation_errors,omitempty"`
}

// CustomHostnameProvider manages Cloudflare for SaaS Custom Hostnames (or a fake in tests/dev).
type CustomHostnameProvider interface {
	CreateCustomHostname(ctx context.Context, hostname, dcvMethod, customOriginServer string) (CustomHostname, error)
	GetCustomHostname(ctx context.Context, id string) (CustomHostname, error)
	RevalidateCustomHostname(ctx context.Context, id, dcvMethod string) (CustomHostname, error)
	UpdateCustomHostnameOrigin(ctx context.Context, id, customOriginServer string) (CustomHostname, error)
	DeleteCustomHostname(ctx context.Context, id string) error
	DCVDelegationUUID(ctx context.Context) (string, error)
}

var multiLabelPublicSuffixes = map[string]bool{
	"co.uk": true, "org.uk": true, "ac.uk": true, "gov.uk": true, "me.uk": true, "net.uk": true,
	"com.au": true, "net.au": true, "org.au": true, "edu.au": true, "gov.au": true,
	"co.jp": true, "ne.jp": true, "or.jp": true, "ac.jp": true, "go.jp": true,
	"com.br": true, "net.br": true, "org.br": true, "gov.br": true,
	"co.nz": true, "net.nz": true, "org.nz": true, "govt.nz": true,
	"co.za": true, "org.za": true, "net.za": true, "gov.za": true,
	"co.in": true, "net.in": true, "org.in": true, "gov.in": true,
	"com.mx": true, "org.mx": true, "gob.mx": true,
	"com.sg": true, "org.sg": true, "net.sg": true, "gov.sg": true,
	"com.hk": true, "org.hk": true, "net.hk": true, "gov.hk": true,
	"co.kr": true, "or.kr": true, "ne.kr": true, "go.kr": true,
	"com.tw": true, "org.tw": true, "net.tw": true, "gov.tw": true,
	"com.tr": true, "org.tr": true, "net.tr": true, "gov.tr": true,
	"com.ar": true, "org.ar": true, "gob.ar": true,
	"com.cn": true, "org.cn": true, "net.cn": true, "gov.cn": true,
	"co.id": true, "or.id": true, "web.id": true,
	"co.il": true, "org.il": true, "ac.il": true,
	"com.es": true, "org.es": true, "nom.es": true,
	"com.pl": true, "net.pl": true, "org.pl": true,
	"com.ua": true, "org.ua": true, "net.ua": true,
	"com.my": true, "org.my": true, "net.my": true,
	"com.ph": true, "org.ph": true, "net.ph": true,
	"com.vn": true, "org.vn": true, "net.vn": true,
	"com.co": true, "org.co": true, "net.co": true,
	"com.pe": true, "org.pe": true, "net.pe": true,
	"co.th": true, "or.th": true, "in.th": true,
}

// ApexDomain returns the registrable root domain (eTLD+1) of hostname.
func ApexDomain(hostname string) string {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(hostname), "."))
	if h == "" {
		return ""
	}
	parts := strings.Split(h, ".")
	if len(parts) <= 2 {
		return h
	}
	lastTwo := parts[len(parts)-2] + "." + parts[len(parts)-1]
	if multiLabelPublicSuffixes[lastTwo] {
		if len(parts) <= 3 {
			return h
		}
		return parts[len(parts)-3] + "." + lastTwo
	}
	return lastTwo
}

// RelativeRecordName turns a full DNS record name into the short Host/Name label
// most DNS provider dashboards expect (e.g. "go", "_acme-challenge.go", or "@").
func RelativeRecordName(fqdn, apex string) string {
	f := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(fqdn), "."))
	a := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(apex), "."))
	if f == "" || a == "" {
		return f
	}
	if f == a {
		return "@"
	}
	if rel, ok := strings.CutSuffix(f, "."+a); ok && rel != "" {
		return rel
	}
	return f
}

// DCVMethodFor chooses delegated TXT for subdomains (pre-issued certificates and
// automatic renewals) and HTTP for zone apexes (avoiding Cloudflare's apex
// _acme-challenge TXT shadowing).
func DCVMethodFor(hostname string) string {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(hostname), "."))
	if h != "" && ApexDomain(h) == h {
		return "http"
	}
	return "txt"
}

// DetectedDNSProvider describes an authoritative DNS provider recognized from NS records.
type DetectedDNSProvider struct {
	ID                string
	Name              string
	SupportsApexCNAME bool
	ProxyNote         string
	ApexNote          string
	Nameservers       []string
}

// IdentifyDNSProvider classifies the authoritative DNS provider from NS hostnames.
func IdentifyDNSProvider(nameservers []string, apex string) *DetectedDNSProvider {
	cleaned := make([]string, 0, len(nameservers))
	for _, ns := range nameservers {
		n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(ns), "."))
		if n != "" {
			cleaned = append(cleaned, n)
		}
	}
	if len(cleaned) == 0 {
		return nil
	}
	sampleSub := "go." + apex
	if apex == "" {
		sampleSub = "go.yourdomain.com"
	}
	hasSuffix := func(suffixes ...string) bool {
		for _, ns := range cleaned {
			for _, s := range suffixes {
				if strings.HasSuffix(ns, s) || strings.Contains(ns, s) {
					return true
				}
			}
		}
		return false
	}
	switch {
	case hasSuffix(".ns.cloudflare.com"):
		return &DetectedDNSProvider{
			ID: "cloudflare", Name: "Cloudflare", SupportsApexCNAME: true, Nameservers: cleaned,
			ProxyNote: "In Cloudflare DNS, set Proxy status to DNS only (gray cloud) for these records.",
		}
	case hasSuffix(".domaincontrol.com"):
		return &DetectedDNSProvider{
			ID: "godaddy", Name: "GoDaddy", SupportsApexCNAME: false, Nameservers: cleaned,
			ApexNote: fmt.Sprintf("GoDaddy does not support CNAME records on root domains (@). Use a subdomain like %s, or move DNS to Cloudflare Free.", sampleSub),
		}
	case hasSuffix(".registrar-servers.com", ".namecheaphosting.com"):
		return &DetectedDNSProvider{
			ID: "namecheap", Name: "Namecheap", SupportsApexCNAME: true, Nameservers: cleaned,
			ApexNote: "In Namecheap, select record type ALIAS (not CNAME) when pointing a root domain (@).",
		}
	case hasSuffix(".technorail.com", ".aruba.it"):
		return &DetectedDNSProvider{
			ID: "aruba", Name: "Aruba", SupportsApexCNAME: false, Nameservers: cleaned,
			ApexNote: fmt.Sprintf("Aruba DNS does not support CNAME records on root domains (@). Use a subdomain like %s, or switch nameservers to Cloudflare Free.", sampleSub),
		}
	case hasSuffix(".register.it", ".register.eu"):
		return &DetectedDNSProvider{
			ID: "register_it", Name: "Register.it", SupportsApexCNAME: false, Nameservers: cleaned,
			ApexNote: fmt.Sprintf("Register.it does not support CNAME records on root domains (@). Use a subdomain like %s, or switch nameservers to Cloudflare Free.", sampleSub),
		}
	case hasSuffix(".ovh.net", ".anycast.me"):
		return &DetectedDNSProvider{
			ID: "ovh", Name: "OVHcloud", SupportsApexCNAME: false, Nameservers: cleaned,
			ApexNote: fmt.Sprintf("OVHcloud DNS does not support CNAME records on root domains (@). Use a subdomain like %s, or switch nameservers to Cloudflare Free.", sampleSub),
		}
	case hasSuffix(".awsdns-"):
		return &DetectedDNSProvider{
			ID: "route53", Name: "Amazon Route 53", SupportsApexCNAME: false, Nameservers: cleaned,
			ApexNote: fmt.Sprintf("Amazon Route 53 does not support external CNAME records on root domains (@). Use a subdomain like %s, or move DNS to Cloudflare Free.", sampleSub),
		}
	case hasSuffix(".porkbun.com"):
		return &DetectedDNSProvider{
			ID: "porkbun", Name: "Porkbun", SupportsApexCNAME: true, Nameservers: cleaned,
			ApexNote: "In Porkbun, select record type ALIAS for root domains (@).",
		}
	case hasSuffix(".squarespacedns.com", ".googledomains.com"):
		return &DetectedDNSProvider{
			ID: "squarespace", Name: "Squarespace Domains", SupportsApexCNAME: false, Nameservers: cleaned,
			ApexNote: fmt.Sprintf("Squarespace does not support CNAME records on root domains (@). Use a subdomain like %s, or move DNS to Cloudflare Free.", sampleSub),
		}
	case hasSuffix(".digitalocean.com"):
		return &DetectedDNSProvider{
			ID: "digitalocean", Name: "DigitalOcean", SupportsApexCNAME: false, Nameservers: cleaned,
			ApexNote: fmt.Sprintf("DigitalOcean DNS does not support CNAME records on root domains (@). Use a subdomain like %s.", sampleSub),
		}
	case hasSuffix(".vercel-dns.com"):
		return &DetectedDNSProvider{
			ID: "vercel", Name: "Vercel DNS", SupportsApexCNAME: true, Nameservers: cleaned,
		}
	case hasSuffix(".hetzner.com", ".hetzner.de", ".your-server.de"):
		return &DetectedDNSProvider{
			ID: "hetzner", Name: "Hetzner DNS", SupportsApexCNAME: false, Nameservers: cleaned,
			ApexNote: fmt.Sprintf("Hetzner DNS does not support CNAME records on root domains (@). Use a subdomain like %s.", sampleSub),
		}
	case hasSuffix(".ui-dns.", ".ionos."):
		return &DetectedDNSProvider{
			ID: "ionos", Name: "IONOS", SupportsApexCNAME: false, Nameservers: cleaned,
			ApexNote: fmt.Sprintf("IONOS does not support CNAME records on root domains (@). Use a subdomain like %s.", sampleSub),
		}
	case hasSuffix(".dnsimple.com"):
		return &DetectedDNSProvider{
			ID: "dnsimple", Name: "DNSimple", SupportsApexCNAME: true, Nameservers: cleaned,
			ApexNote: "In DNSimple, select record type ALIAS for root domains (@).",
		}
	case hasSuffix(".bunny.net"):
		return &DetectedDNSProvider{
			ID: "bunny", Name: "Bunny DNS", SupportsApexCNAME: true, Nameservers: cleaned,
		}
	case hasSuffix(".nsone.net", ".netlify.com"):
		return &DetectedDNSProvider{
			ID: "netlify", Name: "Netlify / NS1", SupportsApexCNAME: true, Nameservers: cleaned,
		}
	default:
		return &DetectedDNSProvider{
			ID: "unknown", Name: "", SupportsApexCNAME: false, Nameservers: cleaned,
		}
	}
}

// DCVDelegationTarget returns the CNAME target for _acme-challenge.<hostname>.
func DCVDelegationTarget(hostname, uuid string) string {
	if hostname == "" || uuid == "" {
		return ""
	}
	return hostname + "." + uuid + "." + DCVDelegationSuffix
}

type cfCustomHostname struct {
	ID                 string   `json:"id"`
	Hostname           string   `json:"hostname"`
	Status             string   `json:"status"`
	CustomOriginServer string   `json:"custom_origin_server"`
	VerificationErrors []string `json:"verification_errors"`
	SSL                struct {
		Status           string `json:"status"`
		ValidationErrors []struct {
			Message string `json:"message"`
		} `json:"validation_errors"`
	} `json:"ssl"`
}

func (r cfCustomHostname) toModel() CustomHostname {
	out := CustomHostname{
		ID:                 r.ID,
		Hostname:           r.Hostname,
		Status:             r.Status,
		SSLStatus:          r.SSL.Status,
		CustomOriginServer: r.CustomOriginServer,
		VerificationErrors: append([]string(nil), r.VerificationErrors...),
	}
	for _, e := range r.SSL.ValidationErrors {
		if msg := strings.TrimSpace(e.Message); msg != "" {
			out.SSLValidationErrors = append(out.SSLValidationErrors, msg)
		}
	}
	return out
}

func cfSSLPayload(method string) map[string]any {
	return map[string]any{
		"method": method,
		"type":   "dv",
		"settings": map[string]any{
			"min_tls_version": "1.2",
		},
	}
}

var cfDCVCache sync.Map // key: zoneID + "|" + base -> uuid

func (c *Cloudflare) CreateCustomHostname(ctx context.Context, hostname, dcvMethod, customOriginServer string) (CustomHostname, error) {
	payload := map[string]any{
		"hostname": hostname,
		"ssl":      cfSSLPayload(dcvMethod),
	}
	if origin := strings.TrimSpace(strings.ToLower(customOriginServer)); origin != "" {
		payload["custom_origin_server"] = origin
	}
	out, err := c.call(ctx, http.MethodPost, "/custom_hostnames", payload)
	if err != nil {
		return CustomHostname{}, err
	}
	var res cfCustomHostname
	if err := json.Unmarshal(out.Result, &res); err != nil {
		return CustomHostname{}, err
	}
	return res.toModel(), nil
}

func (c *Cloudflare) GetCustomHostname(ctx context.Context, id string) (CustomHostname, error) {
	out, err := c.call(ctx, http.MethodGet, "/custom_hostnames/"+url.PathEscape(id), nil)
	if err != nil {
		return CustomHostname{}, err
	}
	var res cfCustomHostname
	if err := json.Unmarshal(out.Result, &res); err != nil {
		return CustomHostname{}, err
	}
	return res.toModel(), nil
}

func (c *Cloudflare) RevalidateCustomHostname(ctx context.Context, id, dcvMethod string) (CustomHostname, error) {
	out, err := c.call(ctx, http.MethodPatch, "/custom_hostnames/"+url.PathEscape(id), map[string]any{
		"ssl": cfSSLPayload(dcvMethod),
	})
	if err != nil {
		return CustomHostname{}, err
	}
	var res cfCustomHostname
	if err := json.Unmarshal(out.Result, &res); err != nil {
		return CustomHostname{}, err
	}
	return res.toModel(), nil
}

func (c *Cloudflare) UpdateCustomHostnameOrigin(ctx context.Context, id, customOriginServer string) (CustomHostname, error) {
	out, err := c.call(ctx, http.MethodPatch, "/custom_hostnames/"+url.PathEscape(id), map[string]any{
		"custom_origin_server": strings.TrimSpace(strings.ToLower(customOriginServer)),
	})
	if err != nil {
		return CustomHostname{}, err
	}
	var res cfCustomHostname
	if err := json.Unmarshal(out.Result, &res); err != nil {
		return CustomHostname{}, err
	}
	return res.toModel(), nil
}

func (c *Cloudflare) DeleteCustomHostname(ctx context.Context, id string) error {
	_, err := c.call(ctx, http.MethodDelete, "/custom_hostnames/"+url.PathEscape(id), nil)
	if err != nil && strings.Contains(err.Error(), "HTTP 404") {
		return nil
	}
	return err
}

func (c *Cloudflare) DCVDelegationUUID(ctx context.Context) (string, error) {
	cacheKey := c.ZoneID + "|" + c.Base
	if cached, ok := cfDCVCache.Load(cacheKey); ok {
		return cached.(string), nil
	}
	out, err := c.call(ctx, http.MethodGet, "/dcv_delegation/uuid", nil)
	if err != nil {
		return "", err
	}
	var res struct {
		UUID string `json:"uuid"`
	}
	if err := json.Unmarshal(out.Result, &res); err != nil || res.UUID == "" {
		return "", fmt.Errorf("cloudflare dcv_delegation/uuid: missing uuid")
	}
	cfDCVCache.Store(cacheKey, res.UUID)
	return res.UUID, nil
}

// FakeCustomHostnames is an in-memory Cloudflare for SaaS provider for tests and
// local/dev environments without Cloudflare for SaaS enabled.
type FakeCustomHostnames struct {
	mu           sync.Mutex
	next         int
	AutoActivate bool
	DCVUUID      string
	Hostnames    map[string]CustomHostname
	Deleted      []string
	Revalidated  []string
	Fail         error
}

func NewFakeCustomHostnames(autoActivate bool) *FakeCustomHostnames {
	return &FakeCustomHostnames{
		AutoActivate: autoActivate,
		DCVUUID:      "dev0000000000000",
		Hostnames:    map[string]CustomHostname{},
	}
}

func (f *FakeCustomHostnames) CreateCustomHostname(_ context.Context, hostname, _, customOriginServer string) (CustomHostname, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Fail != nil {
		return CustomHostname{}, f.Fail
	}
	f.next++
	id := fmt.Sprintf("ch-fake-%d", f.next)
	status, sslStatus := "pending", "pending_validation"
	if f.AutoActivate {
		status, sslStatus = "active", "active"
	}
	item := CustomHostname{
		ID:                 id,
		Hostname:           hostname,
		Status:             status,
		SSLStatus:          sslStatus,
		CustomOriginServer: strings.TrimSpace(strings.ToLower(customOriginServer)),
	}
	f.Hostnames[id] = item
	return item, nil
}

func (f *FakeCustomHostnames) GetCustomHostname(_ context.Context, id string) (CustomHostname, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Fail != nil {
		return CustomHostname{}, f.Fail
	}
	item, ok := f.Hostnames[id]
	if !ok {
		return CustomHostname{}, fmt.Errorf("cloudflare GET: HTTP 404")
	}
	return item, nil
}

func (f *FakeCustomHostnames) RevalidateCustomHostname(_ context.Context, id, _ string) (CustomHostname, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Fail != nil {
		return CustomHostname{}, f.Fail
	}
	item, ok := f.Hostnames[id]
	if !ok {
		return CustomHostname{}, fmt.Errorf("cloudflare PATCH: HTTP 404")
	}
	f.Revalidated = append(f.Revalidated, id)
	if f.AutoActivate {
		item.Status = "active"
		item.SSLStatus = "active"
		item.VerificationErrors = nil
		item.SSLValidationErrors = nil
		f.Hostnames[id] = item
	}
	return item, nil
}

func (f *FakeCustomHostnames) UpdateCustomHostnameOrigin(_ context.Context, id, customOriginServer string) (CustomHostname, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Fail != nil {
		return CustomHostname{}, f.Fail
	}
	item, ok := f.Hostnames[id]
	if !ok {
		return CustomHostname{}, fmt.Errorf("cloudflare PATCH: HTTP 404")
	}
	item.CustomOriginServer = strings.TrimSpace(strings.ToLower(customOriginServer))
	f.Hostnames[id] = item
	return item, nil
}

func (f *FakeCustomHostnames) DeleteCustomHostname(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Fail != nil {
		return f.Fail
	}
	delete(f.Hostnames, id)
	f.Deleted = append(f.Deleted, id)
	return nil
}

func (f *FakeCustomHostnames) DCVDelegationUUID(_ context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Fail != nil {
		return "", f.Fail
	}
	if f.DCVUUID == "" {
		return "dev0000000000000", nil
	}
	return f.DCVUUID, nil
}

func (f *FakeCustomHostnames) SetStatus(id, status, sslStatus string, errs ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if item, ok := f.Hostnames[id]; ok {
		item.Status = status
		item.SSLStatus = sslStatus
		item.VerificationErrors = append([]string(nil), errs...)
		f.Hostnames[id] = item
	}
}
