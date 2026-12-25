package dropserver

import (
	"context"
	"net/http"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/replica"
)

// The durability barrier (Services.Replica, docs/hosting.md "Durability
// barrier"). Litestream replicates the control-plane database a few seconds
// behind, so a restore after a host loss can miss the newest commits. Where a
// commit leads to something outside the database that a restore cannot take
// back (an SSM delete, an S3 purge, an email, a desired document or backup job
// a node acts on, a credential or confirmation a person acts on), the server
// calls awaitReplica after the commit and before that effect. It never runs
// inside a transaction, so other writes go on while it waits, and concurrent
// callers share one Litestream sync request. Without DROP_REPLICA_SOCKET there
// is no barrier and awaitReplica returns at once.
//
// On failure the effect is skipped and the caller answers a retriable 503
// replica_unavailable; queued effects (secret and app deletions, mail, backup
// purges, DNS) run again on their worker's next round, which waits first.

// awaitReplica waits until the control-plane replica holds every commit made
// before the call. what names the call site in the log (metadata only).
func awaitReplica(ctx context.Context, app core.App, what string) error {
	b := servicesOf(app).Replica
	if b == nil {
		return nil
	}
	started := time.Now()
	err := b.Wait(ctx)
	took := time.Since(started)
	recordReplicaSync(app, took, err)
	if err != nil {
		app.Logger().Warn("Drop replica barrier failed", "what", what, "ms", took.Milliseconds(), "error", err.Error())
		reportWorkerOutcome(app, "replica_barrier_failed", "replica_barrier_failed",
			"Control-plane Litestream durability barrier failed", 2, 2, err,
			map[string]any{"what": what, "ms": took.Milliseconds()})
		return replicaUnavailable()
	}
	reportWorkerOutcome(app, "replica_barrier_failed", "replica_barrier_failed", "", 2, 2, nil, nil)
	if took > slowOperation {
		app.Logger().Warn("Drop slow replica barrier", "what", what, "ms", took.Milliseconds())
	}
	return nil
}

// AnswerAfterReplica makes the operation answer only once the replica holds
// its commit; on failure the caller gets 503 replica_unavailable and the
// operation's after-commit effects are skipped (and stay queued).
func (c *Ctx) AnswerAfterReplica() { c.answerAfterReplica = true }

func replicaUnavailable() *dropapi.Error {
	return &dropapi.Error{Status: http.StatusServiceUnavailable, Code: dropapi.CodeReplicaUnavailable,
		Message: "Drop saved the change but could not confirm its backup in time. Retry in a moment."}
}

// bindReplica hands the barrier core's private working database, the path
// Litestream follows (Hooks.Register).
func bindReplica(app core.App, livePath string) error {
	if b, ok := servicesOf(app).Replica.(*replica.Socket); ok {
		return b.BindPath(livePath)
	}
	return nil
}
