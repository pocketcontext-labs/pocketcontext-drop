package client

import (
	"context"
	"log"
	"path/filepath"
	"strconv"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dnsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/polarx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/replica"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/webpush"
)

// EnvAppDomain names the domain under which apps get their hostnames.
const (
	EnvAppDomain               = "DROP_APP_DOMAIN"
	EnvReplicaBucket           = "DROP_REPLICA_BUCKET"
	EnvLegacyCrewReplicaBucket = "DROP_CREW_REPLICA_BUCKET"
)

// EnvDNSZoneID and EnvDNSTokenFile turn on per-app DNS records: the
// Cloudflare zone of DROP_APP_DOMAIN and a file holding an API token with
// Zone DNS Edit on it (a systemd credential, for example).
const (
	EnvDNSZoneID               = "DROP_DNS_ZONE_ID"
	EnvDNSTokenFile            = "DROP_DNS_TOKEN_FILE"
	EnvCustomDomainCNAMETarget = "DROP_CUSTOM_DOMAIN_CNAME_TARGET"
	EnvCustomDomainTokenFile   = "DROP_CUSTOM_DOMAIN_TOKEN_FILE"
	EnvCustomDomainDevFake     = "DROP_CUSTOM_DOMAIN_DEV_FAKE"
)

// EnvManifestProbeSocket optionally sends manifest probes to a local
// `drop agent manifest-probe` socket instead of the nodes (a control plane
// on a NibRunner host only).
const EnvManifestProbeSocket = "DROP_MANIFEST_PROBE_SOCKET"

// EnvReleaseMaxBytes optionally lowers the release upload cap below 512 MiB.
const EnvReleaseMaxBytes = "DROP_RELEASE_MAX_BYTES"

// EnvReplicaSocket turns on the durability barrier: the control socket of the
// Litestream process that replicates the server's private working database.
// EnvReplicaTimeout bounds one wait (a Go duration, 1s-60s, default 5s), and
// EnvControlLiveDB, when set, is the database path Litestream follows; serve
// refuses to start when it is not the server's working database.
const (
	EnvReplicaSocket  = "DROP_REPLICA_SOCKET"
	EnvReplicaTimeout = "DROP_REPLICA_TIMEOUT"
	EnvControlLiveDB  = "DROP_CONTROL_LIVE_DB"
)

// replicaBarrier reads the durability barrier's configuration; nil when
// DROP_REPLICA_SOCKET is unset.
func replicaBarrier(getenv func(string) string) (*replica.Socket, error) {
	socket := getenv(EnvReplicaSocket)
	if socket == "" {
		if getenv(EnvReplicaTimeout) != "" {
			return nil, fail(2, "%s needs %s", EnvReplicaTimeout, EnvReplicaSocket)
		}
		return nil, nil
	}
	if !filepath.IsAbs(socket) {
		return nil, fail(2, "%s must be an absolute path", EnvReplicaSocket)
	}
	timeout := replica.DefaultTimeout
	if raw := getenv(EnvReplicaTimeout); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < time.Second || d > time.Minute {
			return nil, fail(2, "%s must be a duration from 1s to 60s", EnvReplicaTimeout)
		}
		timeout = d
	}
	live := getenv(EnvControlLiveDB)
	if live != "" && !filepath.IsAbs(live) {
		return nil, fail(2, "%s must be an absolute path", EnvControlLiveDB)
	}
	return replica.NewSocket(socket, timeout, live), nil
}

// serveServices opens the stores for serve and returns what the server's
// operations get: only the secret store's write side (the server never reads
// a secret), its SSM prefix, the release store's write side, the release cap
// (DROP_RELEASE_MAX_BYTES, optional, at most 90 MiB) and the app domain
// (DROP_APP_DOMAIN, optional).
func serveServices(a *args, listenAddr string, getenv func(string) string) (dropserver.Services, error) {
	replicaBucket := getenv(EnvReplicaBucket)
	if replicaBucket == "" {
		replicaBucket = getenv(EnvLegacyCrewReplicaBucket)
	}
	s := dropserver.Services{ReplicaBucket: replicaBucket, AWSRegion: getenv(awsx.EnvRegion)}
	s.LegalDocs = dropserver.LegalDocs{TermsURL: getenv("DROP_TERMS_URL"), PrivacyURL: getenv("DROP_PRIVACY_URL"), TermsVersion: getenv("DROP_TERMS_VERSION")}
	if domain := getenv(EnvAppDomain); domain != "" {
		if !dropserver.ValidAppDomain(domain) {
			return s, fail(2, "%s must be a lower-case domain name such as apps.example.com", EnvAppDomain)
		}
		s.AppDomain = domain
	}
	if zone, tokenFile := getenv(EnvDNSZoneID), getenv(EnvDNSTokenFile); zone != "" || tokenFile != "" {
		if s.AppDomain == "" || zone == "" || tokenFile == "" {
			return s, fail(2, "%s and %s go together and need %s", EnvDNSZoneID, EnvDNSTokenFile, EnvAppDomain)
		}
		cf, err := dnsx.NewCloudflare(zone, tokenFile)
		if err != nil {
			return s, fail(2, "%v", err)
		}
		s.DNS = cf
	}
	if cname := getenv(EnvCustomDomainCNAMETarget); cname != "" {
		s.CustomDomainCNAMETarget = cname
	}
	if tokenFile := getenv(EnvCustomDomainTokenFile); tokenFile != "" {
		zone := getenv(EnvDNSZoneID)
		if zone == "" {
			return s, fail(2, "%s requires %s", EnvCustomDomainTokenFile, EnvDNSZoneID)
		}
		cf, err := dnsx.NewCloudflare(zone, tokenFile)
		if err != nil {
			return s, fail(2, "%v", err)
		}
		s.CustomHostnames = cf
	}
	if getenv(EnvCustomDomainDevFake) == "1" {
		s.CustomDomainDevFake = true
	}
	if socket := getenv(EnvManifestProbeSocket); socket != "" {
		if !filepath.IsAbs(socket) {
			return s, fail(2, "%s must be an absolute path", EnvManifestProbeSocket)
		}
		s.ProbeSocket = socket
	}
	barrier, err := replicaBarrier(getenv)
	if err != nil {
		return s, err
	}
	if barrier != nil {
		s.Replica = barrier
		log.Printf("drop: durability barrier on (Litestream socket %s, timeout %s)", getenv(EnvReplicaSocket), barrier.Timeout())
	}
	if raw := getenv(EnvReleaseMaxBytes); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 1<<20 || n > dropapi.MaxReleaseBytes {
			return s, fail(2, "%s must be a number of bytes from 1048576 to %d (512 MiB)", EnvReleaseMaxBytes, dropapi.MaxReleaseBytes)
		}
		s.ReleaseMaxBytes = n
	}
	usageCfg, err := awsx.UsageConfigFromEnv(getenv, s.AWSRegion, s.ReplicaBucket)
	if err != nil {
		return s, fail(2, "%v", err)
	}
	stores, err := openServeStores(a, listenAddr, getenv)
	if err != nil {
		return s, err
	}
	s.Secrets, s.SSMPrefix, s.Releases = stores.Secrets, stores.SSMPrefix, stores.Blobs
	// Platform credentials: KMS through the default credential chain (the
	// instance role on EC2) or the directory fake. Decrypting needs no key
	// id (each value names its key ARN); storing new values needs
	// DROP_KMS_KEY_ID, which the fake defaults.
	s.Keys = stores.Keys
	s.KMSKeyID = getenv(awsx.EnvKMSKeyID)
	if stores.Fake {
		s.AllowSimulatedCredits = true
		if s.KMSKeyID == "" {
			s.KMSKeyID = awsx.FakeKeyID
		}
		// A dns credential stored on a test server keeps its records in
		// memory instead of calling Cloudflare.
		zone := dnsx.NewFake()
		s.NewDNS = func(string, string) (dnsx.Provider, error) { return zone, nil }
		if s.CustomHostnames == nil {
			s.CustomHostnames = dnsx.NewFakeCustomHostnames(true)
		}
	}
	if s.KMSKeyID != "" {
		if err := awsx.ValidateKeyID(s.KMSKeyID); err != nil {
			return s, fail(2, "%v", err)
		}
	}
	if stores.Fake {
		var dirStore *awsx.DirBlobStore
		dirStore, err = awsx.NewDirBlobStore(filepath.Join(a.flags["fake-aws"], "backups"))
		if err == nil {
			s.Backups, err = awsx.StartPresignedFakeBackupStore(dirStore)
			s.LocalBackupPresignOnly = true
		}
	} else if bucket := getenv("DROP_BACKUP_BUCKET"); bucket != "" {
		if bucket == getenv(awsx.EnvBucket) || bucket == s.ReplicaBucket {
			return s, fail(2, "DROP_BACKUP_BUCKET must be a dedicated control-plane bucket")
		}
		cfg := awsx.Config{Region: s.AWSRegion, Bucket: bucket, SSMPrefix: s.SSMPrefix}
		var bs *awsx.Stores
		bs, err = awsx.OpenAWS(context.Background(), cfg)
		if err == nil {
			s.Backups = bs.Blobs.(*awsx.S3BlobStore)
		}
	}
	if err != nil {
		return s, err
	}
	if usageCfg.Enabled() {
		s.UsageConfig = usageCfg
		if stores.Fake {
			s.Usage = stores.Usage
		} else {
			store, err := awsx.OpenUsageAWS(context.Background(), usageCfg)
			if err != nil {
				return s, fail(2, "%v", err)
			}
			s.Usage = store
		}
		log.Printf("drop: usage metering on (log bucket %s, prefix %s)", usageCfg.LogBucket, usageCfg.LogPrefix)
	}
	polarCfg, err := polarx.ConfigFromEnv(getenv)
	if err != nil {
		return s, fail(2, "%v", err)
	}
	if polarCfg != nil {
		s.Polar = polarCfg
		s.PolarClient = polarx.NewHTTPClient(polarCfg)
		log.Printf("drop: Polar billing on (environment %s, api version %s, %d credit pack(s))", polarCfg.Environment, polarCfg.APIVersion, len(polarCfg.Packs()))
	}
	vapidCfg, err := webpush.ConfigFromEnv(getenv)
	if err != nil {
		return s, fail(2, "%v", err)
	}
	if vapidCfg != nil {
		s.WebPush = vapidCfg
		log.Printf("drop: Web Push notifications enabled (subject %s)", vapidCfg.Subject)
	}
	edition, billingMode, demoCfg, err := dropserver.ParseEditionConfig(getenv)
	if err != nil {
		return s, fail(2, "%v", err)
	}
	s.Edition = edition
	s.BillingMode = billingMode
	s.EnterpriseDemo = demoCfg
	switch edition {
	case dropapi.EditionEnterpriseDemo:
		log.Printf("drop: edition=%s billing_mode=%s org=%q domains=%v app_limit=%d", edition, billingMode, demoCfg.OrgName, demoCfg.JITDomains, demoCfg.AppLimit)
	case dropapi.EditionEnterprise:
		log.Printf("drop: edition=%s billing_mode=%s org=%q domains=%v", edition, billingMode, demoCfg.OrgName, demoCfg.JITDomains)
	default:
		if billingMode == dropapi.BillingModeMetered {
			log.Printf("drop: billing_mode=metered")
		}
	}
	return s, nil
}

// openServeStores opens the stores for serve. --fake-aws DIR keeps releases and
// secrets in a local directory for testing, and only with a loopback listen
// address. Hosted mode without it uses AWS through the default credential
// chain (docs/aws.md).
func openServeStores(a *args, listenAddr string, getenv func(string) string) (*awsx.Stores, error) {
	if a.has("fake-aws") {
		dir := a.flags["fake-aws"]
		if dir == "" {
			return nil, fail(2, "--fake-aws needs a directory")
		}
		if err := awsx.CheckFakeAllowed(listenAddr); err != nil {
			return nil, fail(2, "%v", err)
		}
		stores, err := awsx.OpenFakeDir(dir)
		if err != nil {
			return nil, fail(1, "--fake-aws: %v", err)
		}
		log.Printf("drop: using %s", stores.Description)
		return stores, nil
	}
	cfg, err := awsx.ConfigFromEnv(getenv)
	if err != nil {
		return nil, fail(2, "%v", err)
	}
	stores, err := awsx.OpenAWS(context.Background(), cfg)
	if err != nil {
		return nil, fail(1, "%v", err)
	}
	return stores, nil
}
