package dropserver

import (
	"crypto/rsa"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/guestlogin"
)

const (
	featureIdentityLogin = "identity_login_v1"
	guestIdentityEnvName = "POCKETCONTEXT_IDENTITY_LOGIN"
)

func manifestDeclaresGuestIdentity(m dropapi.AppManifest) bool {
	return slices.Contains(m.Requires, featureIdentityLogin) || slices.Contains(m.Optional, featureIdentityLogin)
}

func manifestRequiresGuestIdentity(m dropapi.AppManifest) bool {
	return slices.Contains(m.Requires, featureIdentityLogin)
}

func appManifestForIdentity(app core.App, workspace *core.Record) *dropapi.AppManifest {
	m, _, err := appRuntimeManifest(app, workspace)
	if err != nil || m.Schema == "" {
		return nil
	}
	return &m
}

// NewGuestIdentityIssuer uses the application record ID as the client ID.
func NewGuestIdentityIssuer(app core.App, origin, keyID string, key *rsa.PrivateKey) (*guestlogin.Issuer, error) {
	return guestlogin.New(origin, keyID, key, func(subject, clientID, redirectURI string) bool {
		account, err := app.FindRecordById("users", subject)
		if err != nil || !account.Verified() || account.GetBool("suspended") {
			return false
		}
		workspace, err := app.FindRecordById("apps", clientID)
		if err != nil || workspace.GetString("owner") != subject {
			return false
		}
		callback := guestIdentityCallback(app, workspace)
		return callback != "" && callback == redirectURI
	})
}

func managedAppCallback(app core.App, workspace *core.Record) string {
	if workspace.GetBool("archived") || workspace.GetBool("deleting") {
		return ""
	}
	host, domain := workspace.GetString("hostname"), servicesOf(app).AppDomain
	label, ok := strings.CutSuffix(host, "."+domain)
	if !ok || !ValidAppDomain(domain) || !slugPattern.MatchString(label) {
		return ""
	}
	return "https://" + host + "/"
}

func guestIdentityCallback(app core.App, workspace *core.Record) string {
	callback := managedAppCallback(app, workspace)
	if callback == "" {
		return ""
	}
	if m := appManifestForIdentity(app, workspace); m != nil && manifestDeclaresGuestIdentity(*m) {
		return callback
	}
	// Legacy fallback for pre-manifest Crew and Atlas releases.
	switch workspace.GetString("official_product") {
	case "crew", "atlas":
		if !workspace.GetBool("sign_in_email_enabled") {
			return ""
		}
		return callback
	default:
		return ""
	}
}

// Earlier Crew and Atlas guest binaries predate the identity_login_v1 manifest
// capability. Keep version matching only as a fallback for those releases.
func supportsGuestIdentity(product, version string) bool {
	switch product {
	case "crew":
		return meetsGuestIdentityVersion(version, 0, 45, 4, 9)
	case "atlas":
		return meetsGuestIdentityVersion(version, 0, 25, 0, 3)
	default:
		return false
	}
}

func meetsGuestIdentityVersion(version string, minMajor, minMinor, minPatch, minDrop int) bool {
	core, suffix, ok := splitSemverCore(version)
	if !ok {
		return false
	}
	if core[0] != minMajor {
		return core[0] > minMajor
	}
	if core[1] != minMinor {
		return core[1] > minMinor
	}
	if core[2] != minPatch {
		return core[2] > minPatch
	}
	number, ok := strings.CutPrefix(suffix, "-drop.")
	if !ok {
		return false
	}
	n, err := strconv.Atoi(number)
	return err == nil && n >= minDrop
}

func splitSemverCore(version string) ([3]int, string, bool) {
	var out [3]int
	corePart, suffix := version, ""
	if i := strings.IndexAny(version, "-+"); i >= 0 {
		corePart, suffix = version[:i], version[i:]
	}
	parts := strings.Split(corePart, ".")
	if len(parts) != 3 {
		return out, "", false
	}
	for i, part := range parts {
		if part == "" {
			return out, "", false
		}
		for j := 0; j < len(part); j++ {
			if part[j] < '0' || part[j] > '9' {
				return out, "", false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return out, "", false
		}
		out[i] = n
	}
	return out, suffix, true
}

func init() {
	register("identity.authorize", authorizeGuestIdentity)
}

func authorizeGuestIdentity(c *Ctx, input *dropapi.IdentityAuthorizeInput) (any, error) {
	issuer := servicesOf(c.App).GuestIdentity
	if issuer == nil {
		return nil, NotFound("Workspace sign-in")
	}
	code, err := issuer.Issue(guestlogin.Request{
		ClientID: input.ClientID, RedirectURI: input.RedirectURI, Challenge: input.Challenge, Nonce: input.Nonce,
	}, c.Auth.Id)
	if errors.Is(err, guestlogin.ErrInvalidRequest) {
		return nil, NotFound("Workspace sign-in")
	}
	if err != nil {
		return nil, &dropapi.Error{
			Status: http.StatusServiceUnavailable, Code: "identity_unavailable",
			Message: "Workspace sign-in is temporarily unavailable.",
		}
	}
	c.Event(Event{App: input.ClientID})
	return map[string]string{"code": code}, nil
}

// applyGuestIdentityConfiguration updates an app's managed identity environment
// using its verified release manifest (or legacy Crew/Atlas fallback).
func applyGuestIdentityConfiguration(app core.App, workspace *core.Record, version string) (bool, error) {
	return applyGuestIdentityForManifest(app, workspace, nil, version)
}

func applyGuestIdentityForManifest(app core.App, workspace *core.Record, manifest *dropapi.AppManifest, version string) (bool, error) {
	if manifest == nil {
		manifest = appManifestForIdentity(app, workspace)
	}
	issuer := servicesOf(app).GuestIdentity
	if manifest != nil && manifestRequiresGuestIdentity(*manifest) && issuer == nil {
		return false, Conflict("identity_unavailable", "This release requires Drop sign-in, which is not enabled on this Drop server.")
	}
	var config string
	if issuer != nil {
		var eligible bool
		if manifest != nil && manifestDeclaresGuestIdentity(*manifest) {
			eligible = managedAppCallback(app, workspace) != ""
		} else {
			eligible = supportsGuestIdentity(workspace.GetString("official_product"), version) && guestIdentityCallback(app, workspace) != ""
		}
		if eligible {
			var err error
			config, err = issuer.GuestConfiguration(workspace.GetString("owner"))
			if err != nil {
				return false, err
			}
		}
	}
	env := appEnv(workspace)
	if env[guestIdentityEnvName] == config {
		return false, nil
	}
	if config == "" {
		delete(env, guestIdentityEnvName)
	} else {
		env[guestIdentityEnvName] = config
	}
	workspace.Set("env", env)
	return true, nil
}

// reconcileGuestIdentity updates running compatible releases without changing
// their binary, volume, or placement. The node sees the revision atomically.
func reconcileGuestIdentity(app core.App) error {
	if servicesOf(app).GuestIdentity == nil {
		return nil
	}
	return app.RunInTransaction(func(tx core.App) error {
		apps, err := tx.FindRecordsByFilter("apps",
			`archived = false && deleting = false && ((official_target = official_installed && official_installed != '') || (developer_private = true && current_release != ''))`,
			"", 0, 0)
		if err != nil {
			return err
		}
		changed := false
		for _, record := range apps {
			placement, err := placementOf(tx, record.Id)
			if err != nil {
				return err
			}
			if placement == nil || placement.GetString("moving_to") != "" || pendingDiskRequest(record) || appHasPendingRestore(tx, record.Id) {
				continue
			}
			m := appManifestForIdentity(tx, record)
			update, err := applyGuestIdentityForManifest(tx, record, m, record.GetString("official_version"))
			if err != nil {
				return err
			}
			if !update {
				continue
			}
			if err := bumpDeployment(tx, record); err != nil {
				return err
			}
			if err := tx.Save(record); err != nil {
				return err
			}
			changed = true
		}
		if changed {
			return syncDesiredSeqs(tx)
		}
		return nil
	})
}
