package agent

import (
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// addHoldings states what the node holds for the control plane's
// reconciliation after a restart (docs/agent-api.md "Reconciliation").
func TestAddHoldings(t *testing.T) {
	const given, stopping, stopped, running = "d-aaaaaaaaaaaaaaa", "d-bbbbbbbbbbbbbbb", "d-ccccccccccccccc", "d-ddddddddddddddd"
	doc := []byte(`{"hostId":"host-a","instances":[
	 {"appId":"` + given + `","deploymentId":"` + given + `-dep-3","desiredState":"stopped"},
	 {"appId":"` + stopping + `","deploymentId":"` + stopping + `-dep-2","desiredState":"stopped"},
	 {"appId":"` + stopped + `","deploymentId":"` + stopped + `-dep-9","desiredState":"stopped"},
	 {"appId":"` + running + `","deploymentId":"` + running + `-dep-1","desiredState":"running"}]}`)
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	rep := &nibReported{HostID: "host-a", ReportedAt: now.Add(-5 * time.Second).Format(time.RFC3339), Instances: []nibInstance{
		{AppID: given, DeploymentID: given + "-dep-3", State: "stopped"},
		{AppID: stopping, DeploymentID: stopping + "-dep-2", State: "stopping"},
		{AppID: running, DeploymentID: running + "-dep-1", State: "running"},
	}}
	body := dropapi.Report{HostID: "host-a", Apps: []dropapi.AppReport{{AppID: given, Phase: "stopped"}}}
	addHoldings(&body, doc, rep, now)
	byID := map[string]dropapi.AppReport{}
	for _, a := range body.Apps {
		byID[a.AppID] = a
	}
	if len(body.Apps) != 4 {
		t.Fatalf("apps %+v", body.Apps)
	}
	if a := byID[given]; a.Tombstone || a.Live == nil || *a.Live || a.HeldDeploymentID != given+"-dep-3" {
		t.Fatalf("given app %+v", a)
	}
	if a := byID[stopping]; !a.Tombstone || !*a.Live || a.Phase != "stopped" || a.DeploymentID != stopping+"-dep-2" {
		t.Fatalf("stopping tombstone %+v", a)
	}
	if a := byID[stopped]; !a.Tombstone || *a.Live || a.Phase != "stopped" || a.HeldDeploymentID != stopped+"-dep-9" {
		t.Fatalf("stopped tombstone %+v", a)
	}
	if a := byID[running]; !a.Tombstone || !*a.Live || a.Phase != "running" {
		t.Fatalf("before the first pull, a running app of desired.json %+v", a)
	}
	// A stale NibRunner report: anything may still run.
	body = dropapi.Report{HostID: "host-a", Apps: []dropapi.AppReport{}}
	addHoldings(&body, doc, rep, now.Add(10*time.Minute))
	for _, a := range body.Apps {
		if !*a.Live || a.Phase != "unknown" {
			t.Fatalf("stale report entry %+v", a)
		}
	}
}
