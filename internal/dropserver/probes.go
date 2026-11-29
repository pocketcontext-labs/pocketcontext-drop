package dropserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/manifestprobe"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/privateblob"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/render"
)

// Manifest probes on the nodes (docs/agent-api.md#manifest-probes). The
// control plane never executes an uploaded file and needs no KVM: probeFile
// seals the verified bytes with a key made for one job, stores them under
// releases/<stored sha256>, records a drop_probe_jobs row for the least busy
// active node that advertises dropapi.ManifestProbeCapability (bumping its
// desired_seq, so the job reaches it as Desired.Probes) and waits for the
// node's answer in a report (ingestProbeResults). Whatever happens, the
// waiting request deletes the row (bumping desired_seq again) and the probe
// object. No capable node, no answer within probeWait, a node's error and an
// unreachable store are retriable failures, never a negative probe.
//
// A server whose operator sets DROP_MANIFEST_PROBE_SOCKET (Services.
// ProbeSocket) on a NibRunner host instead streams the bytes to the local
// socket worker, `drop agent manifest-probe` (manifestprobe.Inspect).

// probeWait bounds one probe on a node, from the job's record to its
// answer: below the edge proxy's 100-second origin timeout.
var probeWait = 85 * time.Second

// probeNodeFresh is how recently a node must have reported to get a job.
const probeNodeFresh = 2 * time.Minute

// errNoProbeNode: no active, recently reporting node can run probes.
var errNoProbeNode = errors.New("no node can inspect executables right now")

// errProbeTimeout: the node did not answer within probeWait.
var errProbeTimeout = errors.New("the inspecting node did not answer in time")

// probeFailure is a node's retriable failure (dropapi.ProbeError).
type probeFailure struct{ message string }

func (e *probeFailure) Error() string { return "node inspection failed: " + e.message }

// probePending is the answer of every caller when a probe could not finish:
// retriable (409 probe_pending), with a clear message when no node can
// inspect at all.
func probePending(err error, message string) error {
	if errors.Is(err, errNoProbeNode) {
		message = "No node can inspect executables right now. Try again shortly."
	}
	return Conflict("probe_pending", message)
}

// probeFile inspects the validated bytes of file (size bytes, sha256
// digest): outcome "success" with the manifest NibRunner returned, or
// "invalid" after a completed isolated probe. An error is always retriable.
func probeFile(ctx context.Context, app core.App, file *os.File, size int64, digest string) (string, json.RawMessage, error) {
	services := servicesOf(app)
	if services.ProbeSocket != "" {
		return manifestprobe.Inspect(ctx, services.ProbeSocket, file, size, digest)
	}
	outcome, manifest, err := probeOnNode(ctx, app, services, file, size, digest)
	if err != nil {
		app.Logger().Warn("Drop manifest probe failed", "sha256", digest, "error", err.Error())
	}
	return outcome, manifest, err
}

// probeHub wakes the request waiting for a job when its answer commits.
type probeHub struct {
	mu      sync.Mutex
	waiters map[string]chan struct{}
}

const probeHubKey = "dropProbeHub"

func probeHubOf(app core.App) *probeHub {
	return app.Store().GetOrSet(probeHubKey, func() any { return &probeHub{waiters: map[string]chan struct{}{}} }).(*probeHub)
}

func (h *probeHub) listen(id string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	h.waiters[id] = ch
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.waiters, id)
		h.mu.Unlock()
	}
}

func (h *probeHub) notify(ids []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, id := range ids {
		if ch := h.waiters[id]; ch != nil {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}

// probeNode picks the node for a new job: active, reported within
// probeNodeFresh, advertising the capability and with the fewest jobs (below
// dropapi.MaxProbeJobs); ties go to the most recent report.
func probeNode(tx core.App) (*core.Record, error) {
	nodes, err := tx.FindRecordsByFilter(dropapi.NodeCollection, "state = 'active'", "name", 0, 0)
	if err != nil {
		return nil, err
	}
	state := agentStateOf(tx)
	now := state.clock()
	var best *core.Record
	bestJobs, bestSeen := 0, time.Time{}
	for _, n := range nodes {
		if jsonMap(n, "versions")[dropapi.ManifestProbeCapability] != true {
			continue
		}
		seen := state.lastSeen(n)
		if seen.IsZero() || now.Sub(seen) > probeNodeFresh {
			continue
		}
		var jobs int
		if err := tx.DB().NewQuery("SELECT count(*) FROM drop_probe_jobs WHERE node={:n}").Bind(dbx.Params{"n": n.Id}).Row(&jobs); err != nil {
			return nil, err
		}
		if jobs >= dropapi.MaxProbeJobs {
			continue
		}
		if best == nil || jobs < bestJobs || (jobs == bestJobs && seen.After(bestSeen)) {
			best, bestJobs, bestSeen = n, jobs, seen
		}
	}
	if best == nil {
		return nil, errNoProbeNode
	}
	return best, nil
}

type probeRow struct {
	Node     string `db:"node"`
	State    string `db:"state"`
	Manifest string `db:"manifest"`
	Message  string `db:"message"`
}

func probeOnNode(ctx context.Context, app core.App, services Services, file *os.File, size int64, digest string) (string, json.RawMessage, error) {
	if services.Releases == nil {
		return "", nil, errors.New("no release store")
	}
	if !awsx.ValidSHA256(digest) || size < 1 || size > dropapi.MaxReleaseBytes {
		return "", nil, errors.New("invalid probe input")
	}
	ctx, cancel := context.WithTimeout(ctx, probeWait)
	defer cancel()
	// Fail fast, before sealing and storing up to 90 MiB, when nobody can run it.
	if _, err := probeNode(app); err != nil {
		return "", nil, err
	}
	master := privateblob.NewMaster()
	key, err := privateblob.Key(master, digest)
	if err != nil {
		return "", nil, err
	}
	blob, stored, err := sealPrivateRelease(file, size, master, digest)
	if err != nil {
		return "", nil, err
	}
	defer blob.Close()
	s3Key, err := awsx.ReleaseKey(stored)
	if err != nil {
		return "", nil, err
	}
	if _, err := services.Releases.PutIfAbsent(ctx, s3Key, blob, privateblob.StoredSize(size), stored); err != nil {
		return "", nil, fmt.Errorf("release store: %w", err)
	}
	defer purgeProbeObjects(app, []string{s3Key})

	id := security.RandomStringWithAlphabet(15, "abcdefghijklmnopqrstuvwxyz0123456789")
	wake, stop := probeHubOf(app).listen(id)
	defer stop()
	err = app.RunInTransaction(func(tx core.App) error {
		node, err := probeNode(tx)
		if err != nil {
			return err
		}
		if err := waitExec(tx, `INSERT INTO drop_probe_jobs(id,node,digest,size,s3_key,release_key,created_at)
			VALUES({:id},{:node},{:digest},{:size},{:key},{:rk},unixepoch())`,
			dbx.Params{"id": id, "node": node.Id, "digest": digest, "size": size, "key": s3Key, "rk": key}); err != nil {
			return err
		}
		_, err = syncNode(tx, node)
		return err
	})
	if err != nil {
		return "", nil, err
	}
	// The row goes whatever the outcome, so the node drops the job.
	defer finishProbeJob(app, id)

	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	for {
		var row probeRow
		err := app.DB().NewQuery("SELECT node,state,manifest,message FROM drop_probe_jobs WHERE id={:id}").Bind(dbx.Params{"id": id}).One(&row)
		if err != nil {
			return "", nil, err
		}
		switch row.State {
		case dropapi.ProbeSuccess:
			return row.State, json.RawMessage(row.Manifest), nil
		case dropapi.ProbeInvalid:
			return row.State, nil, nil
		case dropapi.ProbeError:
			return "", nil, &probeFailure{message: row.Message}
		}
		select {
		case <-wake:
		case <-poll.C:
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return "", nil, errProbeTimeout
			}
			return "", nil, ctx.Err()
		}
	}
}

// finishProbeJob deletes one job and bumps its node's desired_seq.
func finishProbeJob(app core.App, id string) {
	err := app.RunInTransaction(func(tx core.App) error {
		var node string
		err := tx.DB().NewQuery("SELECT node FROM drop_probe_jobs WHERE id={:id}").Bind(dbx.Params{"id": id}).Row(&node)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // cleared already
		}
		if err != nil {
			return err
		}
		if err := waitExec(tx, "DELETE FROM drop_probe_jobs WHERE id={:id}", dbx.Params{"id": id}); err != nil {
			return err
		}
		return syncDesiredSeqs(tx, node)
	})
	if err != nil {
		app.Logger().Error("Drop probe job cleanup failed", "job", id, "error", err.Error())
	}
}

// purgeProbeObjects removes probe objects from the release store; a failure
// is logged (each object is useless without its deleted job key).
func purgeProbeObjects(app core.App, keys []string) {
	purger, ok := servicesOf(app).Releases.(awsx.AppPurger)
	if !ok {
		return
	}
	for _, key := range keys {
		digest, found := strings.CutPrefix(key, awsx.ReleasePrefix)
		if !found || !awsx.ValidSHA256(digest) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := purger.PurgeRelease(ctx, digest); err != nil {
			app.Logger().Warn("Drop probe object cleanup failed", "key", key, "error", err.Error())
		}
		cancel()
	}
}

// clearProbeJobs deletes the jobs a previous server process left (their
// requests are gone) and bumps their nodes' desired_seq; it returns their
// probe objects for purgeProbeObjects.
func clearProbeJobs(app core.App) ([]string, error) {
	var keys []string
	err := app.RunInTransaction(func(tx core.App) error {
		var nodes []string
		if err := tx.DB().NewQuery("SELECT DISTINCT node FROM drop_probe_jobs").Column(&nodes); err != nil {
			return err
		}
		if err := tx.DB().NewQuery("SELECT s3_key FROM drop_probe_jobs").Column(&keys); err != nil {
			return err
		}
		if len(nodes) == 0 {
			return nil
		}
		if err := waitExec(tx, "DELETE FROM drop_probe_jobs", nil); err != nil {
			return err
		}
		existing, err := tx.FindRecordsByIds(dropapi.NodeCollection, nodes)
		if err != nil || len(existing) == 0 {
			return err
		}
		ids := make([]string, len(existing))
		for i, n := range existing {
			ids[i] = n.Id
		}
		return syncDesiredSeqs(tx, ids...)
	})
	return keys, err
}

// desiredProbes are the jobs of one node's desired document, sorted by id,
// whatever their state: an answer changes nothing in the document, only the
// job's deletion does.
func desiredProbes(app core.App, nodeID string) ([]dropapi.ProbeJob, error) {
	var rows []struct {
		ID     string `db:"id"`
		Digest string `db:"digest"`
		Size   int64  `db:"size"`
		S3Key  string `db:"s3_key"`
		Key    string `db:"release_key"`
	}
	if err := app.DB().NewQuery("SELECT id,digest,size,s3_key,release_key FROM drop_probe_jobs WHERE node={:n} ORDER BY id").Bind(dbx.Params{"n": nodeID}).All(&rows); err != nil {
		return nil, err
	}
	var jobs []dropapi.ProbeJob
	for _, r := range rows {
		jobs = append(jobs, dropapi.ProbeJob{ID: r.ID, Kind: dropapi.ProbeKindManifest,
			Release: render.Release{SHA256: r.Digest, S3Key: r.S3Key, SizeBytes: r.Size, PrivateKey: r.Key}})
	}
	return jobs, nil
}

// checkProbeResults validates a report's probe results and cleans their
// messages in place.
func checkProbeResults(results []dropapi.ProbeResult) error {
	if len(results) > dropapi.MaxProbeJobs {
		return reportInvalid("probes", fmt.Sprintf("A report has at most %d probe results.", dropapi.MaxProbeJobs))
	}
	seen := map[string]bool{}
	for i := range results {
		r := &results[i]
		if !dropapi.ProbeIDPattern.MatchString(r.ID) || seen[r.ID] {
			return reportInvalid("probes", "Each probe id is a job id, at most once.")
		}
		seen[r.ID] = true
		switch r.Outcome {
		case dropapi.ProbeSuccess:
			if len(r.Manifest) == 0 || len(r.Manifest) > dropapi.MaxProbeManifest || !json.Valid(r.Manifest) {
				return reportInvalid("probes", "A successful probe carries at most 16 KiB of JSON.")
			}
		case dropapi.ProbeInvalid, dropapi.ProbeError:
			if len(r.Manifest) > 0 {
				return reportInvalid("probes", "A failed probe has no manifest.")
			}
		default:
			return reportInvalid("probes", "A probe outcome is success, invalid or error.")
		}
		r.Message = cleanMessage(r.Message)
	}
	return nil
}

// pendingProbeAnswers returns the results that answer a pending job of this
// node; the others (late, repeated or not this node's) are ignored.
func pendingProbeAnswers(app core.App, nodeID string, results []dropapi.ProbeResult) ([]dropapi.ProbeResult, error) {
	if len(results) == 0 {
		return nil, nil
	}
	var pending []string
	if err := app.DB().NewQuery("SELECT id FROM drop_probe_jobs WHERE node={:n} AND state='pending'").Bind(dbx.Params{"n": nodeID}).Column(&pending); err != nil {
		return nil, err
	}
	var out []dropapi.ProbeResult
	for _, r := range results {
		if slices.Contains(pending, r.ID) {
			out = append(out, r)
		}
	}
	return out, nil
}

// ingestProbeResults records the answers to this node's pending jobs and
// returns the jobs it answered, whose waiters the caller wakes after commit.
func ingestProbeResults(tx core.App, nodeID string, results []dropapi.ProbeResult) ([]string, error) {
	answers, err := pendingProbeAnswers(tx, nodeID, results)
	if err != nil {
		return nil, err
	}
	var done []string
	for _, r := range answers {
		manifest := ""
		if r.Outcome == dropapi.ProbeSuccess {
			manifest = string(r.Manifest)
		}
		res, err := tx.DB().NewQuery("UPDATE drop_probe_jobs SET state={:s},manifest={:m},message={:msg} WHERE id={:id} AND node={:n} AND state='pending'").
			Bind(dbx.Params{"s": r.Outcome, "m": manifest, "msg": r.Message, "id": r.ID, "n": nodeID}).Execute()
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			done = append(done, r.ID)
		}
	}
	return done, nil
}
