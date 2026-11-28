package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/privateblob"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/render"
)

// sealedRelease stores body encrypted for one probe job, as the control
// plane does, and returns its reference.
func (e *env) sealedRelease(body []byte) render.Release {
	e.t.Helper()
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	key, err := privateblob.Key(privateblob.NewMaster(), digest)
	if err != nil {
		e.t.Fatal(err)
	}
	var sealed bytes.Buffer
	if err := privateblob.Seal(&sealed, bytes.NewReader(body), key, int64(len(body))); err != nil {
		e.t.Fatal(err)
	}
	stored := sha256.Sum256(sealed.Bytes())
	s3Key, _ := awsx.ReleaseKey(hex.EncodeToString(stored[:]))
	if _, err := e.stores.Blobs.PutIfAbsent(context.Background(), s3Key, bytes.NewReader(sealed.Bytes()), int64(sealed.Len()), hex.EncodeToString(stored[:])); err != nil {
		e.t.Fatal(err)
	}
	return render.Release{SHA256: digest, S3Key: s3Key, SizeBytes: int64(len(body)), PrivateKey: key}
}

func probeResults(e *env) map[string]dropapi.ProbeResult {
	out := map[string]dropapi.ProbeResult{}
	if _, _, n, _ := e.server.counts(); n == 0 {
		return out
	}
	for _, r := range e.server.lastReport(e.t).Probes {
		out[r.ID] = r
	}
	return out
}

func TestProbeJobsRunIsolatedAndReport(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	probed := map[string][]byte{}
	e.probe = func(ctx context.Context, binary, digest string) (string, json.RawMessage, error) {
		data, err := os.ReadFile(binary)
		if err != nil {
			return "", nil, err
		}
		if dir := filepath.Dir(binary); dir != filepath.Join(e.cfg.StateDir, ProbeDirName) {
			return "", nil, errors.New("probe outside the probe directory")
		}
		mu.Lock()
		probed[digest] = data
		mu.Unlock()
		switch {
		case bytes.Contains(data, []byte("manifest")):
			return dropapi.ProbeSuccess, json.RawMessage(`{"schema":"drop.manifest/v1"}`), nil
		case bytes.Contains(data, []byte("broken")):
			return "", nil, errors.New("NibRunner inspection failed")
		}
		return dropapi.ProbeInvalid, nil, nil
	}
	good := e.sealedRelease([]byte("\x7fELF has a manifest"))
	invalid := e.sealedRelease([]byte("\x7fELF plain"))
	broken := e.sealedRelease([]byte("\x7fELF broken host"))
	tampered := e.sealedRelease([]byte("\x7fELF tampered"))
	tampered.SHA256 = strings.Repeat("c", 64)
	clear := e.release("unencrypted")
	e.server.setDesired(func(d *dropapi.Desired) {
		d.Probes = []dropapi.ProbeJob{
			{ID: "aaaaaaaaaaaaaa1", Kind: dropapi.ProbeKindManifest, Release: good},
			{ID: "aaaaaaaaaaaaaa2", Kind: dropapi.ProbeKindManifest, Release: invalid},
			{ID: "aaaaaaaaaaaaaa3", Kind: dropapi.ProbeKindManifest, Release: broken},
			{ID: "aaaaaaaaaaaaaa4", Kind: dropapi.ProbeKindManifest, Release: tampered},
		}
	})
	e.start()
	eventually(t, "four probe answers", func() bool { return len(probeResults(e)) == 4 })
	got := probeResults(e)
	if r := got["aaaaaaaaaaaaaa1"]; r.Outcome != dropapi.ProbeSuccess || string(r.Manifest) != `{"schema":"drop.manifest/v1"}` {
		t.Fatalf("success %+v", r)
	}
	if r := got["aaaaaaaaaaaaaa2"]; r.Outcome != dropapi.ProbeInvalid || len(r.Manifest) != 0 {
		t.Fatalf("invalid %+v", r)
	}
	if r := got["aaaaaaaaaaaaaa3"]; r.Outcome != dropapi.ProbeError || !strings.Contains(r.Message, "NibRunner") {
		t.Fatalf("host failure %+v", r)
	}
	if r := got["aaaaaaaaaaaaaa4"]; r.Outcome != dropapi.ProbeError || !strings.Contains(r.Message, "staging failed") {
		t.Fatalf("tampered %+v", r)
	}
	mu.Lock()
	if !bytes.Equal(probed[good.SHA256], []byte("\x7fELF has a manifest")) || probed[tampered.SHA256] != nil {
		t.Fatal("probe input not verified")
	}
	mu.Unlock()
	rep := e.server.lastReport(t)
	if rep.Nibrunner == nil || rep.Nibrunner.Versions[dropapi.ManifestProbeCapability] != true {
		t.Fatal("capability not advertised")
	}
	// Nothing of a probe stays on disk, not in the artifact store either.
	if entries, _ := os.ReadDir(filepath.Join(e.cfg.StateDir, ProbeDirName)); len(entries) != 0 {
		t.Fatalf("probe files left: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(e.cfg.Artifacts, good.SHA256)); err == nil {
		t.Fatal("probed release staged as an artifact")
	}
	for _, k := range []string{good.PrivateKey, invalid.PrivateKey} {
		if strings.Contains(e.server.allReports(), k) || strings.Contains(string(readFileOr(e.cfg.StatePath())), k) || strings.Contains(e.logs(), k) {
			t.Fatal("job key leaked")
		}
	}

	// A job that leaves the document leaves the report; an unencrypted
	// release or unknown kind fails alone.
	e.server.setDesired(func(d *dropapi.Desired) {
		d.Probes = []dropapi.ProbeJob{
			{ID: "bbbbbbbbbbbbbb1", Kind: dropapi.ProbeKindManifest, Release: clear},
			{ID: "bbbbbbbbbbbbbb2", Kind: "shell", Release: good},
		}
	})
	eventually(t, "new answers only", func() bool {
		got := probeResults(e)
		return len(got) == 2 && got["bbbbbbbbbbbbbb1"].Outcome == dropapi.ProbeError && got["bbbbbbbbbbbbbb2"].Outcome == dropapi.ProbeError
	})
	e.server.setDesired(func(d *dropapi.Desired) { d.Probes = nil })
	eventually(t, "no answers", func() bool { return len(probeResults(e)) == 0 })
}

func TestProbesDisabledNodeDoesNotAdvertise(t *testing.T) {
	e := newEnv(t)
	e.server.setDesired(func(d *dropapi.Desired) {
		d.Probes = []dropapi.ProbeJob{{ID: "ccccccccccccccc", Kind: dropapi.ProbeKindManifest, Release: e.sealedRelease([]byte("\x7fELF x"))}}
	})
	e.start()
	eventually(t, "an error answer", func() bool {
		return probeResults(e)["ccccccccccccccc"].Outcome == dropapi.ProbeError
	})
	if rep := e.server.lastReport(t); rep.Nibrunner.Versions[dropapi.ManifestProbeCapability] != nil {
		t.Fatal("capability advertised without a runner")
	}
}

func TestProbeJobEnvelope(t *testing.T) {
	job := func(id string) dropapi.ProbeJob { return dropapi.ProbeJob{ID: id, Kind: dropapi.ProbeKindManifest} }
	if checkProbeJobs([]dropapi.ProbeJob{job("aaaaaaaaaaaaaa1"), job("aaaaaaaaaaaaaa2")}) != nil {
		t.Fatal("valid jobs refused")
	}
	for _, bad := range [][]dropapi.ProbeJob{
		{job("aaaaaaaaaaaaaa2"), job("aaaaaaaaaaaaaa1")},
		{job("aaaaaaaaaaaaaa1"), job("aaaaaaaaaaaaaa1")},
		{job("../etc/passwd00")},
		{job("a1"), job("a2"), job("a3"), job("a4"), job("a5")},
	} {
		if checkProbeJobs(bad) == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}
