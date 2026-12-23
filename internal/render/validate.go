package render

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
)

// The 7.3 validation. The server never controls paths or commands: every value
// that reaches a path, a program or the environment is checked here, on the
// node, before it is rendered. Messages name fields, never values of env or
// secrets.

var (
	reAppID      = appspec.AppIDPattern
	reSHA256     = appspec.SHA256Pattern
	reExecutable = appspec.ExecutablePattern
	reHostID     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)
	reHostname   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
	reSSMPrefix  = regexp.MustCompile(`^(/[A-Za-z0-9_.-]+)+$`)
)

// Bounds from the data model (plan section 3) and nibrunner's schema; the
// app rules are shared with the server's operations (internal/appspec).
const (
	mib             = appspec.MiB
	minDiskMib      = appspec.MinDiskMiB
	maxDiskMib      = appspec.MaxDiskMiB
	maxReleaseBytes = appspec.MaxReleaseBytes
	minIdleMs       = appspec.MinIdleMs
	maxIdleMs       = appspec.MaxIdleMs
	minPort         = appspec.MinPort
	maxPort         = appspec.MaxPort
	minVCPU         = appspec.MinVCPU
	maxVCPU         = appspec.MaxVCPU
	minCPUWeight    = 1
	maxCPUWeight    = 10000
	minMemoryMib    = appspec.MinMemoryMiB
	maxMemoryMib    = appspec.MaxMemoryMiB
	maxEnvEntries   = appspec.MaxEnvEntries
	maxHostnames    = 16
	maxSeq          = 999999999
)

func deploymentIDOK(appID, deploymentID string) bool {
	return appspec.DeploymentIDOK(appID, deploymentID)
}

// checkInput refuses a malformed input as a whole.
func checkInput(in Input) error {
	bad := func(format string, args ...any) error {
		return &Error{Code: CodeInvalidInput, Message: fmt.Sprintf(format, args...)}
	}
	if !reHostID.MatchString(in.HostID) {
		return bad("hostId is not a nibrunner identifier")
	}
	if in.DesiredSeq < 0 || in.DesiredSeq > maxSeq {
		return bad("desiredSeq out of range")
	}
	suffix := in.Limits.AllowedHostSuffix
	if !strings.HasPrefix(suffix, ".") || !reHostname.MatchString("x"+suffix) {
		return bad("limits.allowedHostSuffix must be a dot followed by a hostname")
	}
	if !reSSMPrefix.MatchString(in.Limits.SSMPrefix) {
		return bad("limits.ssmPrefix must be an absolute parameter path without a trailing slash")
	}
	if in.Limits.AllocatableVCPU < 0 || in.Limits.AllocatableMemoryMib < 0 {
		return bad("limits.allocatable values must not be negative")
	}
	seen := map[string]bool{}
	var dup []string
	for _, app := range in.Apps {
		if seen[app.AppID] {
			dup = append(dup, app.AppID)
		}
		seen[app.AppID] = true
	}
	for _, id := range in.Keep {
		if seen[id] {
			dup = append(dup, id)
		}
		seen[id] = true
	}
	for _, id := range in.Deleted {
		if !reAppID.MatchString(id) {
			return bad("invalid deleted app id")
		}
		if seen[id] {
			return bad("deleted app also named elsewhere")
		}
		seen[id] = true
	}
	if len(dup) > 0 {
		slices.Sort(dup)
		return &Error{Code: CodeInvalidInput, Message: "appIds named more than once in apps and keep", IDs: slices.Compact(dup)}
	}
	return nil
}

// validateApp checks one app; nil means it can be rendered.
func validateApp(app App, lim Limits) *AppError {
	fail := func(field, format string, args ...any) *AppError {
		return &AppError{AppID: app.AppID, Code: CodeInvalidApp, Field: field, Message: fmt.Sprintf(format, args...)}
	}
	if !reAppID.MatchString(app.AppID) {
		return fail("appId", "must match ^d-[a-z0-9]{15}$")
	}
	if !deploymentIDOK(app.AppID, app.DeploymentID) {
		return fail("deploymentId", "must be <appId>-dep-<1 to 9 digits>")
	}
	if app.Release.PrivateKey != "" && app.platformHostname() == "" {
		return fail("hostnames", "custom builds require one platform hostname")
	}
	if route := app.PrivateRoute; route != nil {
		if len(route.PublicKey) != ed25519.PublicKeySize || len(app.Hostnames) != 0 {
			return fail("privateRoute", "requires an Ed25519 public key and no public hostnames")
		}
		if !strings.HasSuffix(route.Hostname, lim.AllowedHostSuffix) || len(route.Hostname) > 253 || !reHostname.MatchString(route.Hostname) {
			return fail("privateRoute.hostname", "requires an allowed hostname")
		}
	}
	if app.GenericBeta && (app.ManagedCrew || app.CrewOwnerEmail != "" || app.SignInEmailEnabled || app.HostS3 || app.ActionInbox || app.HookPort != 0 || len(app.Secrets) > 0 || len(app.Args) > 0 || len(app.Env) != 1 || app.Env["PORT"] != fmt.Sprint(app.HTTPPort)) {
		return fail("genericBeta", "generic apps accept only the selected HTTP port")
	}
	if (app.CrewOwnerEmail != "" || app.SignInEmailEnabled) && (!appspec.ValidSignInMailbox(app.CrewOwnerEmail) || strings.ToLower(app.CrewOwnerEmail) != app.CrewOwnerEmail) {
		return fail("crewOwnerEmail", "must be a canonical verified mailbox for a managed app")
	}
	if app.IdentityLogin != "" {
		if reason := appspec.CheckEnvValue("DROP_IDENTITY_LOGIN", app.IdentityLogin); reason != "" {
			return fail("identityLogin", "%s", reason)
		}
	}
	if app.DeferUntilRequest && (!lim.DeferUntilRequest || app.DesiredState != "on-request") {
		return fail("deferUntilRequest", "requires node support and an on-request app")
	}
	switch app.DesiredState {
	case "running", "stopped":
	case "on-request":
		if app.IdleTimeoutMs < minIdleMs || app.IdleTimeoutMs > maxIdleMs {
			return fail("idleTimeoutMs", "must be %d–%d for an on-request app", minIdleMs, maxIdleMs)
		}
	default:
		return fail("desiredState", "must be running, on-request or stopped")
	}
	if app.Volume.VolumeID != app.AppID+"-vol" {
		return fail("volume.volumeId", "must be <appId>-vol")
	}
	if s := app.Volume.SizeBytes; s%mib != 0 || s < minDiskMib*mib || s > maxDiskMib*mib {
		return fail("volume.sizeBytes", "must be whole MiB, %d–%d MiB", minDiskMib, maxDiskMib)
	}
	if req := app.Volume.LocalResize; req != nil {
		if !lim.LocalVolumeResize || !ValidResizeID(req.RequestID) || req.FromBytes == app.Volume.SizeBytes ||
			req.FromBytes%mib != 0 || req.FromBytes < minDiskMib*mib || req.FromBytes > maxDiskMib*mib {
			return fail("volume.localResize", "requires node support, a valid request ID and a different valid source size")
		}
	}
	if !reSHA256.MatchString(app.Release.SHA256) {
		return fail("release.sha256", "must be 64 lowercase hex")
	}
	if err := app.Release.ValidateObject(); err != nil {
		return fail("release.s3Key", "%s", err)
	}
	if app.Release.SizeBytes < 1 || app.Release.SizeBytes > maxReleaseBytes {
		return fail("release.sizeBytes", "must be 1–%d", maxReleaseBytes)
	}
	if !reExecutable.MatchString(app.ExecutableName) {
		return fail("executableName", "must match ^[a-z][a-z0-9-]{0,31}$")
	}
	if app.HTTPPort < minPort || app.HTTPPort > maxPort {
		return fail("httpPort", "must be %d–%d", minPort, maxPort)
	}
	if !appspec.ValidHookPort(app.HookPort, app.HTTPPort) {
		return fail("hookPort", "must be zero or a guest port different from httpPort")
	}
	if app.ManagedCrew && (app.CrewOwnerEmail == "" || app.platformHostname() == "") {
		return fail("managedCrew", "requires the verified owner and one platform hostname")
	}
	if app.ManagedCrew && !app.LocalOnly && (!crewBucket.MatchString(app.CrewReplicaBucket) || strings.Contains(app.CrewReplicaBucket, "..")) {
		return fail("crewReplicaBucket", "must be an S3 bucket name")
	}
	if app.ManagedCrew && !app.LocalOnly && !crewRegion.MatchString(app.AWSRegion) {
		return fail("awsRegion", "must be an AWS region name")
	}
	if !appspec.ValidReplicaSyncSeconds(app.ReplicaSyncSeconds) || (app.ReplicaSyncSeconds != 0 && !app.ManagedCrew) {
		return fail("replicaSyncSeconds", "must be zero, or %d–%d on a managed Crew app", appspec.MinReplicaSyncSeconds, appspec.MaxReplicaSyncSeconds)
	}
	if app.LocalOnly && (app.HostS3 || app.ProxyOnly) {
		return fail("localOnly", "local storage cannot enable host S3")
	}
	if app.HostS3 && !app.ManagedCrew {
		return fail("hostS3", "host S3 serves only a managed Crew app's replica bucket")
	}
	if field, reason := appspec.CheckArgs(app.Args); field != "" {
		return fail(field, "%s", reason)
	}
	r := app.Resources
	if r.VCPU < minVCPU || r.VCPU > maxVCPU || (lim.AllocatableVCPU > 0 && r.VCPU > lim.AllocatableVCPU) {
		return fail("resources.vcpu", "must be %d–%d and within the node's allocatable", minVCPU, maxVCPU)
	}
	if r.CPUQuarters != 0 && r.CPUWeight != 0 {
		return fail("resources.cpuWeight", "cannot be combined with cpuQuarters")
	}
	if q := r.CPUQuarters; q != 0 && (!lim.CPUQuarterQuota || q < 1 || q > r.VCPU*4 || q <= (r.VCPU-1)*4) {
		return fail("resources.cpuQuarters", "requires host quota support and a matching guest CPU count")
	}
	if w := r.CPUWeight; w != 0 && (!lim.CPUWeight || w < minCPUWeight || w > maxCPUWeight) {
		return fail("resources.cpuWeight", "requires host CPU weight support and a weight of %d–%d", minCPUWeight, maxCPUWeight)
	}
	if r.MemoryMib < minMemoryMib || r.MemoryMib > maxMemoryMib || (lim.AllocatableMemoryMib > 0 && r.MemoryMib > lim.AllocatableMemoryMib) {
		return fail("resources.memoryMib", "must be %d–%d and within the node's allocatable", minMemoryMib, maxMemoryMib)
	}
	if field, reason := appspec.CheckHealth(app.HealthCheck.Kind, app.HealthCheck.Path); field != "" {
		return fail("healthCheck."+field, "%s", reason)
	}
	if len(app.Hostnames) > maxHostnames {
		return fail("hostnames", "at most %d", maxHostnames)
	}
	hosts := map[string]bool{}
	customHost := ""
	platformDomain := strings.TrimPrefix(lim.AllowedHostSuffix, ".")
	for i, h := range app.Hostnames {
		field := fmt.Sprintf("hostnames[%d]", i)
		if len(h.Hostname) > 253 || !reHostname.MatchString(h.Hostname) {
			return fail(field, "not a lowercase hostname")
		}
		switch h.Kind {
		case "platform":
			if !strings.HasSuffix(h.Hostname, lim.AllowedHostSuffix) {
				return fail(field, "must end with %s", lim.AllowedHostSuffix)
			}
		case "custom":
			if h.Hostname == platformDomain || strings.HasSuffix(h.Hostname, lim.AllowedHostSuffix) {
				return fail(field, "custom hostname must not be under %s", platformDomain)
			}
			if customHost != "" {
				return fail(field, "at most one custom hostname is allowed")
			}
			customHost = h.Hostname
		default:
			return fail(field, "kind must be platform or custom")
		}
		if hosts[h.Hostname] {
			return fail(field, "duplicate hostname")
		}
		hosts[h.Hostname] = true
	}
	if app.CustomDomain != "" {
		if app.CustomDomain != customHost {
			return fail("customDomain", "must match the app's custom hostname")
		}
	}
	if app.AppManageURL != "" {
		if reason := appspec.CheckEnvValue("DROP_APP_MANAGE_URL", app.AppManageURL); reason != "" {
			return fail("appManageUrl", "%s", reason)
		}
	}
	if app.AppSupportURL != "" {
		if reason := appspec.CheckEnvValue("DROP_APP_SUPPORT_URL", app.AppSupportURL); reason != "" {
			return fail("appSupportUrl", "%s", reason)
		}
	}
	if app.WakeStream && app.GenericBeta {
		return fail("wakeStream", "generic apps do not support wake streams")
	}
	if app.WakeSecret != "" {
		if app.GenericBeta {
			return fail("wakeSecret", "generic apps do not support wake streams")
		}
		if reason := appspec.CheckEnvValue("DROP_WAKE_SECRET", app.WakeSecret); reason != "" {
			return fail("wakeSecret", "%s", reason)
		}
	}
	if len(app.Env)+len(app.Secrets) > maxEnvEntries {
		return fail("env", "at most %d entries with secrets", maxEnvEntries)
	}
	for _, name := range slices.Sorted(maps.Keys(app.Env)) {
		if e := checkEnvEntry(app, "env", name, app.Env[name]); e != nil {
			return e
		}
	}
	names := map[string]bool{}
	ssmApp := strings.TrimPrefix(app.AppID, "d-")
	for i, s := range app.Secrets {
		field := fmt.Sprintf("secrets[%d]", i)
		if e := checkEnvEntry(app, field, s.Name, s.Value); e != nil {
			return e
		}
		if _, clash := app.Env[s.Name]; clash || names[s.Name] {
			return fail(field, "%s is set twice", s.Name)
		}
		names[s.Name] = true
		if s.Parameter != lim.SSMPrefix+"/apps/"+ssmApp+"/"+s.Name {
			return fail(field+".parameter", "must be <ssmPrefix>/apps/<appId without d->/<name>")
		}
		if s.Version < 1 {
			return fail(field+".version", "must be at least 1")
		}
	}
	return nil
}

var crewBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
var crewRegion = appspec.AWSRegionPattern

func checkEnvEntry(app App, field, name, value string) *AppError {
	fail := func(msg string) *AppError {
		return &AppError{AppID: app.AppID, Code: CodeInvalidApp, Field: field, Message: msg}
	}
	if reason := appspec.CheckAppEnvName(name, app.ManagedCrew); reason != "" {
		return fail(reason)
	}
	if reason := appspec.CheckEnvValue(name, value); reason != "" {
		return fail(reason)
	}
	return nil
}

// ValidateObject requires a content-addressed object and rejects malformed
// encryption metadata before a node uses its store credentials.
func (r Release) ValidateObject() error {
	if r.PrivateKey == "" {
		if r.S3Key != "releases/"+r.SHA256 {
			return errors.New("release s3Key must be releases/<sha256>")
		}
		return nil
	}
	digest, ok := strings.CutPrefix(r.S3Key, "releases/")
	if !ok || !reSHA256.MatchString(digest) || !reSHA256.MatchString(r.PrivateKey) || digest == r.SHA256 {
		return errors.New("invalid encrypted release reference")
	}
	return nil
}
