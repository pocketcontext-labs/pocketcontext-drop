package agent

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Exercise the production agent socket client from the normal run loop. The
// fake helper receives only the digest, size and verified plaintext.
func TestAgentInspectsThroughReadyHelper(t *testing.T) {
	e := newEnv(t)
	dir, err := os.MkdirTemp("", "drop-socket-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	e.cfg.ManifestProbe = true
	e.cfg.ManifestProbeSocket = filepath.Join(dir, "helper.sock")
	listener, err := net.Listen("unix", e.cfg.ManifestProbeSocket)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var ready atomic.Bool
	payload := []byte("synthetic inspection payload")
	release := e.sealedRelease(payload)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(3 * time.Second))
				r := bufio.NewReader(conn)
				header, err := r.ReadString('\n')
				if err != nil {
					t.Error(err)
					return
				}
				switch header {
				case "ready\n":
					if ready.Load() {
						fmt.Fprint(conn, "ready\n")
					}
				case fmt.Sprintf("%s %d\n", release.SHA256, len(payload)):
					data := make([]byte, len(payload))
					if _, err := io.ReadFull(r, data); err != nil || string(data) != string(payload) {
						t.Errorf("unexpected payload or read error: %v", err)
						return
					}
					_ = json.NewEncoder(conn).Encode(map[string]any{
						"outcome": "success", "manifest": map[string]string{"name": "app"},
					})
				default:
					t.Error("unexpected helper protocol message")
				}
			}()
		}
	}()
	t.Cleanup(func() { listener.Close(); wg.Wait() })
	a, _ := e.start()
	eventually(t, "first report", func() bool { _, _, count, _ := e.server.counts(); return count > 0 })
	if e.server.lastReport(t).Nibrunner.Versions[dropapi.ManifestProbeCapability] != nil {
		t.Fatal("unready helper advertised")
	}
	ready.Store(true)
	a.reportNow <- struct{}{}
	eventually(t, "ready capability", func() bool {
		return e.server.lastReport(t).Nibrunner.Versions[dropapi.ManifestProbeCapability] == true
	})
	e.server.setDesired(func(d *dropapi.Desired) {
		d.Probes = []dropapi.ProbeJob{{ID: "zzzzzzzzzzzzzz1", Kind: dropapi.ProbeKindManifest, Release: release}}
	})
	eventually(t, "inspection response", func() bool {
		r := probeResults(e)["zzzzzzzzzzzzzz1"]
		return r.Outcome == dropapi.ProbeSuccess && string(r.Manifest) == `{"name":"app"}`
	})
	listener.Close()
	a.reportNow <- struct{}{}
	eventually(t, "lost capability", func() bool {
		return e.server.lastReport(t).Nibrunner.Versions[dropapi.ManifestProbeCapability] == nil
	})
	if entries, err := os.ReadDir(filepath.Join(e.cfg.StateDir, ProbeDirName)); err != nil || len(entries) != 0 {
		t.Fatal("probe staging directory was not cleaned")
	}
}

// TestManagedNodeProbeKVM runs under the managed agent's systemd sandbox on a
// disposable KVM host, with the actual node helper unit and synthetic releases.
// The drop-node acceptance workflow builds this test into its service command.
func TestManagedNodeProbeKVM(t *testing.T) {
	dir := os.Getenv("DROP_TEST_NODE_PROBE_KVM_DIR")
	if dir == "" {
		t.Skip("requires the drop-node disposable KVM workflow")
	}
	if _, err := os.Stat("/dev/kvm"); !os.IsNotExist(err) {
		t.Fatal("the agent sandbox must hide /dev/kvm")
	}
	e := newEnv(t)
	e.cfg.ManifestProbe = true
	e.cfg.ManifestProbeSocket = DefaultManifestProbeSocket
	e.start()
	eventually(t, "managed helper readiness", func() bool {
		_, _, count, _ := e.server.counts()
		return count > 0 && e.server.lastReport(t).Nibrunner.Versions[dropapi.ManifestProbeCapability] == true
	})
	var jobs []dropapi.ProbeJob
	for i, name := range []string{"valid", "invalid"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, dropapi.ProbeJob{ID: fmt.Sprintf("probe%010d", i),
			Kind: dropapi.ProbeKindManifest, Release: e.sealedRelease(data)})
	}
	e.server.setDesired(func(d *dropapi.Desired) { d.Probes = jobs })
	deadline := time.Now().Add(150 * time.Second)
	for len(probeResults(e)) != len(jobs) && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	results := probeResults(e)
	good, plain := results[jobs[0].ID], results[jobs[1].ID]
	if good.Outcome != dropapi.ProbeSuccess || string(good.Manifest) != `{"name":"KVM fixture"}` ||
		plain.Outcome != dropapi.ProbeInvalid {
		t.Fatalf("unexpected guest inspection results: %+v / %+v", good, plain)
	}
}
