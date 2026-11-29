package dropserver

import (
	"context"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Fenced moves (docs/hosting.md#moves). An app runs on exactly one node: a
// move is two-phase and decided here, in the control plane; the nodes only
// apply their desired documents and report.
//
//  1. placement.set on an app placed elsewhere starts a move: placements.node
//     stays the source, moving_to names the target, move_seq goes up by one
//     (never reused) and move_deadline is now + MoveTimeout. The source's
//     desired entry turns stopped with Handoff = move_seq; the target gets
//     nothing for the app (desired.go), and its room is reserved
//     (nodeMemoryRoom).
//  2. The source's agent stops the VM, cuts its S3 access and reports a
//     Fence with that seq (reports.go). A fence for the current move_seq
//     with hook outcome ok or none, before the deadline and while the target
//     is still active, commits: node = target, generation + 1, the move
//     fields cleared, other nodes' reports dropped, a placement.moved event
//     (actor_node the source). Desired seqs and DNS follow in the same
//     transaction and right after it.
//  3. Anything else aborts: a matching fence with another outcome (error,
//     timeout, unreachable: the newest writes may exist only on the source's
//     disk), a fence after the deadline, an inactive target, or no fence by
//     the deadline (runMoveTimeouts). The app stays on the source, whose
//     entry returns to its normal desired state; a placement.move_aborted
//     event records why. move_seq is kept, so a late fence never matches.
//
// Fences with another seq, from another node, or for a placement that is
// not moving are ignored.

// MoveTimeout is how long a move waits for the source's fence.
const MoveTimeout = dropapi.MoveTimeoutSeconds * time.Second

// moveTick is how often runMoveTimeouts looks for expired moves.
const moveTick = 5 * time.Second

// Abort reasons besides hook_<outcome>.
const (
	moveAbortTimeout           = "timeout"
	moveAbortTargetUnavailable = "target_unavailable"
)

func moving(p *core.Record) bool {
	return p != nil && p.GetString("moving_to") != ""
}

func moveInProgress() error {
	return Conflict(dropapi.CodeMoveInProgress, "This app is moving to another node. Wait for the move to complete or abort (at most two minutes).")
}

// startMove turns placement p into a move to target.
func startMove(app core.App, p, target *core.Record, now time.Time) error {
	p.Set("moving_to", target.Id)
	p.Set("move_seq", p.GetInt("move_seq")+1)
	p.Set("move_deadline", now.Add(MoveTimeout).UTC())
	return app.Save(p)
}

// moveOutcome is what one fence did.
type moveOutcome struct {
	changed, committed bool
	nodes              []string // the nodes whose desired documents changed
}

// applyFence handles a fence that nodeID reported for app a, placed by p.
// Without apply it only tells whether the fence would change anything.
func applyFence(app core.App, nodeID string, a, p *core.Record, f *dropapi.Fence, now time.Time, apply bool) (moveOutcome, error) {
	out := moveOutcome{}
	if f == nil || !moving(p) || p.GetString("node") != nodeID || int64(p.GetInt("move_seq")) != f.Seq {
		return out, nil
	}
	out.changed = true
	if !apply {
		return out, nil
	}
	from, to := p.GetString("node"), p.GetString("moving_to")
	out.nodes = []string{from, to}
	reason := ""
	switch {
	case !now.Before(p.GetDateTime("move_deadline").Time()):
		reason = moveAbortTimeout
	case f.HookOutcome != "ok" && f.HookOutcome != dropapi.FenceNoVM:
		reason = "hook_" + f.HookOutcome
	}
	if reason == "" {
		target, err := app.FindRecordById(dropapi.NodeCollection, to)
		if err != nil || target.GetString("state") != dropapi.NodeActive {
			reason = moveAbortTargetUnavailable
		}
	}
	if reason != "" {
		return out, abortMove(app, p, reason, nodeID)
	}
	p.Set("node", to)
	p.Set("generation", p.GetInt("generation")+1)
	clearMove(p)
	if err := app.Save(p); err != nil {
		return out, err
	}
	if err := dropReportsElsewhere(app, a.Id, to); err != nil {
		return out, err
	}
	out.committed = true
	return out, WriteEvent(app, EventRecord{ActorNode: nodeID, App: a.Id, Action: "placement.moved", Detail: map[string]any{
		"from": from, "to": to, "move_seq": p.GetInt("move_seq"), "generation": p.GetInt("generation"), "hook_outcome": f.HookOutcome,
	}})
}

func clearMove(p *core.Record) {
	p.Set("moving_to", "")
	p.Set("move_deadline", "")
}

// abortMove ends p's move without moving the app; actorNode is the node
// whose fence decided it (empty for a timeout).
func abortMove(app core.App, p *core.Record, reason, actorNode string) error {
	to := p.GetString("moving_to")
	clearMove(p)
	if err := app.Save(p); err != nil {
		return err
	}
	return WriteEvent(app, EventRecord{ActorNode: actorNode, App: p.GetString("app"), Action: "placement.move_aborted", Detail: map[string]any{
		"node": p.GetString("node"), "to": to, "move_seq": p.GetInt("move_seq"), "reason": reason,
	}})
}

// abortExpiredMoves aborts every move whose deadline passed, each in its own
// transaction with the desired seqs of its two nodes, and returns how many
// it aborted.
func abortExpiredMoves(app core.App, now time.Time) (int, error) {
	cutoff, err := types.ParseDateTime(now.UTC())
	if err != nil {
		return 0, err
	}
	var ids []string
	if err := app.DB().NewQuery("SELECT id FROM placements WHERE moving_to != '' AND move_deadline != '' AND move_deadline <= {:now}").
		Bind(dbx.Params{"now": cutoff.String()}).Column(&ids); err != nil {
		return 0, err
	}
	aborted := 0
	for _, id := range ids {
		err := app.RunInTransaction(func(tx core.App) error {
			p, err := tx.FindRecordById("placements", id)
			if err != nil || !moving(p) || now.Before(p.GetDateTime("move_deadline").Time()) {
				return nil // committed, cleared or aborted meanwhile
			}
			from, to := p.GetString("node"), p.GetString("moving_to")
			if err := abortMove(tx, p, moveAbortTimeout, ""); err != nil {
				return err
			}
			aborted++
			return syncDesiredSeqs(tx, from, to)
		})
		if err != nil {
			return aborted, err
		}
	}
	return aborted, nil
}

// runMoveTimeouts aborts expired moves every moveTick.
func runMoveTimeouts(ctx context.Context, app core.App) {
	ticker := time.NewTicker(moveTick)
	defer ticker.Stop()
	state := agentStateOf(app)
	for {
		// While the resume barrier is closed a node may still prove that a
		// restored move committed (resume.go): no move times out yet.
		if state.resumeOpen(app) {
			if _, err := abortExpiredMoves(app, state.clock()); err != nil && ctx.Err() == nil {
				app.Logger().Error("Drop move timeout check failed", "error", err.Error())
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
