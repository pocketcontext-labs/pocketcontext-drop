package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/hostservices"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/offlinebudget"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/render"
)

// Host services (docs/agent.md "Host services"). `drop agent run` with
// DROP_AGENT_HOST_SERVICES=s3 gives every managed Crew app the node's S3
// proxy instead of a workload identity token and writes
// <state dir>/host-services.json (apps, buckets, limits) before desired.json.
// `drop agent host-services`, a separate process and unit, serves the proxy
// on the root-only socket nibrunnerd forwards guest connections to; it signs
// each app's web-identity token itself and exchanges it for that app's STS
// session, so no credential ever enters a guest.
const (
	EnvHostServices       = "DROP_AGENT_HOST_SERVICES"
	EnvHostServicesSocket = "DROP_HOST_SERVICES_SOCKET"
	EnvHostServicesPeer   = "DROP_HOST_SERVICES_PEER_UID"
	EnvHostServicesS3     = "DROP_HOST_SERVICES_S3_ENDPOINT"
	EnvHostServicesSTS    = "DROP_HOST_SERVICES_STS_ENDPOINT"
	EnvHostServicesRegion = "DROP_HOST_SERVICES_STS_REGION"

	HostServicesAppsFile  = "host-services.json"
	HostServicesUsageFile = "host-services-usage.json"
)

// hostServicesEnabled reads DROP_AGENT_HOST_SERVICES: empty (off) or s3.
func hostServicesEnabled(getenv func(string) string) (bool, error) {
	switch getenv(EnvHostServices) {
	case "":
		return false, nil
	case "s3":
		return true, nil
	}
	return false, fmt.Errorf("%s must be empty or s3", EnvHostServices)
}

// HostServicesConfig configures `drop agent host-services`.
type HostServicesConfig struct {
	nodeConfig     Config
	budget         hostservices.Budget
	identity       identityConfig
	mailCredential string
	Desired        string
	StateDir       string
	Socket         string
	PeerUID        uint32
	S3Endpoint     string
	STSEndpoint    string
	STSRegion      string
}

func (c HostServicesConfig) appsPath() string { return filepath.Join(c.StateDir, HostServicesAppsFile) }
func (c HostServicesConfig) usagePath() string {
	return filepath.Join(c.StateDir, HostServicesUsageFile)
}

// endpointOK accepts an https URL, or http on loopback (offline tests).
func endpointOK(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && awsx.IsLoopbackHost(u.Hostname()))
}

// LoadHostServicesConfig reads the same environment file as `drop agent run`.
func LoadHostServicesConfig(getenv func(string) string, o Overrides) (HostServicesConfig, error) {
	base, err := LoadConfig(getenv, o, true)
	if err != nil {
		return HostServicesConfig{}, err
	}
	c := HostServicesConfig{nodeConfig: base, identity: base.identity, Desired: base.Desired, StateDir: base.StateDir,
		Socket: getenv(EnvHostServicesSocket), S3Endpoint: getenv(EnvHostServicesS3), STSEndpoint: getenv(EnvHostServicesSTS),
		STSRegion: getenv(EnvHostServicesRegion)}
	if dir := getenv(EnvCredentialsDirectory); dir != "" {
		c.mailCredential = filepath.Join(dir, "sign-in-email.toml")
	}
	if v := o["socket"]; v != "" {
		c.Socket = v
	}
	if c.Socket == "" {
		c.Socket = hostservices.DefaultSocketPath
	}
	if c.Desired == "" || !filepath.IsAbs(c.Desired) || !filepath.IsAbs(c.StateDir) || !filepath.IsAbs(c.Socket) {
		return c, fmt.Errorf("%s, the state directory and %s must be absolute paths", EnvDesired, EnvHostServicesSocket)
	}
	if raw := getenv(EnvHostServicesPeer); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 32)
		if err != nil {
			return c, fmt.Errorf("%s must be nibrunnerd's numeric uid", EnvHostServicesPeer)
		}
		c.PeerUID = uint32(n)
	}
	for name, v := range map[string]string{EnvHostServicesS3: c.S3Endpoint, EnvHostServicesSTS: c.STSEndpoint} {
		if v != "" && !endpointOK(v) {
			return c, fmt.Errorf("%s must be an https URL (http only on loopback)", name)
		}
	}
	if c.STSRegion == "" {
		c.STSRegion = getenv(awsx.EnvRegion)
	}
	if c.identity.issuer == "" && (base.HostServices || c.mailCredential == "") {
		return c, errors.New("host services need the workload identity settings (DROP_IDENTITY_ISSUER, DROP_IDENTITY_ROLE_ARN, DROP_IDENTITY_KEY_FILE)")
	}
	return c, nil
}

// stsSessions exchanges the agent's own per-app web-identity token for the
// app's STS session and caches it until five minutes before it expires.
type stsSessions struct {
	signer   *workloadSigner
	region   string
	endpoint string
	client   *http.Client
	now      func() time.Time

	mu       sync.Mutex
	sessions map[string]*session
}

type session struct {
	mu    sync.Mutex
	creds aws.Credentials
}

const sessionRefreshWindow = 5 * time.Minute

func (s *stsSessions) Credentials(ctx context.Context, appID string) (aws.Credentials, error) {
	s.mu.Lock()
	if s.sessions == nil {
		s.sessions = map[string]*session{}
	}
	sess := s.sessions[appID]
	if sess == nil {
		sess = &session{}
		s.sessions[appID] = sess
	}
	s.mu.Unlock()
	sess.mu.Lock()
	defer sess.mu.Unlock()
	now := s.now()
	if sess.creds.AccessKeyID != "" && sess.creds.Expires.Sub(now) > sessionRefreshWindow {
		return sess.creds, nil
	}
	s.signer.mu.Lock()
	token, err := s.signer.token(appID, now)
	s.signer.mu.Unlock()
	if err != nil {
		return aws.Credentials{}, err
	}
	client := sts.New(sts.Options{Region: s.region, Credentials: aws.AnonymousCredentials{}, HTTPClient: s.client}, func(o *sts.Options) {
		if s.endpoint != "" {
			o.BaseEndpoint = aws.String(s.endpoint)
		}
	})
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := client.AssumeRoleWithWebIdentity(ctx, &sts.AssumeRoleWithWebIdentityInput{
		RoleArn: aws.String(s.signer.role), RoleSessionName: aws.String(appID), WebIdentityToken: aws.String(string(token)),
		DurationSeconds: aws.Int32(3600),
	})
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("STS refused the app's web identity: %s", awsErrorCode(err))
	}
	c := out.Credentials
	if c == nil || c.AccessKeyId == nil || c.SecretAccessKey == nil || c.SessionToken == nil || c.Expiration == nil {
		return aws.Credentials{}, errors.New("STS answered without credentials")
	}
	sess.creds = aws.Credentials{AccessKeyID: *c.AccessKeyId, SecretAccessKey: *c.SecretAccessKey, SessionToken: *c.SessionToken,
		CanExpire: true, Expires: *c.Expiration, Source: "drop-host-services"}
	return sess.creds, nil
}

// RunHostServices serves host services until ctx ends.
func RunHostServices(ctx context.Context, c HostServicesConfig, logf func(string, ...any)) error {
	signer, err := c.identity.load()
	if err != nil {
		return err
	}
	if signer == nil {
		return runHostServices(ctx, c, nil, nil, logf)
	}
	secret, err := ReadSecret(c.nodeConfig.SecretFile)
	if err != nil {
		return err
	}
	node := NewClient(c.nodeConfig, secret, "storage-proxy")
	c.budget = func(ctx context.Context, in dropapi.StorageBudget) error {
		ctx, cancel := context.WithTimeout(ctx, PullTimeout)
		defer cancel()
		var out struct {
			Accepted bool `json:"accepted"`
		}
		if err := node.authed(ctx, http.MethodPost, dropapi.AgentReportRoute, in, &out); err != nil {
			return err
		}
		if !out.Accepted {
			return errors.New("storage budget authorization unavailable")
		}
		return nil
	}
	return runHostServices(ctx, c, signer, nil, logf)
}

func runHostServices(ctx context.Context, c HostServicesConfig, signer *workloadSigner, client *http.Client, logf func(string, ...any)) error {
	registry := &hostservices.Registry{AppsPath: c.appsPath()}
	srv := &hostservices.Server{Socket: c.Socket, PeerUID: c.PeerUID, Lookup: registry.Lookup, Logf: logf}
	if c.mailCredential != "" {
		mail, err := hostservices.NewSignInEmail(c.mailCredential, c.Desired)
		if err != nil {
			if signer == nil {
				return errors.New("host services could not load the sign-in email credential")
			}
			if !errors.Is(err, os.ErrNotExist) {
				logf("host services: invalid sign-in email credential; email disabled")
			}
		}
		srv.Mail = mail
	}
	if signer == nil && srv.Mail == nil {
		return errors.New("host services need a sign-in email credential or workload identity")
	}
	l, err := srv.Listen()
	if err != nil {
		return err
	}
	defer l.Close()
	logf("host services: listening on %s for uid %d", c.Socket, c.PeerUID)
	if signer == nil {
		return srv.Serve(ctx, l)
	}
	usage, err := hostservices.OpenUsage(c.usagePath())
	if err != nil {
		return err
	}
	if client == nil {
		// No environment proxy and no redirects: a signed request goes to S3 or
		// STS as built, and a redirect reaches the guest as S3 answered it.
		client = &http.Client{
			Transport: &http.Transport{Proxy: nil, ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 64,
				IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ExpectContinueTimeout: 2 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	region := c.STSRegion
	creds := &stsSessions{signer: signer, region: region, endpoint: c.STSEndpoint, client: client, now: time.Now}
	srv.Proxy = &hostservices.Proxy{Budget: c.budget, Upstream: hostservices.Upstream{Endpoint: c.S3Endpoint, Client: client}, Creds: creds, Usage: usage, Logf: logf}
	if c.nodeConfig.OfflineGrants {
		store, err := offlinebudget.OpenComputeGuard(c.StateDir, c.nodeConfig.OfflineGrantEpoch)
		if err != nil {
			return err
		}
		defer store.Close()
		srv.Proxy.LocalBudget = store
	}
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				if err := usage.Flush(time.Now()); err != nil {
					logf("host services: writing usage: %v", err)
				}
				return
			case <-t.C:
				if err := usage.Flush(time.Now()); err != nil {
					logf("host services: writing usage: %v", err)
				}
			}
		}
	}()
	err = srv.Serve(ctx, l)
	<-flushed
	return err
}

// hostAppEntry is the host-services.json entry of one rendered app.
func hostAppEntry(app dropapi.DesiredApp) hostservices.AppEntry {
	e := hostservices.AppEntry{AppID: app.AppID, DeploymentID: app.DeploymentID, Bucket: app.CrewReplicaBucket, Region: app.AWSRegion}
	if app.Grant != nil {
		e.GrantID = app.Grant.ID
	}
	if l := app.Limits; l != nil {
		e.Limits = hostservices.FileLimits{RPS: l.RPS, Burst: l.Burst, MaxObjectBytes: l.MaxObjectBytes, StoredBytesQuota: l.StoredBytesQuota, MonthlyBytesOut: l.MonthlyBytesOut}
	}
	return e
}

// hostUsage reads the proxy's counters of each app's deployment for a report.
func hostUsage(path string) map[string]*dropapi.HostUsage {
	f, err := hostservices.ReadUsageFile(path)
	if err != nil {
		return nil
	}
	out := map[string]*dropapi.HostUsage{}
	for _, d := range f.Deployments {
		if d == nil || d.Seq <= 0 {
			continue
		}
		c := d.Counters
		u := &dropapi.HostUsage{DeploymentID: d.DeploymentID, Seq: d.Seq, Counters: dropapi.UsageCounters{
			ReadRequests: c.ReadRequests, WriteRequests: c.WriteRequests, ListRequests: c.ListRequests, DeleteRequests: c.DeleteRequests,
			RejectedRequests: c.RejectedRequests, BudgetRefusals: c.BudgetRefusals, BytesIn: c.BytesIn, BytesOut: c.BytesOut}}
		if !u.Counters.Valid() {
			continue
		}
		out[d.DeploymentID] = u
	}
	return out
}

// awsErrorCode names an AWS error by its code only (never its message,
// which can echo request values).
func awsErrorCode(err error) string {
	var api smithy.APIError
	if errors.As(err, &api) {
		return api.ErrorCode()
	}
	return "request failed"
}

// hostPlan is what one applied desired document grants on host services.
// Entries outlive the grant while their VM is alive: an app keeps S3 when
// it is stopped, removed or redeployed until NibRunner reports that VM
// stopped or gone, so its terminate hook can finish the final sync. Local-only apps and apps with a control-plane S3 block
// lose access at once. Nothing else is remembered: each pass
// derives host-services.json from this plan, the previous file and
// reported.json.
type hostPlan struct {
	grants    []hostservices.AppEntry // running or on-request apps rendered with host S3
	keep      []string                // apps whose previous desired.json entry is kept
	localOnly map[string]bool
}

func newHostPlan(apps map[string]dropapi.DesiredApp, rejected []render.AppError, keep []string, localOnly map[string]bool) hostPlan {
	refused := map[string]bool{}
	for _, r := range rejected {
		refused[r.AppID] = true
	}
	p := hostPlan{keep: slices.Clone(keep), localOnly: localOnly}
	for _, id := range slices.Sorted(maps.Keys(apps)) {
		if !refused[id] {
			p.grants = append(p.grants, hostAppEntry(apps[id]))
		}
	}
	return p
}

// entries derives host-services.json: the grants, plus each previous entry
// that is not local-only and whose VM is not known to be down (an app whose
// previous desired.json entry is kept keeps its entries as they were). A
// nil vms counts every VM alive.
func (p hostPlan) entries(previous []hostservices.AppEntry, vms *vmView) []hostservices.AppEntry {
	out := slices.Clone(p.grants)
	for _, e := range previous {
		granted := slices.ContainsFunc(out, func(x hostservices.AppEntry) bool {
			return x.AppID == e.AppID && x.DeploymentID == e.DeploymentID
		})
		if granted || p.localOnly[e.AppID] {
			continue
		}
		if slices.Contains(p.keep, e.AppID) || vms == nil || !vms.deploymentDown(e.AppID, e.DeploymentID) {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(x, y hostservices.AppEntry) int {
		if c := strings.Compare(x.AppID, y.AppID); c != 0 {
			return c
		}
		return strings.Compare(x.DeploymentID, y.DeploymentID)
	})
	return out
}

// writeHostApps rewrites host-services.json when it changes and returns the
// entries it now holds. reconcile calls it before desired.json with every
// VM alive; report passes call it with reported.json to revoke the entries
// of VMs that are down.
func (a *Agent) writeHostApps(plan hostPlan, vms *vmView) ([]hostservices.AppEntry, error) {
	path := filepath.Join(a.cfg.StateDir, HostServicesAppsFile)
	var previous hostservices.AppsFile
	raw, err := readOptional(path)
	if err != nil {
		return nil, err
	}
	if raw != nil {
		_ = json.Unmarshal(raw, &previous)
	}
	entries := plan.entries(previous.Apps, vms)
	if previous.Schema == hostservices.AppsSchema && reflect.DeepEqual(previous.Apps, entries) {
		return entries, nil
	}
	if len(entries) == 0 && previous.Schema == "" {
		return entries, nil
	}
	if err := hostservices.WriteAppsFile(path, entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// fence revokes host S3 from apps whose VM is down and sets Fence on each
// handed-off app that is stopped, whose VM is down and that holds no
// host-services.json entry any more (written to disk). The seq is always
// the current desired Handoff; on any doubt there is no fence, and the
// control plane decides when to give up.
func (a *Agent) fence(apps []dropapi.AppReport, rep *nibReported) {
	if a.host == nil {
		return
	}
	vms := newVMView(rep, a.hostID, a.writtenRevision, a.now())
	entries, err := a.writeHostApps(*a.host, &vms)
	if err != nil {
		a.logf("writing %s: %v", HostServicesAppsFile, err)
		return
	}
	if a.grants != nil && vms.settled {
		active, err := a.grants.ActiveDeployments()
		if err != nil {
			a.logf("reading local grants: %v", err)
			return
		}
		for _, d := range active {
			// A rejected desired entry retains its existing deployment.
			kept := slices.Contains(a.host.keep, d.App) || slices.ContainsFunc(a.intents, func(i appIntent) bool { return i.AppID == d.App && i.DeploymentID == d.ID && i.Handoff == 0 })
			if !kept && vms.deploymentDown(d.App, d.ID) && !slices.ContainsFunc(entries, func(e hostservices.AppEntry) bool { return e.AppID == d.App && e.DeploymentID == d.ID }) {
				if err := a.grants.CloseDeployment(d.App, d.ID); err != nil {
					a.logf("closing deployment grant: %v", err)
					return
				}
			}
		}
	}
	for _, in := range a.intents {
		if in.Handoff <= 0 || !in.Stopped || in.AgentPhase != "" || !vms.down(in.AppID) ||
			slices.ContainsFunc(entries, func(e hostservices.AppEntry) bool { return e.AppID == in.AppID }) {
			continue
		}
		for i := range apps {
			if apps[i].AppID == in.AppID {
				apps[i].Fence = &dropapi.Fence{Seq: in.Handoff, HookOutcome: vms.hookOutcome(in.AppID)}
			}
		}
	}
}
