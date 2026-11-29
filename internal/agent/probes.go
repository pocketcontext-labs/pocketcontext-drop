package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/manifestprobe"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/render"
)

// Manifest probes (docs/agent.md#manifest-probes). The control plane hands
// the node inspection jobs in its desired document (Desired.Probes); the
// agent runs them one at a time beside the reconcile loop and reports each
// answer (Report.Probes) until the job leaves the document. A job is
// untrusted input like the rest of the document: its id, kind and release
// are checked here, the release is fetched from the store and verified
// against its sha256 and size, decrypted with the job's own key into a
// private file outside nibrunner's artifact store and removed after the
// probe. Only NibRunner's isolated `probe-manifest` executes it.

// ProbeDirName is the directory under the state directory holding the file
// of the running probe.
const ProbeDirName = "probes"

// probeStageTimeout bounds fetching one probed release.
const probeStageTimeout = 60 * time.Second

// probeWorker holds the probe jobs of the applied desired document and
// their answers.
type probeWorker struct {
	mu      sync.Mutex
	jobs    []dropapi.ProbeJob
	results map[string]dropapi.ProbeResult
	running string
	wake    chan struct{}
}

func newProbeWorker() *probeWorker {
	return &probeWorker{results: map[string]dropapi.ProbeResult{}, wake: make(chan struct{}, 1)}
}

// set replaces the jobs and forgets the answers of jobs that left.
func (w *probeWorker) set(jobs []dropapi.ProbeJob) {
	w.mu.Lock()
	w.jobs = slices.Clone(jobs)
	for id := range w.results {
		if !w.has(id) {
			delete(w.results, id)
		}
	}
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *probeWorker) has(id string) bool {
	return slices.ContainsFunc(w.jobs, func(j dropapi.ProbeJob) bool { return j.ID == id })
}

// next returns the first job without an answer.
func (w *probeWorker) next() (dropapi.ProbeJob, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, j := range w.jobs {
		if _, done := w.results[j.ID]; !done {
			w.running = j.ID
			return j, true
		}
	}
	return dropapi.ProbeJob{}, false
}

// finish keeps an answer while its job is still in the document.
func (w *probeWorker) finish(r dropapi.ProbeResult) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running = ""
	if w.has(r.ID) {
		w.results[r.ID] = r
	}
}

// answers are the answers to the current jobs, in job order.
func (w *probeWorker) answers() []dropapi.ProbeResult {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []dropapi.ProbeResult
	for _, j := range w.jobs {
		if r, ok := w.results[j.ID]; ok {
			out = append(out, r)
		}
	}
	return out
}

// checkProbeJobs checks the jobs' ids as part of the document's envelope:
// at most MaxProbeJobs, unique and sorted. Each job's own fields are checked
// when it runs; a bad job fails alone.
func checkProbeJobs(jobs []dropapi.ProbeJob) error {
	if len(jobs) > dropapi.MaxProbeJobs {
		return errors.New("too many probe jobs")
	}
	for i, j := range jobs {
		if !dropapi.ProbeIDPattern.MatchString(j.ID) || (i > 0 && jobs[i-1].ID >= j.ID) {
			return errors.New("probe jobs must have unique, sorted ids")
		}
	}
	return nil
}

// checkProbeRelease requires an encrypted, content-addressed release within
// the size limit: a probe object is always sealed with the job's own key.
func checkProbeRelease(rel render.Release) error {
	if rel.PrivateKey == "" {
		return errors.New("a probed release must be encrypted for its job")
	}
	return checkRelease(rel)
}

// probeLoop runs the jobs one at a time until ctx ends, asking for a report
// after each answer.
func (a *Agent) probeLoop(ctx context.Context) {
	for {
		job, ok := a.probes.next()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-a.probes.wake:
			}
			continue
		}
		res := a.runProbeJob(ctx, job)
		if ctx.Err() != nil {
			return
		}
		a.probes.finish(res)
		select {
		case a.reportNow <- struct{}{}:
		default:
		}
	}
}

// runProbeJob checks, stages and probes one job. Every failure that is not
// a completed isolated probe is ProbeError (retriable on the control plane).
func (a *Agent) runProbeJob(ctx context.Context, job dropapi.ProbeJob) dropapi.ProbeResult {
	fail := func(message string) dropapi.ProbeResult {
		return dropapi.ProbeResult{ID: job.ID, Outcome: dropapi.ProbeError, Message: cut(message, dropapi.MaxReportMessage)}
	}
	if a.runProbe == nil {
		return fail("Manifest probes are disabled on this node.")
	}
	if job.Kind != dropapi.ProbeKindManifest {
		return fail("refused on the node: unknown probe kind")
	}
	if err := checkProbeRelease(job.Release); err != nil {
		return fail("refused on the node: " + err.Error())
	}
	path, err := a.stageProbe(ctx, job.Release)
	if err != nil {
		return fail("staging failed: " + err.Error())
	}
	defer os.Remove(path)
	outcome, manifest, err := a.runProbe(ctx, path, job.Release.SHA256)
	switch {
	case err != nil:
		return fail(err.Error())
	case outcome == dropapi.ProbeSuccess && len(manifest) > 0 && len(manifest) <= dropapi.MaxProbeManifest:
		return dropapi.ProbeResult{ID: job.ID, Outcome: outcome, Manifest: manifest}
	case outcome == dropapi.ProbeInvalid:
		return dropapi.ProbeResult{ID: job.ID, Outcome: outcome}
	}
	return fail("invalid NibRunner response")
}

// inspectWithHelper streams verified bytes across the agent sandbox boundary.
func (a *Agent) inspectWithHelper(ctx context.Context, path, digest string) (string, json.RawMessage, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", nil, err
	}
	return manifestprobe.Inspect(ctx, a.cfg.ManifestProbeSocket, file, info.Size(), digest)
}

// stageProbe writes the job's verified plaintext to a private file under
// <state>/probes and returns its path; the caller removes it.
func (a *Agent) stageProbe(ctx context.Context, rel render.Release) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeStageTimeout)
	defer cancel()
	dir := filepath.Join(a.cfg.StateDir, ProbeDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, "probe-*")
	if err != nil {
		return "", err
	}
	err = fetchRelease(ctx, a.stores.Blobs, rel, tmp)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	return tmp.Name(), nil
}

// clearProbeFiles removes what a killed agent left of a probe.
func (a *Agent) clearProbeFiles() {
	dir := filepath.Join(a.cfg.StateDir, ProbeDirName)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "probe-") {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
