package dropserver

import (
	"net/http"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"golang.org/x/time/rate"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/guestlogin"
)

// These handlers are installed only when an issuer is configured. The public
// origin's separate route policy also has to authorize a request.
func registerGuestIdentityRoutes(e *core.ServeEvent) {
	issuer := servicesOf(e.App).GuestIdentity
	if issuer == nil {
		return
	}
	e.Router.GET(guestlogin.DiscoveryPath, func(re *core.RequestEvent) error {
		issuer.ServeDiscovery(re.Response, re.Request)
		return nil
	})
	e.Router.GET(guestlogin.JWKSPath, func(re *core.RequestEvent) error {
		issuer.ServeJWKS(re.Response, re.Request)
		return nil
	})
	limit := rate.NewLimiter(30, 60)
	e.Router.POST(guestlogin.TokenPath, func(re *core.RequestEvent) error {
		if !limit.Allow() {
			re.Response.Header().Set("Cache-Control", "no-store")
			return re.JSON(http.StatusTooManyRequests, map[string]string{"error": "temporarily_unavailable"})
		}
		issuer.ServeToken(re.Response, re.Request)
		return nil
	})
}
