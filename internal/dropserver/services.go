package dropserver

import (
	"context"
	"net/http"
	"regexp"
	"sync"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dnsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/guestlogin"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/polarx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/replica"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/webpush"
)

// Services are what the server's operations use outside the database.
//
// The server holds only write access to secrets: Secrets is an
// awsx.SecretWriter (Put and Delete), never a reader, so no operation can
// read a value back (TestServerNeverReadsSecrets keeps it that way).
type Services struct {
	GuestIdentity *guestlogin.Issuer
	// Secrets stores app secret values in SSM, or a fake; nil means this
	// server has no secret store (plain local serve), and secret writes
	// answer 503 secrets_unavailable.
	Secrets awsx.SecretWriter
	// SSMPrefix is the parameter prefix (awsx.DefaultSSMPrefix when empty).
	SSMPrefix string
	// Releases stores uploaded release executables in S3, or a fake, by
	// content at awsx.ReleaseKey(sha256). Catalog acceptance also needs a
	// BlobReader to verify submitted release bytes. Nil means there is no release
	// store (plain local serve), and upload links answer 503
	// releases_unavailable.
	Releases awsx.BlobWriter
	Backups  awsx.BackupStore
	// ReleaseMaxBytes caps one release upload: dropapi.MaxReleaseBytes when
	// zero, and never more (DROP_RELEASE_MAX_BYTES may only lower it).
	ReleaseMaxBytes int64
	// ProbeSocket, when set (DROP_MANIFEST_PROBE_SOCKET), sends manifest
	// probes to a local `drop agent manifest-probe` socket on a NibRunner
	// host; empty (the default) hands each probe to a capable node
	// (probes.go), so the control plane needs no KVM.
	ProbeSocket string
	// AppDomain is the domain under which apps get their hostname,
	// <slug>.<AppDomain> (DROP_APP_DOMAIN); empty leaves new apps without a
	// hostname.
	LegalDocs                LegalDocs
	AppDomain                string
	ReplicaBucket, AWSRegion string
	// LocalBackupPresignOnly marks a loopback-only backup presigner (used by
	// --fake-aws): node agents on the same host still use presigned capture and
	// restore URLs, while browser downloads stream through the control plane and
	// external imports use chunked proxy_upload instead of unreachable 127.0.0.1 URLs.
	LocalBackupPresignOnly bool
	// Usage reads the replica bucket's access logs and inventory and manages
	// its per-app request-metrics filters (usage.go); nil, or a UsageConfig
	// that is not Enabled, turns metering off.
	Usage       awsx.UsageStore
	UsageConfig awsx.UsageConfig
	// DNS is the app domain's zone (DROP_DNS_ZONE_ID, DROP_DNS_TOKEN_FILE);
	// nil leaves app DNS to the operator (dns.go). A stored dns platform
	// credential takes precedence (platform_credentials.go).
	DNS dnsx.Provider
	// CustomHostnames manages Cloudflare for SaaS Custom Hostnames (or a fake
	// in tests / dev mode). When nil, falls back to DNS if it implements
	// dnsx.CustomHostnameProvider.
	CustomHostnames         dnsx.CustomHostnameProvider
	CustomDomainCNAMETarget string
	CustomDomainDevFake     bool
	LookupCNAME             func(ctx context.Context, host string) (string, error)
	LookupIP                func(ctx context.Context, host string) ([]string, error)
	LookupNS                func(ctx context.Context, domain string) ([]string, error)
	// Replica is the durability barrier (DROP_REPLICA_SOCKET, replica_barrier.go);
	// nil means no barrier: effects and answers follow the commit at once.
	Replica replica.Barrier
	// Keys is KMS, or a fake, for the envelope-encrypted platform
	// credentials; nil means stored credentials can be neither written nor
	// read. KMSKeyID (DROP_KMS_KEY_ID) is the key new values are encrypted
	// under; empty refuses platform_credential.set.
	Keys     awsx.KeyService
	KMSKeyID string
	// NewDNS builds the zone provider from a stored dns credential
	// (dnsx.NewCloudflareToken when nil; tests supply a fake).
	NewDNS func(zoneID, token string) (dnsx.Provider, error)
	// Polar configures Polar.sh checkout and webhook handling (POLAR_*).
	Polar       *polarx.Config
	PolarClient polarx.Client
	// AllowSimulatedCredits explicitly permits simulated credits.buy when Polar
	// is unconfigured (only enabled in --fake-aws / test mode; production fails closed).
	AllowSimulatedCredits bool
	// Edition selects standard (default), enterprise (production post-contract),
	// or enterprise_demo (pre-contract evaluation demo with role switching).
	Edition dropapi.Edition
	// BillingMode selects prepaid (default for standard) vs metered (default
	// for enterprise and enterprise_demo).
	BillingMode dropapi.BillingMode
	// EnterpriseDemo holds Enterprise / Enterprise Demo settings (OrgName,
	// JITDomains, AppLimit, and Enabled=true when Edition==enterprise_demo).
	EnterpriseDemo EnterpriseDemoConfig
	// WebPush configures first-party VAPID Web Push notifications (DROP_VAPID_*).
	WebPush *webpush.Config
	// WebPushClient optionally overrides the outbound Web Push delivery client
	// (tests only; nil uses a hardened SSRF-checked client built from WebPush).
	WebPushClient *webpush.Client
}

func (s Services) polarClient() polarx.Client {
	if s.PolarClient != nil {
		return s.PolarClient
	}
	if s.Polar != nil {
		return polarx.NewHTTPClient(s.Polar)
	}
	return nil
}

// metering reports whether the usage collector runs on this server.
func (s Services) metering() bool { return s.Usage != nil && s.UsageConfig.Enabled() }

// metricsFilters reports whether the server manages per-app request-metrics
// filters: only with metering on and a replica bucket.
func (s Services) metricsFilters() bool {
	return s.metering() && s.UsageConfig.ReplicaBucket != "" && !s.UsageConfig.DisableRequestMetrics
}

const servicesStoreKey = "dropServices"

var (
	pendingMu sync.Mutex
	pending   Services
)

// UseServices gives the next server this process starts its services. serve
// calls it after opening the stores and before appserver.Serve; PreRegister
// hands them to the app.
func UseServices(s Services) {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	pending = s
}

// SetServices sets the services of one app directly (tests).
func SetServices(app core.App, s Services) {
	app.Store().Set(servicesStoreKey, s.withDefaults())
	if !app.Store().Has(platformStoreKey) {
		app.Store().Set(platformStoreKey, &platformState{})
	}
	if !app.Store().Has(buildCacheKey) {
		app.Store().Set(buildCacheKey, &privateBuildCache{entries: make(map[string]*inspectedBuild)})
	}
}

func (s Services) withDefaults() Services {
	if s.SSMPrefix == "" {
		s.SSMPrefix = awsx.DefaultSSMPrefix
	}
	if s.ReleaseMaxBytes <= 0 || s.ReleaseMaxBytes > dropapi.MaxReleaseBytes {
		s.ReleaseMaxBytes = dropapi.MaxReleaseBytes
	}
	if s.EnterpriseDemo.Enabled && s.Edition == "" {
		s.Edition = dropapi.EditionEnterpriseDemo
	}
	if s.Edition == dropapi.EditionEnterpriseDemo {
		s.EnterpriseDemo.Enabled = true
	}
	if s.Edition == dropapi.EditionEnterprise || s.Edition == dropapi.EditionEnterpriseDemo {
		s.EnterpriseDemo = s.EnterpriseDemo.Normalized()
		if s.BillingMode == "" {
			s.BillingMode = dropapi.BillingModeMetered
		}
	}
	return s
}

// takeServices stores the pending services in a new app (Hooks.PreRegister).
func takeServices(app core.App) {
	pendingMu.Lock()
	s := pending
	pendingMu.Unlock()
	SetServices(app, s)
}

func servicesOf(app core.App) Services {
	s, _ := app.Store().Get(servicesStoreKey).(Services)
	return s.withDefaults()
}

var appDomainPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// ValidAppDomain reports whether domain can hold app hostnames: a lower-case
// DNS name with at least two labels, short enough for a 32-character slug.
func ValidAppDomain(domain string) bool {
	return len(domain) <= 253-33 && appDomainPattern.MatchString(domain)
}

// secretsUnavailable is the answer when the server has no secret store.
func secretsUnavailable() *dropapi.Error {
	return &dropapi.Error{Status: http.StatusServiceUnavailable, Code: dropapi.CodeSecretsUnavailable,
		Message: "This server has no secret store. Secrets work on a hosted Drop (or with --fake-aws)."}
}

// Where an operation call came from, for a secret's set_via. Only code in this
// process can mark a request: the MCP tool drop_write (M6) calls the operation
// route in-process with a request marked by WithVia.
type viaKey struct{}

// WithVia marks a request as coming through via (dropapi.SetViaMCP).
func WithVia(r *http.Request, via string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), viaKey{}, via))
}

func (c *Ctx) via() string {
	if c.Request != nil {
		if v, _ := c.Request.Context().Value(viaKey{}).(string); v == dropapi.SetViaMCP {
			return dropapi.SetViaMCP
		}
	}
	return dropapi.SetViaUI
}
