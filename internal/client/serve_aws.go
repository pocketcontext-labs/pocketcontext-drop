package client

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dnsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/replica"
)

// EnvAppDomain names the domain under which apps get their hostnames.
const EnvAppDomain = "DROP_APP_DOMAIN"

// EnvDNSZoneID and EnvDNSTokenFile turn on per-app DNS records: the
// Cloudflare zone of DROP_APP_DOMAIN and a file holding an API token with
// Zone DNS Edit on it (a systemd credential, for example).
const (
	EnvDNSZoneID    = "DROP_DNS_ZONE_ID"
	EnvDNSTokenFile = "DROP_DNS_TOKEN_FILE"
)

// EnvManifestProbeSocket optionally sends manifest probes to a local
// `drop agent manifest-probe` socket instead of the nodes (a control plane
// on a NibRunner host only).
const EnvManifestProbeSocket = "DROP_MANIFEST_PROBE_SOCKET"

// EnvReleaseMaxBytes optionally lowers the release upload cap below 90 MiB.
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
func serveServices(a *args, hosted bool, listenAddr string, getenv func(string) string) (dropserver.Services, error) {
	s := dropserver.Services{CrewReplicaBucket: getenv("DROP_CREW_REPLICA_BUCKET"), AWSRegion: getenv(awsx.EnvRegion)}
	if raw := getenv("DROP_OFFLINE_GRANT_RETENTION_DAYS"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 1 || n > 3660 || getenv(EnvReplicaSocket) == "" {
			return s, fail(2, "DROP_OFFLINE_GRANT_RETENTION_DAYS requires 1..3660 days and DROP_REPLICA_SOCKET")
		}
		s.OfflineRetentionDays = n
	}
	if raw := getenv("DROP_S3_RETENTION_GRACE"); raw != "" {
		grace, err := time.ParseDuration(raw)
		if err != nil || grace <= 0 || s.OfflineRetentionDays != 7 || s.CrewReplicaBucket == "" {
			return s, fail(2, "DROP_S3_RETENTION_GRACE requires a positive duration, a replica bucket, and seven-day offline retention")
		}
		s.RetentionGrace = grace
	}
	s.BetaLegal = dropserver.BetaLegal{TermsURL: getenv("DROP_TERMS_URL"), PrivacyURL: getenv("DROP_PRIVACY_URL"), TermsVersion: getenv("DROP_TERMS_VERSION")}
	assigned := map[string]bool{}
	for _, pool := range []struct {
		variable string
		nodes    *[]string
	}{{"DROP_BETA_NODES", &s.BetaNodes}, {"DROP_BETA_OWNER_NODES", &s.BetaOwnerNodes}} {
		if raw := getenv(pool.variable); raw != "" {
			for _, entry := range strings.Split(raw, ",") {
				name := strings.TrimSpace(entry)
				if !dropapi.NodeNamePattern.MatchString(name) || assigned[name] {
					return s, fail(2, "%s requires distinct node names, each in only one Beta pool", pool.variable)
				}
				assigned[name] = true
				*pool.nodes = append(*pool.nodes, name)
			}
		}
	}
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
			return s, fail(2, "%s must be a number of bytes from 1048576 to %d (90 MiB)", EnvReleaseMaxBytes, dropapi.MaxReleaseBytes)
		}
		s.ReleaseMaxBytes = n
	}
	usageCfg, err := awsx.UsageConfigFromEnv(getenv, s.AWSRegion, s.CrewReplicaBucket)
	if err != nil {
		return s, fail(2, "%v", err)
	}
	if s.RetentionGrace > 0 && (!usageCfg.Enabled() || usageCfg.InventoryPrefix == "") {
		return s, fail(2, "DROP_S3_RETENTION_GRACE requires metering and an all-versions inventory prefix")
	}
	stores, err := openServeStores(a, hosted, listenAddr)
	if err != nil || stores == nil {
		if err == nil && usageCfg.Enabled() {
			log.Printf("drop: usage metering needs hosted mode or --fake-aws; it is off")
		}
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
		if s.KMSKeyID == "" {
			s.KMSKeyID = awsx.FakeKeyID
		}
		// A dns credential stored on a test server keeps its records in
		// memory instead of calling Cloudflare.
		zone := dnsx.NewFake()
		s.NewDNS = func(string, string) (dnsx.Provider, error) { return zone, nil }
	}
	if s.KMSKeyID != "" {
		if err := awsx.ValidateKeyID(s.KMSKeyID); err != nil {
			return s, fail(2, "%v", err)
		}
	}
	if stores.Fake {
		s.Backups, err = awsx.NewDirBlobStore(filepath.Join(a.flags["fake-aws"], "backups"))
	} else if bucket := getenv("DROP_BACKUP_BUCKET"); bucket != "" {
		if bucket == getenv(awsx.EnvBucket) || bucket == s.CrewReplicaBucket {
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
	return s, nil
}

// openServeStores opens the stores for serve. --fake-aws DIR keeps releases and
// secrets in a local directory for testing, and only with a loopback listen
// address. Hosted mode without it uses AWS through the default credential
// chain (docs/aws.md); plain local serve without it opens nothing.
func openServeStores(a *args, hosted bool, listenAddr string) (*awsx.Stores, error) {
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
	if !hosted {
		return nil, nil
	}
	cfg, err := awsx.ConfigFromEnv(os.Getenv)
	if err != nil {
		return nil, fail(2, "%v", err)
	}
	stores, err := awsx.OpenAWS(context.Background(), cfg)
	if err != nil {
		return nil, fail(1, "%v", err)
	}
	return stores, nil
}
