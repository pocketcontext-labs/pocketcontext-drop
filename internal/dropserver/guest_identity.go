package dropserver

import (
	"crypto/rsa"
	"errors"
	"net/http"
	"net/url"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/guestlogin"
)

// NewGuestIdentityIssuer uses the application record ID as the client ID.
// Authorization and redemption both verify that the configured callback still
// belongs to the intended workspace and that the subject still owns it.
func NewGuestIdentityIssuer(app core.App, origin, keyID string, key *rsa.PrivateKey, clients []guestlogin.Client) (*guestlogin.Issuer, error) {
	callbackHosts := make(map[string]string, len(clients))
	for _, client := range clients {
		if callback, err := url.Parse(client.RedirectURI); err == nil {
			callbackHosts[client.ID] = callback.Host
		}
	}
	return guestlogin.New(origin, keyID, key, clients, func(subject, clientID string) bool {
		account, err := app.FindRecordById("users", subject)
		if err != nil || !account.Verified() || account.GetBool("suspended") {
			return false
		}
		workspace, err := app.FindRecordById("apps", clientID)
		if err != nil || workspace.GetString("owner") != subject ||
			workspace.GetBool("archived") || workspace.GetBool("deleting") ||
			workspace.GetString("hostname") != callbackHosts[clientID] {
			return false
		}
		switch workspace.GetString("official_product") {
		case "crew", "atlas":
			return true
		default:
			return false
		}
	})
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

// applyGuestIdentityConfiguration updates only the official release's
// environment. The caller saves it with the associated deployment revision.
func applyGuestIdentityConfiguration(app core.App, workspace *core.Record) (bool, error) {
	const envName = "POCKETCONTEXT_IDENTITY_LOGIN"
	callback := "https://" + workspace.GetString("hostname") + "/"
	config, err := servicesOf(app).GuestIdentity.GuestConfiguration(workspace.Id, workspace.GetString("owner"), callback)
	if err != nil {
		return false, err
	}
	env := appEnv(workspace)
	if env[envName] == config {
		return false, nil
	}
	if config == "" {
		delete(env, envName)
	} else {
		env[envName] = config
	}
	workspace.Set("env", env)
	return true, nil
}
