package dropserver

import (
	"crypto/rsa"
	"errors"
	"net/http"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/guestlogin"
)

const (
	featureIdentityLogin       = "identity_login_v1"
	guestIdentityCanonicalEnv  = "DROP_IDENTITY_LOGIN"
	guestIdentityEnvName       = "POCKETCONTEXT_IDENTITY_LOGIN"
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
		if workspace.GetBool("developer_private") && !isDeveloper(account) {
			return false
		}
		callback := guestIdentityCallback(app, workspace)
		if callback == "" {
			return false
		}
		if callback == redirectURI {
			return true
		}
		if customHost := activeCustomDomainForApp(app, workspace.Id); customHost != "" && redirectURI == "https://"+customHost+"/" {
			return true
		}
		return false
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
	return ""
}

func init() {
	register("identity.authorize", authorizeGuestIdentity)
}

func authorizeGuestIdentity(c *Ctx, input *dropapi.IdentityAuthorizeInput) (any, error) {
	issuer := servicesOf(c.App).GuestIdentity
	if issuer == nil {
		return nil, NotFound("App sign-in")
	}
	code, err := issuer.Issue(guestlogin.Request{
		ClientID: input.ClientID, RedirectURI: input.RedirectURI, Challenge: input.Challenge, Nonce: input.Nonce,
	}, c.Auth.Id)
	if errors.Is(err, guestlogin.ErrInvalidRequest) {
		return nil, NotFound("App sign-in")
	}
	if err != nil {
		return nil, &dropapi.Error{
			Status: http.StatusServiceUnavailable, Code: "identity_unavailable",
			Message: "App sign-in is temporarily unavailable.",
		}
	}
	c.Event(Event{App: input.ClientID})
	return map[string]string{"code": code}, nil
}

// applyGuestIdentityForManifest updates an app's managed identity environment
// strictly from its verified release manifest's identity_login_v1 declaration.
func applyGuestIdentityForManifest(app core.App, workspace *core.Record, manifest *dropapi.AppManifest) (bool, error) {
	if manifest == nil {
		manifest = appManifestForIdentity(app, workspace)
	}
	issuer := servicesOf(app).GuestIdentity
	if manifest != nil && manifestRequiresGuestIdentity(*manifest) && issuer == nil {
		return false, ServiceUnavailable("identity_unavailable", "This release requires Drop sign-in, which is not enabled on this Drop server.")
	}
	var config string
	if issuer != nil && manifest != nil && manifestDeclaresGuestIdentity(*manifest) && managedAppCallback(app, workspace) != "" {
		var err error
		config, err = issuer.GuestConfiguration(workspace.GetString("owner"), workspace.Id)
		if err != nil {
			return false, err
		}
	}
	env := appEnv(workspace)
	dropEnvOnly := manifest != nil && manifest.EnvContract == "drop/v2"
	wantCanonical := config
	wantLegacy := config
	if dropEnvOnly {
		wantLegacy = ""
	}
	if env[guestIdentityCanonicalEnv] == wantCanonical && env[guestIdentityEnvName] == wantLegacy {
		return false, nil
	}
	if wantCanonical == "" {
		delete(env, guestIdentityCanonicalEnv)
	} else {
		env[guestIdentityCanonicalEnv] = wantCanonical
	}
	if wantLegacy == "" {
		delete(env, guestIdentityEnvName)
	} else {
		env[guestIdentityEnvName] = wantLegacy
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
			update, err := applyGuestIdentityForManifest(tx, record, m)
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
