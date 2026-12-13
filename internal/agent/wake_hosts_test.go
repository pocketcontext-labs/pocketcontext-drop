package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/leakscan"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/render"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/wakebroker"
)

func TestAgentWakeHostsLifecycleAndZeroLeak(t *testing.T) {
	e := newEnv(t)
	e.cfg.HostServices = true
	e.cfg.WakeHosts = filepath.Join(e.cfg.StateDir, "wake-hosts.json")

	rel := e.release("crew-wake-v1")
	crew := testApp("d-crew00000000001", 1, rel)
	crew.ManagedCrew = true
	crew.WakeStream = true
	crew.CrewOwnerEmail = "owner@example.test"
	crew.CrewReplicaBucket = "drop-test-replicas"
	crew.AWSRegion = "eu-north-1"
	crew.CustomDomain = "crew.example.org"
	crew.Hostnames = []render.Hostname{
		{Hostname: "crew" + testSuffix, Kind: "platform"},
		{Hostname: "crew.example.org", Kind: "custom"},
	}

	// Second managed app without wake_stream_v1 must NOT receive a wake secret or wake-hosts entry.
	noWake := testApp("d-links0000000002", 1, rel)
	noWake.ManagedCrew = true
	noWake.WakeStream = false
	noWake.CrewOwnerEmail = "owner@example.test"
	noWake.CrewReplicaBucket = "drop-test-replicas"
	noWake.AWSRegion = "eu-north-1"
	noWake.Hostnames = []render.Hostname{
		{Hostname: "links" + testSuffix, Kind: "platform"},
	}

	e.server.setDesired(func(d *dropapi.Desired) {
		d.Apps = []dropapi.DesiredApp{crew, noWake}
	})

	_, _ = e.start()
	eventually(t, "wake-hosts.json written", func() bool {
		_, err := os.Stat(e.cfg.WakeHosts)
		return err == nil
	})
	eventually(t, "first report sent", func() bool {
		_, _, reports, _ := e.server.counts()
		return reports >= 1
	})

	st, err := os.Stat(e.cfg.WakeHosts)
	if err != nil {
		t.Fatal(err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("wake-hosts.json mode = %o, want 0600", perm)
	}
	wf, err := wakebroker.ReadHostsFile(e.cfg.WakeHosts)
	if err != nil {
		t.Fatalf("ReadHostsFile: %v", err)
	}
	if len(wf.Apps) != 1 || wf.Apps[0].AppID != crew.AppID || len(wf.Apps[0].Secret) != 64 {
		t.Fatalf("unexpected wake-hosts.json: %+v", wf)
	}
	secret1 := wf.Apps[0].Secret
	if len(wf.Apps[0].Hostnames) != 1 || wf.Apps[0].Hostnames[0] != "crew"+testSuffix {
		t.Fatalf("expected only platform hostname in wake-hosts.json (custom domain must stay isolated), got %v", wf.Apps[0].Hostnames)
	}

	// Verify desired.json received DROP_WAKE_SECRET and DROP_WAKE_HOST matching wake-hosts.json.
	desired := string(e.readDesired())
	if !strings.Contains(desired, `"DROP_WAKE_SECRET": "`+secret1+`"`) {
		t.Fatalf("desired.json missing DROP_WAKE_SECRET")
	}
	if !strings.Contains(desired, `"DROP_WAKE_HOST": "crew`+testSuffix+`"`) {
		t.Fatalf("desired.json missing DROP_WAKE_HOST")
	}
	if strings.Count(desired, `"DROP_WAKE_SECRET"`) != 1 {
		t.Fatalf("expected DROP_WAKE_SECRET only for wake_stream_v1 app")
	}

	// Second reconcile (deployment bump) must preserve the exact same wake secret!
	crew2 := crew
	crew2.DeploymentID = "d-crew00000000001-dep-2"
	e.server.setDesired(func(d *dropapi.Desired) {
		d.Apps = []dropapi.DesiredApp{crew2}
	})
	eventually(t, "desired.json updated to dep-2", func() bool {
		return strings.Contains(string(e.readDesired()), `"deploymentId": "d-crew00000000001-dep-2"`)
	})
	wf2, err := wakebroker.ReadHostsFile(e.cfg.WakeHosts)
	if err != nil || len(wf2.Apps) != 1 || wf2.Apps[0].Secret != secret1 {
		t.Fatalf("expected wake secret to remain stable across redeploy, got %+v err=%v", wf2, err)
	}

	// Verify RenderDry redacts DROP_WAKE_SECRET from previous desired.json.
	desiredInput, _ := json.Marshal(e.server.desired)
	dry, err := RenderDry(desiredInput, e.readDesired(), render.Limits{AllowedHostSuffix: testSuffix, SSMPrefix: "/drop"})
	if err != nil {
		t.Fatalf("RenderDry: %v", err)
	}
	dryBytes, _ := json.Marshal(dry)

	// Leak scan: wake secret must NEVER appear in state.json, logs, reports, or RenderDry output!
	leakscan.Require(t,
		[]leakscan.Sentinel{{Label: "wake secret", Value: secret1}},
		leakscan.Path(e.cfg.StatePath()),
		leakscan.Text("agent logs", e.logs()),
		leakscan.Text("node reports", e.server.allReports()),
		leakscan.Bytes("RenderDry output", dryBytes),
	)

	// Stopping the app removes it from wake-hosts.json so SSE closes/returns 404.
	crewStopped := crew2
	crewStopped.DesiredState = "stopped"
	e.server.setDesired(func(d *dropapi.Desired) {
		d.Apps = []dropapi.DesiredApp{crewStopped}
	})
	eventually(t, "stopped app removed from wake-hosts.json", func() bool {
		wf3, err := wakebroker.ReadHostsFile(e.cfg.WakeHosts)
		return err == nil && len(wf3.Apps) == 0
	})
}
