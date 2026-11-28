package dropserver_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/privateblob"
)

// Manifest probes on the nodes (probes.go): the control plane hands each
// inspection to a capable node through its desired document and waits for
// the answer in a report. These tests drive the real agent routes with a
// fake node that decrypts the probe object as the agent does.

type probeAnswer func(data []byte) (outcome string, manifest json.RawMessage, message string)

type fakeProbeNode struct {
	t         *testing.T
	h         *droptest.Hosted
	id, token string
	host      string
	answer    probeAnswer
	mu        sync.Mutex
	jobs      []dropapi.ProbeJob // every job seen
	results   map[string]dropapi.ProbeResult
	stop      chan struct{}
	stopped   chan struct{}
}

// capableReport is a report whose versions advertise the probe capability.
func capableReport(host string, capable bool) map[string]any {
	r := reportOf(host)
	r["nibrunner"].(map[string]any)["versions"].(map[string]any)[dropapi.ManifestProbeCapability] = capable
	return r
}

// startProbeNode creates a node that advertises the capability and answers
// its probe jobs with answer (nil: never answers).
func startProbeNode(t *testing.T, h *droptest.Hosted, name, host string, answer probeAnswer) *fakeProbeNode {
	t.Helper()
	id, _, token := h.Node(name, host)
	if code, out := report(t, h, token, capableReport(host, true)); code != 200 {
		t.Fatalf("report: %d %v", code, out)
	}
	n := &fakeProbeNode{t: t, h: h, id: id, token: token, host: host, answer: answer, results: map[string]dropapi.ProbeResult{},
		stop: make(chan struct{}), stopped: make(chan struct{})}
	go n.run()
	t.Cleanup(n.close)
	return n
}

func (n *fakeProbeNode) close() {
	select {
	case <-n.stop:
	default:
		close(n.stop)
	}
	<-n.stopped
}

func (n *fakeProbeNode) run() {
	defer close(n.stopped)
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-n.stop:
			return
		case <-tick.C:
		}
		w := n.h.Request("GET", dropapi.AgentDesiredRoute, n.token, "")
		if w.Code != http.StatusOK {
			continue
		}
		var d dropapi.Desired
		if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
			n.t.Errorf("desired: %v", err)
			return
		}
		n.mu.Lock()
		var answers []dropapi.ProbeResult
		for _, job := range d.Probes {
			if _, done := n.results[job.ID]; !done {
				if !slices.ContainsFunc(n.jobs, func(j dropapi.ProbeJob) bool { return j.ID == job.ID }) {
					n.jobs = append(n.jobs, job)
				}
				if n.answer == nil {
					continue
				}
				n.results[job.ID] = n.probe(job)
			}
			answers = append(answers, n.results[job.ID])
		}
		n.mu.Unlock()
		if len(answers) == 0 {
			continue
		}
		r := capableReport(n.host, true)
		r["desiredSeq"] = d.DesiredSeq
		r["probes"] = answers
		body, _ := json.Marshal(r)
		if w := n.h.Request("POST", dropapi.AgentReportRoute, n.token, string(body)); w.Code != http.StatusOK && w.Code != http.StatusTooManyRequests {
			n.t.Errorf("probe report: %d %s", w.Code, w.Body)
		}
	}
}

// probe fetches and decrypts the job's object, verifies it and answers.
func (n *fakeProbeNode) probe(job dropapi.ProbeJob) dropapi.ProbeResult {
	body, _, err := n.h.Releases.Get(context.Background(), job.Release.S3Key)
	if err != nil {
		return dropapi.ProbeResult{ID: job.ID, Outcome: dropapi.ProbeError, Message: "staging failed"}
	}
	defer body.Close()
	var plain bytes.Buffer
	if err := privateblob.Open(&plain, body, job.Release.PrivateKey, job.Release.SizeBytes); err != nil {
		return dropapi.ProbeResult{ID: job.ID, Outcome: dropapi.ProbeError, Message: "decrypt failed"}
	}
	sum := sha256.Sum256(plain.Bytes())
	if hex.EncodeToString(sum[:]) != job.Release.SHA256 {
		return dropapi.ProbeResult{ID: job.ID, Outcome: dropapi.ProbeError, Message: "digest mismatch"}
	}
	outcome, manifest, message := n.answer(plain.Bytes())
	return dropapi.ProbeResult{ID: job.ID, Outcome: outcome, Manifest: manifest, Message: message}
}

func (n *fakeProbeNode) seen() []dropapi.ProbeJob {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]dropapi.ProbeJob(nil), n.jobs...)
}

func probeJobRows(t *testing.T, h *droptest.Hosted) int {
	t.Helper()
	var n int
	if err := h.App.DB().NewQuery("SELECT count(*) FROM drop_probe_jobs").Row(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func probeUploadPath(t *testing.T, h *droptest.Hosted, user string, body []byte) string {
	t.Helper()
	return h.MustOp(user, "beta.probe_upload", map[string]any{"sha256": sha(body)})["path"].(string)
}

func TestManifestProbeOnNode(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, user := h.User("probe@example.test", "developer")
	body := droptest.ELF(4096, 4)
	var got []byte
	node := startProbeNode(t, h, "probe-node", hostA, func(data []byte) (string, json.RawMessage, string) {
		got = data
		return dropapi.ProbeSuccess, json.RawMessage(validCrewManifest), ""
	})
	before := seqOf(t, h, node.id)
	path := probeUploadPath(t, h, user, body)
	if w := h.Upload(path, body); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if !bytes.Equal(got, body) {
		t.Fatal("the node did not receive the uploaded bytes")
	}
	jobs := node.seen()
	if len(jobs) != 1 {
		t.Fatalf("jobs %v", jobs)
	}
	job := jobs[0]
	if job.Kind != dropapi.ProbeKindManifest || job.Release.SHA256 != sha(body) || job.Release.SizeBytes != int64(len(body)) ||
		job.Release.PrivateKey == "" || job.Release.S3Key == "releases/"+sha(body) || job.Release.ValidateObject() != nil {
		t.Fatalf("job %+v", job)
	}
	// The job leaves the node's document (desired_seq up for its arrival
	// and its departure) and its object leaves the store.
	if probeJobRows(t, h) != 0 || seqOf(t, h, node.id) != before+2 {
		t.Fatalf("rows %d, seq %d -> %d", probeJobRows(t, h), before, seqOf(t, h, node.id))
	}
	if _, err := h.Releases.Head(context.Background(), job.Release.S3Key); !errors.Is(err, awsx.ErrNotFound) {
		t.Fatalf("probe object kept: %v", err)
	}
	if d, raw := desired(t, h, node.token); len(d.Probes) != 0 || strings.Contains(raw, job.Release.PrivateKey) {
		t.Fatal("finished job still in the document")
	}
	profile := h.MustOp(user, "beta.inspect", map[string]any{"sha256": sha(body)})
	if profile["generic"] != false || num(profile["suggested_multiplier"]) != 4 {
		t.Fatal(profile)
	}
}

func TestManifestProbeInvalidIsDefinite(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, user := h.User("probe@example.test", "developer")
	body := droptest.ELF(4096, 6)
	startProbeNode(t, h, "probe-node", hostA, func([]byte) (string, json.RawMessage, string) { return dropapi.ProbeInvalid, nil, "" })
	if w := h.Upload(probeUploadPath(t, h, user, body), body); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if profile := h.MustOp(user, "beta.inspect", map[string]any{"sha256": sha(body)}); profile["generic"] != true {
		t.Fatal(profile)
	}
}

func TestManifestProbeFailuresAreRetriable(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, user := h.User("probe@example.test", "developer")
	body := droptest.ELF(4096, 7)
	owner := h.Token(h.Owner())

	// No node at all, then a node without the capability: retriable, clear,
	// nothing stored or recorded.
	path := probeUploadPath(t, h, user, body)
	a := upload(t, h, path, body)
	wantUploadError(t, a, 409, "probe_pending")
	if !strings.Contains(a.Error.Message, "No node can inspect") || probeJobRows(t, h) != 0 {
		t.Fatal(a.Raw)
	}
	_, _, plain := h.Node("plain-node", hostB)
	report(t, h, plain, capableReport(hostB, false))
	wantUploadError(t, upload(t, h, probeUploadPath(t, h, user, body), body), 409, "probe_pending")

	// A node's error is retriable too, and a later probe succeeds.
	fail := true
	var mu sync.Mutex
	startProbeNode(t, h, "probe-node", hostA, func([]byte) (string, json.RawMessage, string) {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			return dropapi.ProbeError, nil, "NibRunner inspection failed"
		}
		return dropapi.ProbeSuccess, json.RawMessage(validCrewManifest), ""
	})
	a = upload(t, h, probeUploadPath(t, h, user, body), body)
	wantUploadError(t, a, 409, "probe_pending")
	if strings.Contains(a.Error.Message, "No node") || probeJobRows(t, h) != 0 {
		t.Fatal(a.Raw)
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	if w := h.Upload(probeUploadPath(t, h, user, body), body); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}

	// A draining node gets no job.
	h.MustOp(owner, "node.set_state", map[string]any{"node": "probe-node", "state": "draining"})
	other := droptest.ELF(4096, 8)
	wantUploadError(t, upload(t, h, probeUploadPath(t, h, user, other), other), 409, "probe_pending")
}

func TestManifestProbeTimeoutAndStaleNodes(t *testing.T) {
	defer dropserver.SetProbeWaitForTest(400 * time.Millisecond)()
	h := droptest.NewHosted(t, droptest.Options{})
	_, user := h.User("probe@example.test", "developer")
	body := droptest.ELF(4096, 9)
	node := startProbeNode(t, h, "silent-node", hostA, nil)
	before := seqOf(t, h, node.id)
	a := upload(t, h, probeUploadPath(t, h, user, body), body)
	wantUploadError(t, a, 409, "probe_pending")
	if probeJobRows(t, h) != 0 || seqOf(t, h, node.id) != before+2 {
		t.Fatal("timed-out job kept")
	}
	jobs := node.seen()
	if len(jobs) != 1 {
		t.Fatalf("jobs %v", jobs)
	}
	if _, err := h.Releases.Head(context.Background(), jobs[0].Release.S3Key); !errors.Is(err, awsx.ErrNotFound) {
		t.Fatal("probe object kept after a timeout")
	}
	// A node that has not reported for over two minutes gets no job.
	dropserver.SetAgentClock(h.App, func() time.Time { return time.Now().Add(3 * time.Minute) })
	a = upload(t, h, probeUploadPath(t, h, user, body), body)
	wantUploadError(t, a, 409, "probe_pending")
	if !strings.Contains(a.Error.Message, "No node can inspect") {
		t.Fatal(a.Raw)
	}
}

// TestManifestProbeIsolation: a job is in one node's document only, another
// node cannot answer it, malformed results are refused and the table is
// reachable through no API.
func TestManifestProbeIsolation(t *testing.T) {
	defer dropserver.SetProbeWaitForTest(3 * time.Second)()
	h := droptest.NewHosted(t, droptest.Options{})
	_, user := h.User("probe@example.test", "developer")
	body := droptest.ELF(4096, 10)
	n1 := startProbeNode(t, h, "node-one", hostA, nil)
	_, _, n2 := h.Node("node-two", hostB)
	report(t, h, n2, capableReport(hostB, false))

	done := make(chan uploadAnswer, 1)
	path := probeUploadPath(t, h, user, body)
	go func() { done <- upload(t, h, path, body) }()
	var job dropapi.ProbeJob
	deadline := time.Now().Add(5 * time.Second)
	for len(n1.seen()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no job reached node-one")
		}
		time.Sleep(20 * time.Millisecond)
	}
	job = n1.seen()[0]
	if d, raw := desired(t, h, n2); len(d.Probes) != 0 || strings.Contains(raw, job.ID) {
		t.Fatal("node-two sees node-one's job")
	}
	// node-two answering node-one's job is ignored.
	forged := capableReport(hostB, false)
	forged["probes"] = []dropapi.ProbeResult{{ID: job.ID, Outcome: dropapi.ProbeSuccess, Manifest: json.RawMessage(validCrewManifest)}}
	if code, out := report(t, h, n2, forged); code != 200 {
		t.Fatal(code, out)
	}
	var state string
	if err := h.App.DB().NewQuery("SELECT state FROM drop_probe_jobs WHERE id={:id}").Bind(map[string]any{"id": job.ID}).Row(&state); err != nil || state != "pending" {
		t.Fatalf("forged answer taken: %q %v", state, err)
	}
	// Malformed results are refused whole.
	for _, bad := range []dropapi.ProbeResult{
		{ID: "BAD", Outcome: dropapi.ProbeSuccess, Manifest: json.RawMessage(`{}`)},
		{ID: job.ID, Outcome: "maybe"},
		{ID: job.ID, Outcome: dropapi.ProbeInvalid, Manifest: json.RawMessage(`{}`)},
		{ID: job.ID, Outcome: dropapi.ProbeSuccess},
		{ID: job.ID, Outcome: dropapi.ProbeSuccess, Manifest: json.RawMessage(`{"a":"` + strings.Repeat("x", dropapi.MaxProbeManifest) + `"}`)},
	} {
		r := capableReport(hostA, true)
		r["probes"] = []dropapi.ProbeResult{bad}
		if code, _ := report(t, h, n1.token, r); code != 400 {
			t.Fatalf("malformed result %+v: %d", bad, code)
		}
	}
	// Accounts and nodes reach the table through no API.
	for _, token := range []string{"", user, h.Token(h.Owner()), n1.token} {
		if w := h.Request("GET", "/api/collections/drop_probe_jobs/records", token, ""); w.Code < 400 {
			t.Fatalf("records API: %d", w.Code)
		}
	}
	wantUploadError(t, <-done, 409, "probe_pending")
	if probeJobRows(t, h) != 0 {
		t.Fatal("job kept")
	}
}

func TestClearProbeJobsOnStart(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	id, _, _ := h.Node("node-one", hostA)
	if _, err := h.App.DB().NewQuery(`INSERT INTO drop_probe_jobs(id,node,digest,size,s3_key,release_key,created_at)
		VALUES('abcdefghij12345',{:n},{:d},1,{:k},{:d},1)`).Bind(map[string]any{"n": id, "d": strings.Repeat("a", 64), "k": "releases/" + strings.Repeat("b", 64)}).Execute(); err != nil {
		t.Fatal(err)
	}
	keys, err := dropserver.ClearProbeJobsForTest(h.App)
	if err != nil || len(keys) != 1 || keys[0] != "releases/"+strings.Repeat("b", 64) || probeJobRows(t, h) != 0 {
		t.Fatal(keys, err)
	}
}
