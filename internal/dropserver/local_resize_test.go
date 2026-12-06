package dropserver_test

import (
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func TestOfficialDiskResizeKeepsSourceUntilMatchingTerminalReceipt(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	_, user := h.User("resize@example.test", "developer")
	id := deployedApp(t, h, user, "resizing", 1)
	other := deployedApp(t, h, user, "waiting", 2)
	dropserver.SetServices(h.App, dropserver.Services{Releases: h.Releases, Secrets: h.Secrets, AppDomain: droptest.AppDomain})
	a := appRecord(t, h, id)
	a.Set("official_product", "atlas")
	a.Set("memory_mib", 256)
	a.Set("disk_mib", 2048)
	if err := h.App.Save(a); err != nil {
		t.Fatal(err)
	}
	n := h.MustOp(admin, "node.create", map[string]any{"name": "resize-node", "host_id": hostA})
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "resize-node", "pool": "shared"})
	_, token := h.NodeLogin("resize-node", n["password"].(string))
	body := reportOf(hostA)
	host := body["nibrunner"].(map[string]any)
	host["reportedAt"] = time.Now().UTC().Format(time.RFC3339)
	host["versions"].(map[string]any)["localVolumeResize"] = true
	host["versions"].(map[string]any)["cpuQuarterQuota"] = true
	host["allocatable"].(map[string]any)["memoryMib"] = 1024
	host["capacity"].(map[string]any)["memoryMib"] = 1024
	submit := func() {
		t.Helper()
		if code, result := report(t, h, token, body); code != 200 {
			t.Fatal(result)
		}
	}
	submit()
	h.MustOp(admin, "placement.set", map[string]any{"node": "resize-node", "app": id})
	resize := func(n int) map[string]any {
		t.Helper()
		return appOf(t, h.MustOp(user, "app.resize", map[string]any{"app": id, "multiplier": n}))
	}
	out := resize(4)
	if out["memory_mib"] != float64(256) || out["disk_mib"] != float64(2048) || out["disk_resize"].(map[string]any)["outcome"] != "pending" {
		t.Fatal(out)
	}
	sourceSeq := out["deployment_seq"]
	d, _ := desired(t, h, token)
	vol := d.Apps[0].Volume
	if vol.LocalResize == nil || vol.SizeBytes != 8192<<20 || vol.LocalResize.FromBytes != 2048<<20 || d.Apps[0].Resources.MemoryMib != 256 {
		t.Fatal(d)
	}
	requestID := vol.LocalResize.RequestID
	resize(4)
	d, _ = desired(t, h, token)
	if d.Apps[0].Volume.LocalResize.RequestID != requestID {
		t.Fatal("retry replaced request")
	}
	wantError(t, h.Op(admin, "placement.clear", map[string]any{"app": id}), 409, dropapi.CodeDiskLocked)
	// The pending 4× reservation already consumes the available 1024 MiB.
	wantError(t, h.Op(admin, "placement.set", map[string]any{"app": other, "node": "resize-node"}), 409, dropapi.CodeNodeTooSmall)
	receipt := func(rid, outcome string, mib int) {
		t.Helper()
		r := appReport(d.Apps[0].AppID, d.Apps[0].DeploymentID, "running")
		r["localResize"] = map[string]any{"outcome": outcome, "requestId": rid, "sizeBytes": int64(mib) << 20, "deploymentId": d.Apps[0].DeploymentID}
		body["apps"] = []map[string]any{r}
		submit()
	}
	receipt("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "applied", 8192)
	receipt(requestID, "applied", 2048)
	if appRecord(t, h, id).GetInt("disk_mib") != 2048 {
		t.Fatal("unmatched receipt committed")
	}
	receipt(requestID, "refused", 2048)
	if result := h.MustOp(user, "app.get", map[string]any{"app": id})["app"].(map[string]any); result["disk_resize"].(map[string]any)["outcome"] != "refused" || result["deployment_seq"] != sourceSeq {
		t.Fatal(result)
	}
	resize(4)
	d, _ = desired(t, h, token)
	nextID := d.Apps[0].Volume.LocalResize.RequestID
	if nextID == requestID {
		t.Fatal("new attempt reused refused ID")
	}
	receipt(nextID, "applied", 8192)
	receipt(nextID, "applied", 8192)
	d, _ = desired(t, h, token)
	if d.Apps[0].Volume.LocalResize != nil || d.Apps[0].Volume.SizeBytes != 8192<<20 || d.Apps[0].Resources.MemoryMib != 1024 {
		t.Fatal(d)
	}
	if got := appRecord(t, h, id).GetInt("deployment_seq"); got != int(sourceSeq.(float64))+1 {
		t.Fatalf("duplicate receipt bumped sequence: %d", got)
	}
}

func TestAutoScaleLocalDiskAt80PercentAndAppDetailMetrics(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{Usage: true})
	admin := h.Token(h.Owner())
	userRec, user := h.User("autoscale@example.test", "developer")
	id := deployedApp(t, h, user, "autoscaled", 1)
	a := appRecord(t, h, id)
	a.Set("official_product", "atlas")
	a.Set("memory_mib", 512)
	a.Set("disk_mib", 4096)
	a.Set("vcpu", 1)
	if err := h.App.Save(a); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	dropserver.SetAgentClock(h.App, func() time.Time { return now })

	n := h.MustOp(admin, "node.create", map[string]any{"name": "auto-node", "host_id": hostA})
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "auto-node", "pool": "shared"})
	_, token := h.NodeLogin("auto-node", n["password"].(string))

	sendReport := func(apps []map[string]any) {
		t.Helper()
		body := reportOf(hostA, apps...)
		host := body["nibrunner"].(map[string]any)
		host["reportedAt"] = now.Format(time.RFC3339)
		host["versions"].(map[string]any)["localVolumeResize"] = true
		host["versions"].(map[string]any)["cpuQuarterQuota"] = true
		host["allocatable"].(map[string]any)["memoryMib"] = 4096
		host["capacity"].(map[string]any)["memoryMib"] = 4096
		if code, res := report(t, h, token, body); code != 200 {
			t.Fatalf("report %d: %s", code, res)
		}
	}
	sendReport(nil)
	h.MustOp(admin, "placement.set", map[string]any{"node": "auto-node", "app": id})
	nib := appRecord(t, h, id).GetString("nib_app_id")
	dep := func() string { return nib + "-dep-" + appRecord(t, h, id).GetString("deployment_seq") }

	// 1) At 79% disk usage: NO auto-scale, but app.get exposes volume_usage, credits, and s3_summary.
	total4GiB := int64(4096) << 20
	used79 := (total4GiB * 79) / 100
	r := appReport(nib, dep(), "running")
	r["volumeUsage"] = map[string]any{"totalBytes": total4GiB, "usedBytes": used79, "measuredAt": now.Format(time.RFC3339Nano)}
	r["usage"] = map[string]any{
		"deploymentId": dep(), "seq": 1,
		"counters": map[string]any{"readRequests": 2, "writeRequests": 10, "listRequests": 1, "deleteRequests": 0, "rejectedRequests": 0, "bytesIn": 123456, "bytesOut": 65432},
	}
	sendReport([]map[string]any{r})

	detail := h.MustOp(user, "app.get", map[string]any{"app": id})
	appOut := detail["app"].(map[string]any)
	if appOut["disk_resize"] != nil {
		t.Fatalf("79%% should not trigger auto-resize: %+v", appOut["disk_resize"])
	}
	if appOut["volume_usage"] == nil {
		t.Fatalf("expected volume_usage in app.get: %+v", appOut)
	}
	if detail["credits"] == nil || detail["s3_summary"] == nil {
		t.Fatalf("expected credits and s3_summary in app.get: %+v", detail)
	}
	s3Sum := detail["s3_summary"].(map[string]any)
	if int64(num(s3Sum["live_bytes_in_today"])) != 123456 || int64(num(s3Sum["live_bytes_out_today"])) != 65432 {
		t.Fatalf("unexpected s3_summary live counters: %+v", s3Sum)
	}

	// 2) At 82% disk usage: automatically triggers 2x -> 3x resize and bumps desired_seq.
	now = now.Add(time.Minute)
	used82 := (total4GiB * 82) / 100
	r = appReport(nib, dep(), "running")
	r["volumeUsage"] = map[string]any{"totalBytes": total4GiB, "usedBytes": used82, "measuredAt": now.Format(time.RFC3339Nano)}
	sendReport([]map[string]any{r})

	detail = h.MustOp(user, "app.get", map[string]any{"app": id})
	appOut = detail["app"].(map[string]any)
	dr, ok := appOut["disk_resize"].(map[string]any)
	if !ok || dr["outcome"] != "pending" || dr["auto"] != true || num(dr["multiplier"]) != 3 || num(dr["from_multiplier"]) != 2 || num(dr["used_percent"]) != 82 {
		t.Fatalf("expected pending auto disk_resize 2x->3x at 82%%, got %+v", appOut["disk_resize"])
	}
	d, _ := desired(t, h, token)
	if d.Apps[0].Volume.LocalResize == nil || d.Apps[0].Volume.SizeBytes != 6144<<20 {
		t.Fatalf("expected 6 GiB LocalResize in desired, got %+v", d.Apps[0].Volume)
	}
	reqID := d.Apps[0].Volume.LocalResize.RequestID

	// 3) Node confirms applied receipt: tier becomes 3x (768 MiB / 6 GiB), auto_resize banner metadata populated.
	now = now.Add(time.Minute)
	r = appReport(nib, dep(), "running")
	r["localResize"] = map[string]any{"outcome": "applied", "requestId": reqID, "sizeBytes": int64(6144) << 20, "deploymentId": dep()}
	sendReport([]map[string]any{r})

	detail = h.MustOp(user, "app.get", map[string]any{"app": id})
	appOut = detail["app"].(map[string]any)
	if num(appOut["disk_mib"]) != 6144 || num(appOut["memory_mib"]) != 768 || appOut["disk_resize"] != nil {
		t.Fatalf("expected applied 3x tier, got %+v", appOut)
	}
	ar, ok := appOut["auto_resize"].(map[string]any)
	if !ok || num(ar["from_multiplier"]) != 2 || num(ar["to_multiplier"]) != 3 || num(ar["used_percent"]) != 82 {
		t.Fatalf("expected auto_resize banner info, got %+v", appOut["auto_resize"])
	}

	// 4) Refused auto-resize respects 1-hour cooldown before retrying.
	now = now.Add(time.Minute)
	total6GiB := int64(6144) << 20
	used85 := (total6GiB * 85) / 100
	r = appReport(nib, dep(), "running")
	r["volumeUsage"] = map[string]any{"totalBytes": total6GiB, "usedBytes": used85, "measuredAt": now.Format(time.RFC3339Nano)}
	sendReport([]map[string]any{r})
	d, _ = desired(t, h, token)
	req2 := d.Apps[0].Volume.LocalResize.RequestID

	now = now.Add(time.Minute)
	r = appReport(nib, dep(), "running")
	r["localResize"] = map[string]any{"outcome": "refused", "requestId": req2, "sizeBytes": total6GiB, "deploymentId": dep()}
	sendReport([]map[string]any{r})

	// 5 minutes later: still in cooldown, must NOT re-trigger pending resize.
	now = now.Add(5 * time.Minute)
	r = appReport(nib, dep(), "running")
	r["volumeUsage"] = map[string]any{"totalBytes": total6GiB, "usedBytes": used85 + 1024, "measuredAt": now.Format(time.RFC3339Nano)}
	sendReport([]map[string]any{r})
	detail = h.MustOp(user, "app.get", map[string]any{"app": id})
	if detail["app"].(map[string]any)["disk_resize"].(map[string]any)["outcome"] != "refused" {
		t.Fatalf("expected refused cooldown to hold, got %+v", detail["app"].(map[string]any)["disk_resize"])
	}

	// 5) Blocked account must NOT auto-scale even after cooldown passes.
	if res := h.Op(admin, "billing.adjust", map[string]any{"account": userRec.Id, "target_microcredits": -500_000_000}, "block-autoscale"); res.Status != 200 {
		t.Fatalf("block user: %d", res.Status)
	}
	now = now.Add(2 * time.Hour)
	r = appReport(nib, dep(), "running")
	r["volumeUsage"] = map[string]any{"totalBytes": total6GiB, "usedBytes": used85 + 2048, "measuredAt": now.Format(time.RFC3339Nano)}
	sendReport([]map[string]any{r})
	detail = h.MustOp(user, "app.get", map[string]any{"app": id})
	if detail["app"].(map[string]any)["disk_resize"].(map[string]any)["outcome"] != "refused" {
		t.Fatalf("blocked account should not auto-scale, got %+v", detail["app"].(map[string]any)["disk_resize"])
	}
}
