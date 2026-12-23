package dropserver

import (
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Bump the contract when changes to the guest probe or validation require
// reinspection. Approval of the content digest is independent of the cache.
const betaProbeContract = 2
const maxAppManifest = 16 << 10

var digestPattern = regexp.MustCompile("^[0-9a-f]{64}$")
var versionPattern = regexp.MustCompile("^[0-9A-Za-z][0-9A-Za-z.+-]{0,79}$")

func init() {
	register("catalog.approve", catalogApprove)
	register("catalog.revoke", catalogRevoke)
}

func digestApproved(app core.App, digest string) error {
	if !digestPattern.MatchString(digest) {
		return Invalid("sha256", "Select a file with a lowercase SHA-256 digest.")
	}
	var approved int
	err := app.DB().NewQuery("SELECT approved FROM drop_beta_catalog WHERE digest={:digest}").Bind(dbx.Params{"digest": digest}).Row(&approved)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil && approved != 1 {
		return Conflict("unsupported_binary", "This release was revoked by the operator.")
	}
	return err
}

func catalogApprove(c *Ctx, in *dropapi.DigestInput) (any, error) {
	if !digestPattern.MatchString(in.SHA256) {
		return nil, Invalid("sha256", "Supply a lowercase SHA-256 digest.")
	}
	_, err := c.App.DB().NewQuery("INSERT INTO drop_beta_catalog(digest,approved) VALUES ({:d},1) ON CONFLICT(digest) DO UPDATE SET approved=1").Bind(dbx.Params{"d": in.SHA256}).Execute()
	c.Event(Event{Detail: map[string]any{"sha256": in.SHA256}})
	return map[string]any{"approved": true}, err
}

func catalogRevoke(c *Ctx, in *dropapi.DigestInput) (any, error) {
	if err := digestApproved(c.App, in.SHA256); err != nil {
		return nil, err
	}
	p := dbx.Params{"d": in.SHA256}
	if _, err := c.App.DB().NewQuery("INSERT INTO drop_beta_catalog(digest,approved) VALUES ({:d},0) ON CONFLICT(digest) DO UPDATE SET approved=0").Bind(p).Execute(); err != nil {
		return nil, err
	}
	// Fence unfinished probes even if this digest is subsequently reapproved.
	if _, err := c.App.DB().NewQuery("DELETE FROM drop_beta_probes WHERE digest={:d} AND state='running'").Bind(p).Execute(); err != nil {
		return nil, err
	}
	apps, err := c.App.FindRecordsByFilter("apps", "beta_digest = {:d} && desired_state != 'stopped'", "", 0, 0, p)
	if err != nil {
		return nil, err
	}
	for _, a := range apps {
		if err := stopApp(c.App, a); err != nil {
			return nil, err
		}
	}
	c.Event(Event{Detail: map[string]any{"sha256": in.SHA256, "stopped": len(apps)}})
	return map[string]any{"approved": false}, nil
}

type manifestProbe struct {
	State    string `db:"state"`
	Attempt  string `db:"attempt"`
	Expires  int64  `db:"expires_at"`
	Manifest string `db:"manifest"`
}

func getManifestProbe(app core.App, digest string) (manifestProbe, error) {
	var probe manifestProbe
	err := app.DB().NewQuery("SELECT state,attempt,expires_at,manifest FROM drop_beta_probes WHERE digest={:d} AND contract={:v}").Bind(dbx.Params{"d": digest, "v": betaProbeContract}).One(&probe)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return probe, err
}

const (
	featureWakeStream  = "wake_stream_v1"
	featureActionInbox = "action_inbox_v1"
)

func manifestSupportsWakeStream(m dropapi.AppManifest) bool {
	return slices.Contains(m.Requires, featureWakeStream) || slices.Contains(m.Optional, featureWakeStream)
}

func manifestSupportsActionInbox(m dropapi.AppManifest) bool {
	return slices.Contains(m.Requires, featureActionInbox) || slices.Contains(m.Optional, featureActionInbox)
}

func parseAppManifest(raw []byte) (dropapi.AppManifest, error) {
	var m dropapi.AppManifest
	if len(raw) > maxAppManifest || decodeStrict(raw, &m) != nil || m.Schema != "drop.manifest/v1" || !slugPattern.MatchString(m.App) || !versionPattern.MatchString(m.Version) ||
		m.HTTPPort < appspec.MinPort || m.HTTPPort > appspec.MaxPort || !appspec.ValidHookPort(m.HookPort, m.HTTPPort) || m.Health != "tcp" || m.Minimum.MemoryMiB < 1 || m.Minimum.CPUQuarters < 1 || m.Minimum.DiskMiB < 1 {
		return m, Invalid("manifest", "The manifest is incompatible with this Drop runtime.")
	}
	slices.Sort(m.Hooks)
	if (m.HookPort == 0 && len(m.Hooks) != 0) || (m.HookPort != 0 && !slices.Equal(m.Hooks, []string{"resume", "suspend", "terminate"})) {
		return m, Invalid("manifest", "The lifecycle hooks must match the hook listener.")
	}
	seen := make(map[string]bool)
	for _, feature := range slices.Concat(m.Requires, m.Optional) {
		if seen[feature] || !slices.Contains([]string{"persistent_volume", "s3_replica", "sign_in_email", "verified_owner_email", "platform_backup_v1", "cron_webhook_v1", featureIdentityLogin, featureCustomDomain, featureWakeStream, featureActionInbox}, feature) {
			return m, Invalid("manifest", "Unsupported or duplicate runtime feature.")
		}
		seen[feature] = true
	}
	if len(m.DisplayName) > 80 || len(m.Summary) > 200 || strings.ContainsAny(m.DisplayName+m.Summary, "\x00\r\n") {
		return m, Invalid("manifest", "Invalid manifest display metadata.")
	}
	for _, p := range []string{m.ReadinessPath, m.IdentityLoginPath} {
		if p != "" && (!strings.HasPrefix(p, "/") || len(p) > 128 || strings.ContainsAny(p, " \t\r\n?#\\") || strings.Contains(p, "..")) {
			return m, Invalid("manifest", "Invalid manifest HTTP path.")
		}
	}
	if m.EnvContract != "" && m.EnvContract != "drop/v1" && m.EnvContract != "drop/v2" {
		return m, Invalid("manifest", "Unsupported env_contract value.")
	}
	return m, nil
}

// appRuntimeManifest returns the verified drop.manifest/v1 and release digest
// for an official or private developer app.
func appRuntimeManifest(app core.App, a *core.Record) (dropapi.AppManifest, string, error) {
	if target := a.GetString("official_target"); target != "" {
		m, err := approvedManifest(app, target)
		return m, target, err
	}
	relID := a.GetString("current_release")
	if relID == "" {
		return dropapi.AppManifest{}, "", Conflict("no_release", "Deploy a release first.")
	}
	rel, err := app.FindRecordById("releases", relID)
	if err != nil {
		return dropapi.AppManifest{}, "", err
	}
	raw := rel.GetString("private_manifest")
	if raw == "" {
		return dropapi.AppManifest{}, "", Conflict("manifest_missing", "This release has no verified Drop manifest.")
	}
	m, err := parseAppManifest([]byte(raw))
	return m, rel.GetString("sha256"), err
}

func approvedManifest(app core.App, digest string) (dropapi.AppManifest, error) {
	var m dropapi.AppManifest
	if err := digestApproved(app, digest); err != nil {
		return m, err
	}
	p, err := getManifestProbe(app, digest)
	if err != nil {
		return m, err
	}
	switch p.State {
	case "valid":
		return parseAppManifest([]byte(p.Manifest))
	case "invalid":
		return m, Invalid("manifest", "This release failed manifest inspection.")
	default:
		return m, Conflict("probe_pending", "This release is being prepared. Try again later.")
	}
}
