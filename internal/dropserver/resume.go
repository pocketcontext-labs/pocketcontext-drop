package dropserver

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Resume after failover (docs/hosting.md#resume-after-failover).
//
// Litestream replicates the control-plane database asynchronously, so a
// database restored after a host loss may lack its last seconds of committed
// transactions while the nodes keep acting on them. An ordinary restart is
// treated the same way: the nodes are the second source of truth, and every
// start of the server reconciles with them before it hands out a desired
// document.
//
//   - The resume barrier. At start the server notes the nodes that may have
//     pulled a document recently: every node that is not disabled and whose
//     stored heartbeat is at most resumeOnlineWindow older than the newest
//     one. Until each of them has reported (or was disabled), the desired
//     route answers 503 desired_unavailable (the agent keeps what runs), and
//     moves do not time out. Then every node's desired_seq goes up once, so
//     each agent pulls at once, and the barrier stays open until the process
//     ends.
//   - desired_seq never goes back: a report whose desiredSeq is above the
//     node's, or equal with another desiredHash, sets the node's desired_seq
//     above it (reconcileReport).
//   - Deployment floors: a node that reports holding a deployment number
//     above the app's raises the app's floor (drop_deployment_floors), and
//     bumpDeployment goes above it. A number issued while the barrier was
//     closed is re-issued above any number a node reports when it opens.
//   - Holdings: an app a node reports Live although the database does not
//     place it there is a holding (drop_node_holdings). While another enabled
//     node holds an app, its placed node receives it stopped (desired.go), so
//     the server never starts a second writer.
//   - Adoption: a node whose report is ahead of the database (it applied a
//     desired document the database does not know) while the barrier is
//     closed, and that runs an app the database places elsewhere, proves that
//     a move committed in the lost transactions. If the node may hold the app
//     (its placement history names it) and the placed node has not reported
//     it running, the placement follows the node (placement.adopted), instead
//     of aborting the move and starting the app on its source again.
//
// Only a node the app's placement history names, or a node ahead of the
// database while the barrier is closed, can take a holding or raise a floor
// (a holding then lasts while the node reports the app live): a node cannot
// stop or renumber another tenant's apps it never ran.

// resumeOnlineWindow bounds how long before the newest stored heartbeat a
// node must have reported for the barrier to wait for it.
const resumeOnlineWindow = time.Hour

// maxDeploymentLead bounds how far above an app's number a node's report can
// raise its floor (a lost window holds a handful of deployments).
const maxDeploymentLead = 1000

// maxDesiredSeqLead bounds how far ahead of the database a node's report can
// advance its own desired_seq on resume (prevents a compromised node from
// exhausting desired_seq).
const maxDesiredSeqLead = 1000

// foreignHoldingTTL bounds how long a resume-only holding from a node not in
// the app's placement history can survive after the resume barrier opens.
const foreignHoldingTTL = 2 * time.Minute

type resumeState struct {
	mu            sync.Mutex
	ready         bool
	open          bool
	opening       bool
	openedAt      time.Time
	expected      map[string]bool
	reported      map[string]bool
	aheadAccepted map[string]bool
	// live: per node, the app ids its reports since start said Live.
	live map[string]map[string]bool
	// bumped: apps whose deployment number went up while the barrier was
	// closed.
	bumped map[string]bool
}

// resumeStart notes the nodes the barrier waits for, once per process. An
// empty set opens the barrier at once.
func (s *agentState) resumeStart(app core.App) {
	r := &s.resume
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ready {
		return
	}
	nodes, err := app.FindAllRecords(dropapi.NodeCollection)
	if err != nil {
		app.Logger().Error("Drop resume: cannot read the nodes; retrying", "error", err.Error())
		return
	}
	var newest time.Time
	for _, n := range nodes {
		if t := n.GetDateTime("last_heartbeat").Time(); t.After(newest) {
			newest = t
		}
	}
	r.expected, r.reported, r.aheadAccepted, r.live, r.bumped = map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]map[string]bool{}, map[string]bool{}
	var names []string
	for _, n := range nodes {
		t := n.GetDateTime("last_heartbeat").Time()
		if n.GetString("state") == dropapi.NodeDisabled || t.IsZero() || t.Before(newest.Add(-resumeOnlineWindow)) {
			continue
		}
		r.expected[n.Id] = true
		names = append(names, n.GetString("name"))
	}
	r.ready = true
	r.open = len(r.expected) == 0
	if r.open {
		r.openedAt = s.clock()
	}
	if !r.open {
		slices.Sort(names)
		app.Logger().Info("Drop resume: waiting for every recent node to report before serving desired documents", "nodes", strings.Join(names, ","))
	}
}

// resumeOpen reports whether the barrier is open, trying to open it.
func (s *agentState) resumeOpen(app core.App) bool {
	s.resumeStart(app)
	s.resume.mu.Lock()
	open := s.resume.open
	s.resume.mu.Unlock()
	if !open {
		open = s.maybeOpenResume(app)
	}
	return open
}

func (s *agentState) resumeClosed() bool {
	s.resume.mu.Lock()
	defer s.resume.mu.Unlock()
	return s.resume.ready && !s.resume.open
}

func (s *agentState) resumeBumped(appID string) {
	s.resume.mu.Lock()
	defer s.resume.mu.Unlock()
	if !s.resume.open && s.resume.bumped != nil {
		s.resume.bumped[appID] = true
	}
}

func (s *agentState) resumeWasBumped(appID string) bool {
	s.resume.mu.Lock()
	defer s.resume.mu.Unlock()
	return s.resume.bumped[appID]
}

// resumeReported records a node's processed report and the apps it holds.
func (s *agentState) resumeReported(nodeID string, live map[string]bool) {
	s.resume.mu.Lock()
	defer s.resume.mu.Unlock()
	if s.resume.live == nil {
		return
	}
	s.resume.reported[nodeID] = true
	s.resume.live[nodeID] = live
}

func (s *agentState) resumeCanAcceptAhead(nodeID string) bool {
	s.resume.mu.Lock()
	defer s.resume.mu.Unlock()
	if s.resume.aheadAccepted == nil {
		return true
	}
	return !s.resume.aheadAccepted[nodeID]
}

func (s *agentState) resumeMarkAhead(nodeID string) {
	s.resume.mu.Lock()
	defer s.resume.mu.Unlock()
	if s.resume.aheadAccepted == nil {
		s.resume.aheadAccepted = map[string]bool{}
	}
	s.resume.aheadAccepted[nodeID] = true
}

func (s *agentState) resumeOpenedAt() time.Time {
	s.resume.mu.Lock()
	defer s.resume.mu.Unlock()
	return s.resume.openedAt
}

// resumeLive reports whether node said app runs in a report since start.
func (s *agentState) resumeLive(nodeID, nib string) bool {
	s.resume.mu.Lock()
	defer s.resume.mu.Unlock()
	return s.resume.live[nodeID][nib]
}

// maybeOpenResume opens the barrier when every expected node has reported
// or is no longer enabled: deployment numbers issued while it was closed go
// above the floors, and every node's desired_seq goes up once.
func (s *agentState) maybeOpenResume(app core.App) bool {
	r := &s.resume
	r.mu.Lock()
	if !r.ready || r.open || r.opening {
		open := r.open
		r.mu.Unlock()
		return open
	}
	var waiting []string
	for id := range r.expected {
		if !r.reported[id] {
			waiting = append(waiting, id)
		}
	}
	bumped := make([]string, 0, len(r.bumped))
	for id := range r.bumped {
		bumped = append(bumped, id)
	}
	r.opening = true
	r.mu.Unlock()
	done := false
	defer func() {
		r.mu.Lock()
		r.opening = false
		if done {
			r.open = true
			r.openedAt = s.clock()
		}
		r.mu.Unlock()
	}()
	for _, id := range waiting {
		node, err := app.FindRecordById(dropapi.NodeCollection, id)
		if err == nil && node.GetString("state") != dropapi.NodeDisabled {
			return false
		}
	}
	slices.Sort(bumped)
	err := app.RunInTransaction(func(tx core.App) error {
		for _, id := range bumped {
			a, err := tx.FindRecordById("apps", id)
			if err != nil {
				continue // deleted meanwhile
			}
			if deploymentFloor(tx, a.Id) >= a.GetInt("deployment_seq") {
				if err := bumpDeployment(tx, a); err != nil {
					return err
				}
				if err := tx.Save(a); err != nil {
					return err
				}
			}
		}
		nodes, err := tx.FindAllRecords(dropapi.NodeCollection)
		if err != nil {
			return err
		}
		for _, node := range nodes {
			if err := forceDesiredSeq(tx, node, 0); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		app.Logger().Error("Drop resume: opening failed; retrying", "error", err.Error())
		return false
	}
	done = true
	app.Logger().Info("Drop resume: every recent node reported; serving desired documents")
	return true
}

// forceDesiredSeq gives node a new desired_seq above both its own and above,
// with the hash of its current document.
func forceDesiredSeq(tx core.App, node *core.Record, above int64) error {
	seq := max(int64(node.GetInt("desired_seq")), above) + 1
	if seq > appspec.MaxDeploymentSeq {
		tx.Logger().Error("Drop desired_seq exhausted", "node", node.Id)
		return nil
	}
	d, err := buildDesired(tx, node)
	if err != nil && !isRenderRefusal(err) {
		return err
	}
	node.Set("desired_seq", seq)
	if err == nil {
		node.Set("desired_hash", d.ContentHash)
	}
	return tx.Save(node)
}

// resumeUnavailable answers the desired route while the barrier is closed.
func resumeUnavailable() *dropapi.Error {
	return &dropapi.Error{Status: http.StatusServiceUnavailable, Code: dropapi.CodeDesiredFailed,
		Message: "Drop is reconciling with its nodes after a restart. Keep what runs, send a report and retry."}
}

// deploymentFloor is the app's floor, 0 when none.
func deploymentFloor(app core.App, appID string) int {
	var floor int
	_ = app.DB().NewQuery("SELECT seq FROM drop_deployment_floors WHERE app={:app}").Bind(dbx.Params{"app": appID}).Row(&floor)
	return floor
}

// deploymentNumber is the n of <appId>-dep-<n>, 0 when id is not one.
func deploymentNumber(appID, id string) int {
	if !appspec.DeploymentIDOK(appID, id) {
		return 0
	}
	n, _ := strconv.Atoi(id[strings.LastIndex(id, "-")+1:])
	return n
}

// mayHold reports whether the app's placement history names node: it is or
// was its node or move target, or reported it (the nodes app.delete visits).
func mayHold(app core.App, appID, nodeID string) (bool, error) {
	var ok bool
	err := app.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM (
 SELECT node AS n FROM placements WHERE app={:app}
 UNION SELECT moving_to FROM placements WHERE app={:app}
 UNION SELECT node FROM node_reports WHERE app={:app}
 UNION SELECT json_extract(detail,'$.node') FROM events WHERE app={:app} AND action IN ('placement.set','placement.clear')
 UNION SELECT json_extract(detail,'$.previous_node') FROM events WHERE app={:app} AND action='placement.set'
 UNION SELECT json_extract(detail,'$.to') FROM events WHERE app={:app} AND action IN ('placement.moved','placement.adopted')) WHERE n = {:node})`).
		Bind(dbx.Params{"app": appID, "node": nodeID}).Row(&ok)
	return ok, err
}

// heldElsewhere returns the apps other enabled nodes hold although they are
// not placed there: nib app id -> true.
func heldElsewhere(app core.App, nodeID string) (map[string]bool, error) {
	var nibs []string
	err := app.DB().NewQuery(`SELECT DISTINCT h.nib FROM drop_node_holdings h JOIN nodes n ON n.id = h.node
 WHERE h.node != {:node} AND n.state != 'disabled'`).Bind(dbx.Params{"node": nodeID}).Column(&nibs)
	out := make(map[string]bool, len(nibs))
	for _, n := range nibs {
		out[n] = true
	}
	return out, err
}

// resumeOutcome is what reconcileReport did or would do.
type resumeOutcome struct {
	changed bool
	syncAll bool
	moved   bool
	// live: the app ids the report says run (for resumeReported).
	live map[string]bool
}

type holding struct{ nib, deployment string }

// reconcileReport compares a node's report with the database (see the top
// of this file). Without apply it only tells whether anything would change.
// It runs in the report's transaction before the app reports are ingested.
func reconcileReport(app core.App, state *agentState, node *core.Record, r *dropapi.Report, now time.Time, apply bool) (resumeOutcome, error) {
	out := resumeOutcome{live: map[string]bool{}}
	closed := state.resumeClosed()
	seq := int64(node.GetInt("desired_seq"))
	// ahead: the node applied a document the database does not know (a
	// higher seq within maxDesiredSeqLead, or the same seq with other content).
	// Each node may jump ahead at most once per server startup (or while the
	// resume barrier is closed), preventing desired_seq exhaustion and spam.
	rawAhead := (r.DesiredSeq > seq && r.DesiredSeq <= seq+maxDesiredSeqLead) ||
		(r.DesiredHash != "" && r.DesiredSeq == seq && seq > 0 && r.DesiredHash != node.GetString("desired_hash"))
	ahead := rawAhead && (closed || state.resumeCanAcceptAhead(node.Id))
	if ahead {
		out.changed = true
		if apply {
			fresh, err := app.FindRecordById(dropapi.NodeCollection, node.Id)
			if err != nil {
				return out, err
			}
			if err := forceDesiredSeq(app, fresh, r.DesiredSeq); err != nil {
				return out, err
			}
			state.resumeMarkAhead(node.Id)
			if err := WriteEvent(app, EventRecord{ActorNode: node.Id, Action: "node.desired_seq_resumed", Detail: map[string]any{
				"node": node.Id, "reported": r.DesiredSeq, "previous": seq, "desired_seq": fresh.GetInt("desired_seq"),
			}}); err != nil {
				return out, err
			}
		}
	}
	// An older agent sends no desiredHash: at the database's own seq it may
	// still have applied lost content, so it is trusted as ahead during resume.
	trusted := closed && (ahead || (r.DesiredHash == "" && r.DesiredSeq == seq))
	// When the durability barrier is active, committed placements are never
	// lost; only nodes in the app's placement history may take holdings.
	allowUntrackedResume := servicesOf(app).Replica == nil
	openedAt := state.resumeOpenedAt()
	foreignHoldExpired := !closed && !openedAt.IsZero() && now.Sub(openedAt) > foreignHoldingTTL
	var held, stored []holding
	rows := []struct {
		Nib        string `db:"nib"`
		Deployment string `db:"deployment"`
	}{}
	if err := app.DB().NewQuery("SELECT nib, deployment FROM drop_node_holdings WHERE node={:node} ORDER BY nib").Bind(dbx.Params{"node": node.Id}).All(&rows); err != nil {
		return out, err
	}
	holds := map[string]bool{}
	for _, row := range rows {
		stored = append(stored, holding{row.Nib, row.Deployment})
		holds[row.Nib] = true
	}
	for _, rep := range r.Apps {
		live := rep.IsLive()
		if live {
			out.live[rep.AppID] = true
		}
		a, err := app.FindFirstRecordByData("apps", "nib_app_id", rep.AppID)
		if err != nil {
			continue // not a Drop app (any more)
		}
		number := max(deploymentNumber(rep.AppID, rep.DeploymentID), deploymentNumber(rep.AppID, rep.HeldDeploymentID))
		current := a.GetInt("deployment_seq")
		raise := number > 0 && number <= current+maxDeploymentLead && number > deploymentFloor(app, a.Id) &&
			(number > current || (number == current && closed && state.resumeWasBumped(a.Id)))
		if !live && !raise {
			continue // nothing to learn: the common case of a stopped tombstone
		}
		p, err := placementOf(app, a.Id)
		if err != nil {
			return out, err
		}
		placedHere := p != nil && p.GetString("node") == node.Id
		history := placedHere
		if !history {
			var err error
			if history, err = mayHold(app, a.Id, node.Id); err != nil {
				return out, err
			}
		}
		placedLiveElsewhere := p != nil && !placedHere && state.resumeLive(p.GetString("node"), rep.AppID)
		// A node in the app's placement history may hold it while it reports it
		// live. An untracked node may only take a temporary holding during
		// un-replicated resume if the placed node has not reported the app live,
		// and that holding expires once the resume barrier has been open past
		// foreignHoldingTTL so a compromised node can never stop apps permanently.
		untrackedOK := allowUntrackedResume && !placedLiveElsewhere && (trusted || (live && holds[rep.AppID] && !foreignHoldExpired))
		allowed := history || untrackedOK
		if !allowed {
			continue
		}
		// Deployment floor.
		if raise {
			out.changed = true
			if apply {
				if err := waitExec(app, `INSERT INTO drop_deployment_floors(app,seq) VALUES({:app},{:seq})
 ON CONFLICT(app) DO UPDATE SET seq=MAX(seq, excluded.seq)`, dbx.Params{"app": a.Id, "seq": number}); err != nil {
					return out, err
				}
			}
		}
		if !live || placedHere {
			continue
		}
		// Adoption: the node ran a move the database lost.
		if trusted && p != nil && !a.GetBool("archived") && node.GetString("state") == dropapi.NodeActive &&
			!placedLiveElsewhere && history {
			out.changed, out.syncAll, out.moved = true, true, true
			if apply {
				if err := adoptPlacement(app, a, p, node.Id); err != nil {
					return out, err
				}
			}
			continue
		}
		held = append(held, holding{rep.AppID, rep.HeldDeploymentID})
	}
	slices.SortFunc(held, func(x, y holding) int { return strings.Compare(x.nib, y.nib) })
	if !slices.Equal(held, stored) {
		out.changed, out.syncAll = true, true
		if apply {
			if err := waitExec(app, "DELETE FROM drop_node_holdings WHERE node={:node}", dbx.Params{"node": node.Id}); err != nil {
				return out, err
			}
			for _, h := range held {
				if err := waitExec(app, "INSERT INTO drop_node_holdings(node,nib,deployment) VALUES({:node},{:nib},{:dep})",
					dbx.Params{"node": node.Id, "nib": h.nib, "dep": h.deployment}); err != nil {
					return out, err
				}
			}
		}
	}
	return out, nil
}

// adoptPlacement places app a on node, which runs it after a move the
// database lost: generation + 1, any move cleared, other reports dropped.
func adoptPlacement(app core.App, a, p *core.Record, nodeID string) error {
	from, to := p.GetString("node"), p.GetString("moving_to")
	p.Set("node", nodeID)
	p.Set("generation", p.GetInt("generation")+1)
	clearMove(p)
	if err := app.Save(p); err != nil {
		return err
	}
	if err := dropReportsElsewhere(app, a.Id, nodeID); err != nil {
		return err
	}
	return WriteEvent(app, EventRecord{ActorNode: nodeID, App: a.Id, Action: "placement.adopted", Detail: map[string]any{
		"from": from, "to": nodeID, "node": nodeID, "moving_to": to, "generation": p.GetInt("generation"), "move_seq": p.GetInt("move_seq"),
	}})
}
