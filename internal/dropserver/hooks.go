// Package dropserver is Drop's server-side product code: the hooks core calls
// at each point the server diverges, the account rules (accounts.go) and the
// operation framework behind POST /api/drop/op (ops.go), with its operations
// (ops_*.go): accounts and invites, apps, their secrets and releases, and the
// one-time release upload route (upload.go), nodes and placements
// (ops_nodes.go) and the agent routes (agent_routes.go, reports.go).
package dropserver

import (
	"context"
	"sync"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-core/appserver"
)

// Hooks returns the product code at each point the server diverges.
func Hooks() appserver.Hooks {
	var hostedDomain string
	return appserver.Hooks{
		PreRegister: func(app core.App, _ *appserver.Project, opts appserver.ServeOptions) error {
			hostedDomain = opts.HTTPSDomain
			rememberAccounts(app, opts)
			takeServices(app)
			return configureGuestIdentity(app, opts.HTTPSDomain)
		},
		Register: func(app core.App, ctx appserver.RegisterContext) error {
			// Litestream follows the private working database, not the project file.
			if err := bindReplica(app, ctx.LivePath); err != nil {
				return err
			}
			bindControlPlane(app, ctx.LivePath, hostedDomain)
			bindWake(app, ctx.LivePath, hostedDomain)
			bindRealtimeTopics(app)
			bindAccounts(app)
			bindBetaTerms(app)
			bindPlatformMail(app)
			app.OnServe().BindFunc(func(e *core.ServeEvent) error {
				if err := registerReaderIcons(e); err != nil {
					return err
				}
				registerLegalHeaders(e)
				registerWaitlist(e)
				registerOpRoutes(e)
				registerWakeRoute(e)
				registerUploadRoute(e)
				registerAgentRoutes(e)
				registerBackupRoutes(e)
				registerGuestIdentityRoutes(e)
				registerBillingRoutes(e)
				return e.Next()
			})
			return nil
		},
		// After core has checked or created the owner.
		// Platform credentials replace core's environment SMTP settings
		// in memory when stored (platform_credentials.go).
		OnServeStart: func(e *core.ServeEvent, _ *appserver.Project) error {
			// Probe jobs of a previous process have no waiting request.
			keys, err := clearProbeJobs(e.App)
			if err != nil {
				return err
			}
			go purgeProbeObjects(e.App, keys)
			if err := ensureOwnerAdmin(e.App); err != nil {
				return err
			}
			startPlatformCredentials(e.App)
			return reconcileGuestIdentity(e.App)
		},
		Background: func(ctx context.Context, app core.App) {
			var workers sync.WaitGroup
			workers.Go(func() { runBackupMaintenance(ctx, app) })
			workers.Go(func() { runCustomDomainMaintenance(ctx, app) })
			workers.Go(func() { runScheduleMaintenance(ctx, app) })
			workers.Go(func() { runAppCleanup(ctx, app) })
			workers.Go(func() { runSecretCleanup(ctx, app) })
			workers.Go(func() { runUploadLinkPruning(ctx, app) })
			workers.Go(func() { runWaitlistMail(ctx, app) })
			workers.Go(func() { runSupportMail(ctx, app) })
			workers.Go(func() { runIncidentMonitor(ctx, app) })
			workers.Go(func() { runUsageCollector(ctx, app) })
			workers.Go(func() { runDNSSync(ctx, app) })
			workers.Go(func() { runPlatformCredentialRetry(ctx, app) })
			workers.Go(func() { runMoveTimeouts(ctx, app) })
			workers.Go(func() { runCreditExpiry(ctx, app) })
			workers.Go(func() { runPolarReconcile(ctx, app) })
			runOpKeyPruning(ctx, app)
			workers.Wait()
		},
		// --hosted-restore: core rotates the accounts' token keys; Drop adds
		// the nodes' (restore.go).
		OnHostedRestore: invalidateHostedRestore,
		AllowSignIn:     AllowSignIn,
	}
}
