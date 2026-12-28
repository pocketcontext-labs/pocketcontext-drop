package dropserver_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func TestPresignedBackupsAndUnifiedSchedules(t *testing.T) {
	presigned, err := awsx.StartPresignedFakeBackupStore(awsx.NewMemBlobStore())
	if err != nil {
		t.Fatal(err)
	}
	defer presigned.Close()

	sock := filepath.Join(t.TempDir(), "probe.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	h := droptest.NewHosted(t, droptest.Options{
		Backups:     presigned,
		ProbeSocket: sock,
	})
	admin := h.Token(h.Owner())
	nodeRes := h.MustOp(admin, "node.create", map[string]any{"name": "sched-node", "host_id": hostA})
	nodeID := nodeRes["node"].(map[string]any)["id"].(string)
	_, nodeToken := h.NodeLogin("sched-node", nodeRes["password"].(string))
	ready := reportOf(hostA)
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["vcpuCount"] = 8
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
	if code, body := report(t, h, nodeToken, ready); code != 200 {
		t.Fatalf("node report: %d %s", code, body)
	}

	foreignRes := h.MustOp(admin, "node.create", map[string]any{"name": "other-sched-node", "host_id": hostB})
	_, foreignNodeToken := h.NodeLogin("other-sched-node", foreignRes["password"].(string))

	// Publish an official non-Crew product ("atlas") declaring BOTH platform_backup_v1 and cron_webhook_v1!
	manifest := `{"schema":"drop.manifest/v1","app":"atlas","version":"1.0.0","http_port":8080,"hook_port":8081,"health":"tcp","hooks":["suspend","resume","terminate"],"requires":["persistent_volume"],"optional":["platform_backup_v1","cron_webhook_v1"],"minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":1024}}`
	body := droptest.ELF(4096, 42)
	sumBin := sha256.Sum256(body)
	digest := hex.EncodeToString(sumBin[:])
	upPath := h.MustOp(admin, "catalog.upload", map[string]any{
		"product":    "atlas",
		"version":    "1.0.0",
		"commit_url": "https://github.com/example/atlas/commit/" + digest[:40],
	})["path"].(string)
	probeDone := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			probeDone <- err
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		if _, err = r.ReadString('\n'); err == nil {
			_, err = io.CopyN(io.Discard, r, int64(len(body)))
		}
		if err == nil {
			err = json.NewEncoder(c).Encode(map[string]any{"outcome": "success", "manifest": json.RawMessage(manifest)})
		}
		probeDone <- err
	}()
	if res := h.Upload(upPath, body); res.Code != 200 {
		t.Fatal(res.Code, res.Body.String())
	}
	if err := <-probeDone; err != nil {
		t.Fatal(err)
	}
	h.MustOp(admin, "catalog.publish", map[string]any{"sha256": digest})

	_, alice := h.User("alice-sched@example.test", "user")
	_, bob := h.User("bob-sched@example.test", "user")

	// Fund Alice so she can enable backups and use 1-minute schedules.
	if r := h.Op(alice, "billing.buy", nil, "fund-sched"); r.Status != 200 {
		t.Fatal(r.Raw)
	}

	installed := h.MustOp(alice, "catalog.install", map[string]any{"product": "atlas", "name": "My Atlas"})
	app := installed["app"].(map[string]any)
	appID := app["id"].(string)
	// Mark official_installed healthy so backup capture is allowed.
	if _, err := h.App.DB().NewQuery("UPDATE apps SET official_installed={:d} WHERE id={:a}").
		Bind(dbx.Params{"d": digest, "a": appID}).Execute(); err != nil {
		t.Fatal(err)
	}

	// 1. Custom cron expression & timezone on backup.configure for non-Crew app (Atlas!).
	h.MustOp(alice, "backup.configure", map[string]any{
		"app":       appID,
		"enabled":   true,
		"cron_expr": "15 3 * * *",
		"timezone":  "Europe/Rome",
	})
	blist := h.MustOp(alice, "backup.list", nil)
	policies := blist["policies"].([]any)
	if len(policies) != 1 || policies[0].(map[string]any)["cron_expr"] != "15 3 * * *" || policies[0].(map[string]any)["timezone"] != "Europe/Rome" {
		t.Fatalf("unexpected backup policies: %+v", policies)
	}

	// 2. Direct presigned S3 backup capture via /api/drop/agent/jobs.
	capture := h.MustOp(alice, "backup.create", map[string]any{"app": appID})
	backupID := capture["backup"].(string)
	jobID := capture["job"].(string)

	// Verify node.job_seq bumped for SSE wakeup.
	nodeRec, err := h.App.FindRecordById("nodes", nodeID)
	if err != nil || nodeRec.GetInt("job_seq") < 1 {
		t.Fatalf("expected node.job_seq >= 1, got %d (%v)", nodeRec.GetInt("job_seq"), err)
	}

	// Foreign node sees zero jobs and cannot get upload URL.
	if w := h.Request("GET", dropapi.AgentJobsRoute, foreignNodeToken, ""); w.Code != 200 || strings.Contains(w.Body.String(), jobID) {
		t.Fatalf("foreign node jobs leak: %d %s", w.Code, w.Body.String())
	}
	if w := h.Request("POST", dropapi.AgentJobsRoute+"/"+jobID+"/upload-url", foreignNodeToken, `{"bytes":10,"sha256":"`+digest+`"}`); w.Code != 404 {
		t.Fatalf("foreign node upload-url: %d", w.Code)
	}

	// Assigned node fetches unified jobs.
	w := h.Request("GET", dropapi.AgentJobsRoute, nodeToken, "")
	if w.Code != 200 {
		t.Fatalf("GET agent/jobs: %d %s", w.Code, w.Body.String())
	}
	var jobsResp dropapi.AgentJobsResult
	if err := json.Unmarshal(w.Body.Bytes(), &jobsResp); err != nil || len(jobsResp.Jobs) != 1 || jobsResp.Jobs[0].Kind != "backup_capture" || jobsResp.Jobs[0].MaxBytes <= 90<<20 {
		t.Fatalf("unexpected jobs response: %+v (%v)", jobsResp, err)
	}

	// Request presigned PUT URL and upload directly to fake S3.
	archiveBytes := []byte("PK\x03\x04direct-presigned-s3-archive-payload")
	sum := sha256.Sum256(archiveBytes)
	archiveSHA := hex.EncodeToString(sum[:])

	upBody, _ := json.Marshal(dropapi.AgentJobUploadURLInput{Bytes: int64(len(archiveBytes)), SHA256: archiveSHA})
	w = h.Request("POST", dropapi.AgentJobsRoute+"/"+jobID+"/upload-url", nodeToken, string(upBody))
	if w.Code != 200 {
		t.Fatalf("upload-url: %d %s", w.Code, w.Body.String())
	}
	var upURL dropapi.AgentJobURLResult
	if err := json.Unmarshal(w.Body.Bytes(), &upURL); err != nil || upURL.URL == "" {
		t.Fatalf("decode upload-url: %v %+v", err, upURL)
	}
	req, _ := http.NewRequest(upURL.Method, upURL.URL, bytes.NewReader(archiveBytes))
	for k, v := range upURL.Headers {
		req.Header.Set(k, v)
	}
	s3Resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	s3Resp.Body.Close()
	if s3Resp.StatusCode != 200 {
		t.Fatalf("direct S3 PUT status = %d", s3Resp.StatusCode)
	}

	// Report capture completion; control plane verifies authoritative HeadObject!
	resBody, _ := json.Marshal(dropapi.AgentJobResult{Success: true, Bytes: int64(len(archiveBytes)), SHA256: archiveSHA})
	w = h.Request("POST", dropapi.AgentJobsRoute+"/"+jobID+"/result", nodeToken, string(resBody))
	if w.Code != http.StatusNoContent {
		t.Fatalf("capture result: %d %s", w.Code, w.Body.String())
	}

	// 3. Owner download: ?presign=1 returns JSON URL; default returns 303 redirect to S3.
	w = h.Request("GET", dropapi.BackupDownloadPrefix+backupID+"/download?presign=1", alice, "")
	if w.Code != 200 {
		t.Fatalf("owner presign=1 download: %d %s", w.Code, w.Body.String())
	}
	var dlJSON struct {
		URL      string `json:"url"`
		Filename string `json:"filename"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &dlJSON); err != nil || dlJSON.URL == "" {
		t.Fatalf("invalid presign=1 JSON: %v %s", err, w.Body.String())
	}
	dlResp, err := http.Get(dlJSON.URL)
	if err != nil {
		t.Fatal(err)
	}
	gotArchive, _ := io.ReadAll(dlResp.Body)
	dlResp.Body.Close()
	if dlResp.StatusCode != 200 || !bytes.Equal(gotArchive, archiveBytes) {
		t.Fatalf("direct owner S3 download mismatch: %d %q", dlResp.StatusCode, gotArchive)
	}
	// Default download redirects 303 to S3.
	w = h.Request("GET", dropapi.BackupDownloadPrefix+backupID+"/download", alice, "")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") == "" {
		t.Fatalf("expected 303 redirect, got %d loc=%q", w.Code, w.Header().Get("Location"))
	}
	// Bob is rejected.
	if w := h.Request("GET", dropapi.BackupDownloadPrefix+backupID+"/download?presign=1", bob, ""); w.Code != 404 {
		t.Fatalf("foreign owner download: %d", w.Code)
	}

	// 3b. backup.download_link op with presigned S3 store: returns direct signed URL,
	// fetches exact archive bytes without Drop auth headers, enforces OnceResult,
	// isolates tenants, and keeps signed URL/signature out of events and op_keys.
	wantError(t, h.Op(bob, "backup.download_link", map[string]any{"backup": backupID}), 404, dropapi.CodeNotFound)
	wantError(t, h.Op(admin, "backup.download_link", map[string]any{"backup": backupID}), 403, dropapi.CodeForbidden)
	dlOp := h.Op(alice, "backup.download_link", map[string]any{"backup": backupID}, "presigned-dl-once")
	if dlOp.Status != 200 {
		t.Fatalf("presigned backup.download_link: %d %s", dlOp.Status, dlOp.Raw)
	}
	wantError(t, h.Op(alice, "backup.download_link", map[string]any{"backup": backupID}, "presigned-dl-once"), 409, dropapi.CodeIdempotencyNoResult)
	dlRes := dlOp.Result
	wantFile := "backup-" + backupID + ".zip"
	if dlRes["backup"] != backupID || dlRes["method"] != http.MethodGet || dlRes["filename"] != wantFile ||
		dlRes["bytes"] != float64(len(archiveBytes)) || dlRes["sha256"] != archiveSHA {
		t.Fatalf("unexpected presigned backup.download_link result: %+v", dlRes)
	}
	if _, err := time.Parse(time.RFC3339, dlRes["expires_at"].(string)); err != nil {
		t.Fatalf("invalid presigned expires_at: %v", err)
	}
	signedURL, _ := dlRes["url"].(string)
	if signedURL == "" || !strings.Contains(signedURL, "sig=") {
		t.Fatalf("expected presigned S3 URL, got %q", signedURL)
	}
	opDLResp, err := http.Get(signedURL)
	if err != nil {
		t.Fatal(err)
	}
	opDLBytes, _ := io.ReadAll(opDLResp.Body)
	opDLResp.Body.Close()
	opDLSum := sha256.Sum256(opDLBytes)
	if opDLResp.StatusCode != 200 || !bytes.Equal(opDLBytes, archiveBytes) || hex.EncodeToString(opDLSum[:]) != archiveSHA {
		t.Fatalf("presigned backup.download_link fetch mismatch: status=%d sha=%s", opDLResp.StatusCode, hex.EncodeToString(opDLSum[:]))
	}
	// Audit & idempotency hygiene: neither events nor op_keys may contain the signed URL or signature.
	parsedSigned, _ := url.Parse(signedURL)
	sigParam := parsedSigned.Query().Get("sig")
	var evRows []string
	if err := h.App.DB().NewQuery("SELECT CAST(detail AS TEXT) FROM events WHERE action='backup.download_link'").Column(&evRows); err != nil || len(evRows) != 1 {
		t.Fatalf("expected 1 backup.download_link event, got %v %v", evRows, err)
	}
	if strings.Contains(evRows[0], signedURL) || (sigParam != "" && strings.Contains(evRows[0], sigParam)) {
		t.Fatalf("backup.download_link event leaked presigned URL/sig: %s", evRows[0])
	}
	var keyRows []string
	if err := h.App.DB().NewQuery("SELECT CAST(result AS TEXT) FROM op_keys WHERE op='backup.download_link'").Column(&keyRows); err != nil || len(keyRows) != 1 {
		t.Fatalf("expected 1 backup.download_link op_keys row, got %v %v", keyRows, err)
	}
	if strings.Contains(keyRows[0], signedURL) || (sigParam != "" && strings.Contains(keyRows[0], sigParam)) {
		t.Fatalf("op_keys leaked presigned URL/sig: %s", keyRows[0])
	}

	// 4. Direct presigned S3 restore via /api/drop/agent/jobs/{job}/download-url.
	restored := h.MustOp(alice, "backup.restore", map[string]any{"backup": backupID, "same_app": app["slug"]})
	restoreJob := restored["job"].(string)
	w = h.Request("POST", dropapi.AgentJobsRoute+"/"+restoreJob+"/download-url", nodeToken, "")
	if w.Code != 200 {
		t.Fatalf("download-url: %d %s", w.Code, w.Body.String())
	}
	var dlURL dropapi.AgentJobURLResult
	if err := json.Unmarshal(w.Body.Bytes(), &dlURL); err != nil || dlURL.URL == "" {
		t.Fatalf("decode download-url: %v", err)
	}
	rResp, err := http.Get(dlURL.URL)
	if err != nil {
		t.Fatal(err)
	}
	rBytes, _ := io.ReadAll(rResp.Body)
	rResp.Body.Close()
	if !bytes.Equal(rBytes, archiveBytes) {
		t.Fatalf("restore S3 payload mismatch")
	}
	if w := h.Request("POST", dropapi.AgentJobsRoute+"/"+restoreJob+"/result", nodeToken, `{"success":true}`); w.Code != http.StatusNoContent {
		t.Fatalf("restore result: %d %s", w.Code, w.Body.String())
	}

	// 5. Cron webhook schedules: CRUD, isolation, manual trigger, scheduled dispatch, completion!
	wantError(t, h.Op(bob, "schedule.create", map[string]any{"app": appID, "name": "cleanup", "cron_expr": "*/5 * * * *"}), 404, dropapi.CodeNotFound)
	created := h.MustOp(alice, "schedule.create", map[string]any{
		"app":         appID,
		"name":        "nightly-cleanup",
		"cron_expr":   "0 2 * * *",
		"timezone":    "Europe/Rome",
		"job":         "cleanup",
		"params":      map[string]any{"dry_run": false},
		"timeout_sec": 90,
	})
	schedID := created["id"].(string)

	// Manual trigger ("Run now").
	ran := h.MustOp(alice, "schedule.run", map[string]any{"schedule": schedID})
	cronJobID := ran["job"].(string)
	// No overlap while pending.
	wantError(t, h.Op(alice, "schedule.run", map[string]any{"schedule": schedID}), 409, "schedule_busy")

	// Node sees the cron job on GET /api/drop/agent/jobs.
	w = h.Request("GET", dropapi.AgentJobsRoute, nodeToken, "")
	if w.Code != 200 {
		t.Fatalf("GET agent/jobs cron: %d", w.Code)
	}
	jobsResp = dropapi.AgentJobsResult{}
	if err := json.Unmarshal(w.Body.Bytes(), &jobsResp); err != nil || len(jobsResp.Jobs) != 1 || jobsResp.Jobs[0].Kind != "cron" || jobsResp.Jobs[0].ID != cronJobID || jobsResp.Jobs[0].JobName != "cleanup" {
		t.Fatalf("unexpected cron job: %+v (%v)", jobsResp, err)
	}

	// Node completes the cron job.
	if w := h.Request("POST", dropapi.AgentJobsRoute+"/"+cronJobID+"/result", nodeToken, `{"success":true,"status_code":200,"duration_ms":42}`); w.Code != http.StatusNoContent {
		t.Fatalf("cron result: %d %s", w.Code, w.Body.String())
	}

	// Scheduled dispatch via maintainSchedules.
	now := time.Now()
	if _, err := h.App.DB().NewQuery("UPDATE drop_schedules SET next_at={:t} WHERE id={:id}").Bind(dbx.Params{"t": now.Unix(), "id": schedID}).Execute(); err != nil {
		t.Fatal(err)
	}
	if err := dropserver.MaintainSchedulesForTest(context.Background(), h.App, now); err != nil {
		t.Fatal(err)
	}
	slist := h.MustOp(alice, "schedule.list", map[string]any{"app": appID})
	if runs := slist["runs"].([]any); len(runs) != 2 {
		t.Fatalf("expected 2 cron runs (manual + scheduled), got %d: %+v", len(runs), runs)
	}
	// Bob cannot read, update, run, or delete Alice's schedule.
	wantError(t, h.Op(bob, "schedule.update", map[string]any{"schedule": schedID, "enabled": false}), 404, dropapi.CodeNotFound)
	wantError(t, h.Op(bob, "schedule.run", map[string]any{"schedule": schedID}), 404, dropapi.CodeNotFound)
	wantError(t, h.Op(bob, "schedule.delete", map[string]any{"schedule": schedID}), 404, dropapi.CodeNotFound)

	// Alice updates and deletes her schedule.
	h.MustOp(alice, "schedule.update", map[string]any{"schedule": schedID, "enabled": false})
	h.MustOp(alice, "schedule.delete", map[string]any{"schedule": schedID})
	if len(h.MustOp(alice, "schedule.list", map[string]any{"app": appID})["schedules"].([]any)) != 0 {
		t.Fatal("deleted schedule still present")
	}
}

func TestNodeDelegatedCronSchedulingAndIsolation(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "probe.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: sock})
	admin := h.Token(h.Owner())
	nodeRes := h.MustOp(admin, "node.create", map[string]any{"name": "local-cron-node", "host_id": hostA})
	_, nodeToken := h.NodeLogin("local-cron-node", nodeRes["password"].(string))

	foreignRes := h.MustOp(admin, "node.create", map[string]any{"name": "foreign-cron-node", "host_id": hostB})
	_, foreignToken := h.NodeLogin("foreign-cron-node", foreignRes["password"].(string))

	// First report WITHOUT nodeScheduler, then upgrade node to advertise nodeScheduler=true.
	ready := reportOf(hostA)
	ready["nibrunner"].(map[string]any)["allocatable"].(map[string]any)["vcpuCount"] = 8
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
	if code, body := report(t, h, nodeToken, ready); code != 200 {
		t.Fatalf("initial report: %d %s", code, body)
	}

	manifest := `{"schema":"drop.manifest/v1","app":"atlas","version":"1.0.0","http_port":8080,"hook_port":8081,"health":"tcp","hooks":["suspend","resume","terminate"],"requires":["persistent_volume"],"optional":["cron_webhook_v1"],"minimum":{"memory_mib":256,"cpu_quarters":1,"disk_mib":1024}}`
	bin := droptest.ELF(4096, 77)
	sumBin := sha256.Sum256(bin)
	digest := hex.EncodeToString(sumBin[:])
	upPath := h.MustOp(admin, "catalog.upload", map[string]any{
		"product":    "atlas",
		"version":    "1.0.0",
		"commit_url": "https://github.com/example/atlas/commit/" + digest[:40],
	})["path"].(string)
	probeDone := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			probeDone <- err
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		if _, err = r.ReadString('\n'); err == nil {
			_, err = io.CopyN(io.Discard, r, int64(len(bin)))
		}
		if err == nil {
			err = json.NewEncoder(c).Encode(map[string]any{"outcome": "success", "manifest": json.RawMessage(manifest)})
		}
		probeDone <- err
	}()
	if res := h.Upload(upPath, bin); res.Code != 200 {
		t.Fatal(res.Code, res.Body.String())
	}
	if err := <-probeDone; err != nil {
		t.Fatal(err)
	}
	h.MustOp(admin, "catalog.publish", map[string]any{"sha256": digest})

	_, alice := h.User("alice-local-cron@example.test", "user")
	if r := h.Op(alice, "billing.buy", nil, "fund-local-cron"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	installed := h.MustOp(alice, "catalog.install", map[string]any{"product": "atlas", "name": "Cron App"})
	appID := installed["app"].(map[string]any)["id"].(string)
	nibAppID := "d-" + appID

	created := h.MustOp(alice, "schedule.create", map[string]any{
		"app":         appID,
		"name":        "minute-sync",
		"cron_expr":   "* * * * *",
		"timezone":    "Europe/Rome",
		"job":         "sync",
		"params":      map[string]any{"limit": 25},
		"timeout_sec": 45,
	})
	schedID := created["id"].(string)

	// Before advertising nodeScheduler, desired document omits schedules.
	w := h.Request("GET", dropapi.AgentDesiredRoute, nodeToken, "")
	if w.Code != 200 {
		t.Fatalf("GET desired before capability: %d %s", w.Code, w.Body.String())
	}
	var before dropapi.Desired
	if err := json.Unmarshal(w.Body.Bytes(), &before); err != nil {
		t.Fatal(err)
	}
	if len(before.Apps) != 1 || len(before.Apps[0].Schedules) != 0 {
		t.Fatalf("expected 0 schedules before nodeScheduler capability, got %+v", before.Apps)
	}

	// Advertise nodeScheduler=true -> desired_seq bumps and desired document carries the schedule!
	ready["nibrunner"].(map[string]any)["versions"].(map[string]any)[dropapi.NodeSchedulerCapability] = true
	code, repBody := report(t, h, nodeToken, ready)
	if code != 200 {
		t.Fatalf("capability report: %d %+v", code, repBody)
	}
	gotSeq := int64(repBody["desiredSeq"].(float64))
	if gotSeq <= before.DesiredSeq {
		t.Fatalf("expected desiredSeq bump on nodeScheduler capability, got %d <= %d", gotSeq, before.DesiredSeq)
	}

	w = h.Request("GET", dropapi.AgentDesiredRoute, nodeToken, "")
	if w.Code != 200 {
		t.Fatalf("GET desired with nodeScheduler: %d %s", w.Code, w.Body.String())
	}
	var after dropapi.Desired
	if err := json.Unmarshal(w.Body.Bytes(), &after); err != nil {
		t.Fatal(err)
	}
	if len(after.Apps) != 1 || len(after.Apps[0].Schedules) != 1 {
		t.Fatalf("expected 1 synced schedule, got %+v", after.Apps)
	}
	gotSched := after.Apps[0].Schedules[0]
	if gotSched.ID != schedID || gotSched.CronExpr != "* * * * *" || gotSched.Timezone != "Europe/Rome" || gotSched.JobName != "sync" || gotSched.TimeoutSec != 45 {
		t.Fatalf("unexpected synced schedule: %+v", gotSched)
	}

	// Central maintainSchedules MUST skip this app because the node owns scheduling!
	now := time.Now()
	if _, err := h.App.DB().NewQuery("UPDATE drop_schedules SET next_at={:t} WHERE id={:id}").Bind(dbx.Params{"t": now.Unix() - 10, "id": schedID}).Execute(); err != nil {
		t.Fatal(err)
	}
	if err := dropserver.MaintainSchedulesForTest(context.Background(), h.App, now); err != nil {
		t.Fatal(err)
	}
	if runs := h.MustOp(alice, "schedule.list", map[string]any{"app": appID})["runs"].([]any); len(runs) != 0 {
		t.Fatalf("central maintainSchedules should skip nodeScheduler nodes, got %d runs", len(runs))
	}

	// Foreign node cannot submit a CronReceipt for N1's schedule!
	receipt := dropapi.CronReceipt{
		ID:           "localrun0000001",
		ScheduleID:   schedID,
		AppID:        nibAppID,
		DeploymentID: after.Apps[0].DeploymentID,
		JobName:      "sync",
		ScheduledAt:  now.Unix() - 5,
		FinishedAt:   now.Unix() - 4,
		Success:      true,
		StatusCode:   200,
		DurationMs:   87,
	}
	foreignRep := reportOf(hostB)
	foreignRep["cronReceipts"] = []dropapi.CronReceipt{receipt}
	if code, body := report(t, h, foreignToken, foreignRep); code != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign node cron receipt, got %d %s", code, body)
	}

	// Assigned node submits the CronReceipt -> accepted, recorded, and idempotent on retry!
	ready["cronReceipts"] = []dropapi.CronReceipt{receipt}
	code, repBody = report(t, h, nodeToken, ready)
	if code != 200 {
		t.Fatalf("node cron receipt report: %d %+v", code, repBody)
	}
	acked, _ := repBody["acceptedCronReceipts"].([]any)
	if len(acked) != 1 || acked[0] != "localrun0000001" {
		t.Fatalf("unexpected acceptedCronReceipts: %+v", repBody["acceptedCronReceipts"])
	}
	// Duplicate retry must stay idempotent and still ack.
	code, repBody = report(t, h, nodeToken, ready)
	if code != 200 {
		t.Fatalf("duplicate cron receipt report: %d %+v", code, repBody)
	}
	slist := h.MustOp(alice, "schedule.list", map[string]any{"app": appID})
	runs := slist["runs"].([]any)
	if len(runs) != 1 || runs[0].(map[string]any)["id"] != "localrun0000001" || runs[0].(map[string]any)["state"] != "complete" {
		t.Fatalf("unexpected reconciled runs: %+v", runs)
	}
	schedRow := slist["schedules"].([]any)[0].(map[string]any)
	if schedRow["last_status"] != "complete" {
		t.Fatalf("expected last_status=complete, got %+v", schedRow)
	}

	// Disabling the schedule removes it from desired document.
	h.MustOp(alice, "schedule.update", map[string]any{"schedule": schedID, "enabled": false})
	w = h.Request("GET", dropapi.AgentDesiredRoute, nodeToken, "")
	var disabled dropapi.Desired
	if err := json.Unmarshal(w.Body.Bytes(), &disabled); err != nil {
		t.Fatal(err)
	}
	if len(disabled.Apps[0].Schedules) != 0 {
		t.Fatalf("disabled schedule still in desired: %+v", disabled.Apps[0].Schedules)
	}

	// Deleting the schedule while node was offline still cleanly acks a late receipt from the owning node.
	h.MustOp(alice, "schedule.delete", map[string]any{"schedule": schedID})
	late := receipt
	late.ID = "localrun0000002"
	ready["cronReceipts"] = []dropapi.CronReceipt{late}
	code, repBody = report(t, h, nodeToken, ready)
	if code != 200 {
		t.Fatalf("late receipt after delete: %d %+v", code, repBody)
	}
	acked, _ = repBody["acceptedCronReceipts"].([]any)
	if len(acked) != 1 || acked[0] != "localrun0000002" {
		t.Fatalf("expected late receipt ack after delete, got %+v", repBody["acceptedCronReceipts"])
	}
}

func TestLocalBackupPresignOnlyStreamsBrowserDownloads(t *testing.T) {
	presigned, err := awsx.StartPresignedFakeBackupStore(awsx.NewMemBlobStore())
	if err != nil {
		t.Fatal(err)
	}
	defer presigned.Close()

	sock := filepath.Join(t.TempDir(), "probe.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: sock})
	dropserver.SetServices(h.App, dropserver.Services{
		Releases:               h.Releases,
		Secrets:                h.Secrets,
		Backups:                presigned,
		LocalBackupPresignOnly: true,
		ProbeSocket:            sock,
		AppDomain:              droptest.AppDomain,
		BillingMode:            dropapi.BillingModeMetered,
	})
	admin := h.Token(h.Owner())
	_, alice := h.User("localbackup@example.test", "user")
	_, _, nodeToken := h.Node("local-backup-node", hostA)
	hb := reportOf(hostA)
	hb["nibrunner"].(map[string]any)["versions"].(map[string]any)["cpuQuarterQuota"] = true
	if code, reply := report(t, h, nodeToken, hb); code != 200 {
		t.Fatal(code, reply)
	}

	rawManifest, _ := json.Marshal(map[string]any{
		"schema": "drop.manifest/v1", "app": "forms", "version": "0.5.7",
		"http_port": 8080, "hook_port": 8081, "health": "tcp",
		"hooks":    []string{"suspend", "resume", "terminate"},
		"requires": []string{"persistent_volume", "verified_owner_email", "sign_in_email"},
		"optional": []string{"s3_replica", "platform_backup_v1"},
		"minimum":  map[string]any{"cpu_quarters": 1, "memory_mib": 256, "disk_mib": 2048},
	})
	digest := stageOfficialManifest(t, h, ln, admin, "forms", "0.5.7", droptest.ELF(4096, 81), rawManifest)
	h.MustOp(admin, "catalog.publish", map[string]any{"sha256": digest, "prefix": "forms"})

	app := appOf(t, h.MustOp(alice, "catalog.install", map[string]any{"product": "forms", "name": "Local Forms"}))
	if _, err := h.App.DB().NewQuery("UPDATE apps SET official_installed={:d} WHERE id={:a}").
		Bind(dbx.Params{"d": digest, "a": app["id"]}).Execute(); err != nil {
		t.Fatal(err)
	}

	// Metered backup.list must advertise pricing.metered=true so UIs do not gate on available_microcredits.
	blist := h.MustOp(alice, "backup.list", nil)
	pricing, _ := blist["pricing"].(map[string]any)
	if pricing["metered"] != true {
		t.Fatalf("expected backup.list pricing.metered=true in metered mode, got %+v", pricing)
	}

	// Node agent capture still uses loopback presigned PUT URL.
	created := h.MustOp(alice, "backup.create", map[string]any{"app": app["id"]})
	backupID := created["backup"].(string)
	w := h.Request("GET", dropapi.AgentJobsRoute, nodeToken, "")
	var jobs dropapi.AgentJobsResult
	if err := json.Unmarshal(w.Body.Bytes(), &jobs); err != nil || len(jobs.Jobs) != 1 {
		t.Fatalf("agent jobs: %d %s", w.Code, w.Body.String())
	}
	jobID := jobs.Jobs[0].ID
	archiveBytes := syntheticPortableZip(t, "forms")
	archiveSHA := sha(archiveBytes)
	urlBody, _ := json.Marshal(dropapi.AgentJobUploadURLInput{Bytes: int64(len(archiveBytes)), SHA256: archiveSHA})
	w = h.Request("POST", dropapi.AgentJobsRoute+"/"+jobID+"/upload-url", nodeToken, string(urlBody))
	if w.Code != 200 {
		t.Fatalf("agent upload-url failed: %d %s", w.Code, w.Body.String())
	}
	var signed dropapi.AgentJobURLResult
	if err := json.Unmarshal(w.Body.Bytes(), &signed); err != nil || signed.URL == "" {
		t.Fatalf("bad upload-url: %v %s", err, w.Body.String())
	}
	putReq, _ := http.NewRequest(signed.Method, signed.URL, bytes.NewReader(archiveBytes))
	for k, v := range signed.Headers {
		putReq.Header.Set(k, v)
	}
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil || putResp.StatusCode != 200 {
		t.Fatalf("agent loopback PUT failed: err=%v resp=%v", err, putResp)
	}
	putResp.Body.Close()
	resBody, _ := json.Marshal(dropapi.AgentJobResult{Success: true, Bytes: int64(len(archiveBytes)), SHA256: archiveSHA})
	if w := h.Request("POST", dropapi.AgentJobsRoute+"/"+jobID+"/result", nodeToken, string(resBody)); w.Code != http.StatusNoContent {
		t.Fatalf("capture result: %d %s", w.Code, w.Body.String())
	}

	// Browser download must stream directly instead of returning an unreachable 127.0.0.1 URL.
	req := httptest.NewRequest("GET", "https://"+droptest.Domain+dropapi.BackupDownloadPrefix+backupID+"/download", nil)
	req.TLS = nil
	req.Host = droptest.Domain
	req.RemoteAddr = "198.51.100.10:40000"
	req.Header.Set("Authorization", alice)
	req.Header.Set("Accept", "application/json, application/zip")
	rec := httptest.NewRecorder()
	h.Server.Public().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/zip" || !bytes.Equal(rec.Body.Bytes(), archiveBytes) {
		t.Fatalf("expected streamed zip download, got code=%d ct=%q len=%d", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
	}

	// backup.download_link in LocalBackupPresignOnly mode must issue a Drop-origin
	// tokenized URL instead of an unreachable loopback presigned URL.
	localDL := h.MustOp(alice, "backup.download_link", map[string]any{"backup": backupID})
	localURL, err := url.Parse(localDL["url"].(string))
	if err != nil || strings.Contains(localURL.Host, "127.0.0.1") || !strings.HasPrefix(localURL.Path, dropapi.BackupDownloadLinkRoutePrefix) {
		t.Fatalf("expected Drop-origin tokenized download URL in LocalBackupPresignOnly mode, got %+v (%v)", localDL["url"], err)
	}
	if w := h.Request("GET", localURL.Path, "", ""); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), archiveBytes) {
		t.Fatalf("LocalBackupPresignOnly tokenized download failed: code=%d len=%d", w.Code, w.Body.Len())
	}

	// External import must omit loopback presigned upload and expose proxy_upload.
	began := h.MustOp(alice, "backup.import_begin", map[string]any{"product": "forms", "bytes": len(archiveBytes), "sha256": archiveSHA})
	if _, hasUpload := began["upload"]; hasUpload {
		t.Fatalf("expected no loopback presigned upload in LocalBackupPresignOnly mode, got %+v", began["upload"])
	}
	if _, hasProxy := began["proxy_upload"]; !hasProxy {
		t.Fatalf("expected proxy_upload in import_begin, got %+v", began)
	}
}
