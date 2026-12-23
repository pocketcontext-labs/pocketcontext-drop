package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func TestStageBackupBoundsAndCleanup(t *testing.T) {
	dir := t.TempDir()
	a := Agent{cfg: Config{StateDir: dir}}
	f, digest, size, err := a.stageBackup(strings.NewReader("abc"), 3)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil || string(data) != "abc" || size != 3 || digest != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatal("incorrect staged archive")
	}
	if _, _, _, err = a.stageBackup(strings.NewReader("longer"), 3); !errors.Is(err, errArchiveTooLarge) {
		t.Fatalf("unexpected error %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatal("archive left on disk")
	}
}

func TestAppliedInstanceFencing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desired.json")
	a := Agent{cfg: Config{Desired: path}}
	const appID = "d-aaaaaaaaaaaaaaa"
	const depID = "d-aaaaaaaaaaaaaaa-dep-1"
	for _, c := range []struct {
		state, dep string
		want       bool
	}{
		{"on-request", depID, true},
		{"running", depID, true},
		{"running", depID + "0", false},
		{"stopped", depID, false},
	} {
		doc := fmt.Sprintf(`{"instances":[{"appId":%q,"deploymentId":%q,"desiredState":%q}]}`, appID, c.dep, c.state)
		if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
		if got := a.appliedInstance(appID, depID); got != c.want {
			t.Errorf("state=%s dep=%s: got %v, want %v", c.state, c.dep, got, c.want)
		}
	}
}

func TestUnifiedAgentJobsOverGuestControlSocketAndPresignedS3(t *testing.T) {
	dir := t.TempDir()
	desiredPath := filepath.Join(dir, "desired.json")
	const appID = "d-aaaaaaaaaaaaaaa"
	const depID = "d-aaaaaaaaaaaaaaa-dep-2"
	if err := os.WriteFile(desiredPath, []byte(fmt.Sprintf(`{"instances":[{"appId":%q,"deploymentId":%q,"desiredState":"on-request"}]}`, appID, depID)), 0600); err != nil {
		t.Fatal(err)
	}

	// Start fake presigned S3 store.
	s3Store, err := awsx.StartPresignedFakeBackupStore(awsx.NewMemBlobStore())
	if err != nil {
		t.Fatal(err)
	}
	defer s3Store.Close()

	// Start fake NibRunner guest-control Unix socket serving /v1/apps/.../control/*.
	sock := filepath.Join(dir, "guest-connections.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	const archiveData = "PK\x03\x04vsock-51008-presigned-s3-archive"
	sum := sha256.Sum256([]byte(archiveData))
	archiveSHA := hex.EncodeToString(sum[:])

	var mu sync.Mutex
	var cronReceived map[string]any
	var cronDeliveryHeader string
	var maxBytesHeader string
	var restoredPayload string
	var restoreMaxBytes string
	restoreStaged := false
	restoreApplied := false

	guestControl := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix := fmt.Sprintf("/v1/apps/%s/deployments/%s/control/", appID, depID)
		sub, ok := strings.CutPrefix(r.URL.Path, prefix)
		if !ok {
			http.Error(w, "wrong path "+r.URL.Path, http.StatusForbidden)
			return
		}
		switch sub {
		case "cron":
			var parsed map[string]any
			_ = json.NewDecoder(r.Body).Decode(&parsed)
			mu.Lock()
			cronDeliveryHeader = r.Header.Get("X-Drop-Delivery-Id")
			cronReceived = parsed
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		case "backup":
			mu.Lock()
			maxBytesHeader = r.Header.Get("X-Drop-Max-Bytes")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/zip")
			_, _ = io.WriteString(w, archiveData)
		case "restore-status":
			mu.Lock()
			applied := restoreApplied
			staged := restoreStaged
			mu.Unlock()
			if applied {
				w.WriteHeader(http.StatusOK)
				return
			}
			if staged {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			http.NotFound(w, r)
		case "restore":
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			restoreMaxBytes = r.Header.Get("X-Drop-Max-Bytes")
			restoredPayload = string(b)
			restoreStaged = true
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = guestControl.Serve(ln) }()
	defer guestControl.Close()

	// Fake Drop control plane serving /api/drop/agent/jobs + presigned URL routes.
	const ownerID = "ooooooooooooooo"
	const backupID = "bbbbbbbbbbbbbbb"
	var pendingJobs []dropapi.AgentJob
	results := map[string]dropapi.AgentJobResult{}

	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "node-test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == dropapi.AgentJobsRoute:
			mu.Lock()
			jobsCopy := append([]dropapi.AgentJob(nil), pendingJobs...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(dropapi.AgentJobsResult{Jobs: jobsCopy})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/upload-url"):
			var in dropapi.AgentJobUploadURLInput
			_ = json.NewDecoder(r.Body).Decode(&in)
			signed, err := s3Store.PresignBackupPut(r.Context(), "backups/"+ownerID+"/"+backupID, in.Bytes, in.SHA256, 5*time.Minute)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			_ = json.NewEncoder(w).Encode(dropapi.AgentJobURLResult{URL: signed.URL, Method: signed.Method, Headers: signed.Headers})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/download-url"):
			signed, err := s3Store.PresignBackupGet(r.Context(), "backups/"+ownerID+"/"+backupID, "", 5*time.Minute)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			_ = json.NewEncoder(w).Encode(dropapi.AgentJobURLResult{URL: signed.URL, Method: signed.Method, Headers: signed.Headers})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/result"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, dropapi.AgentJobsRoute+"/"), "/result")
			var res dropapi.AgentJobResult
			_ = json.NewDecoder(r.Body).Decode(&res)
			mu.Lock()
			results[id] = res
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer cp.Close()

	cfg := Config{
		Server:             cp.URL,
		Desired:            desiredPath,
		StateDir:           dir,
		GuestControlSocket: sock,
	}
	client := NewClient(cfg, "secret", "test")
	client.token = "node-test-token"
	a := &Agent{cfg: cfg, client: client}

	ctx := context.Background()

	// 1. Run cron webhook + presigned backup capture in one drain pass.
	pendingJobs = []dropapi.AgentJob{
		{
			ID:          "cronjob00000001",
			Kind:        "cron",
			AppID:       appID,
			InstanceID:  depID,
			ScheduleID:  "sched0000000001",
			JobName:     "nightly-sync",
			ParamsJSON:  `{"batch":10}`,
			ScheduledAt: 1796266800,
			TimeoutSec:  30,
		},
		{
			ID:         "capjob000000001",
			Kind:       "backup_capture",
			AppID:      appID,
			SourceApp:  appID,
			InstanceID: depID,
			BackupID:   backupID,
			MaxBytes:   2 << 30,
		},
	}
	a.drainJobs(ctx)

	if cronDeliveryHeader != "cronjob00000001" || cronReceived["job"] != "nightly-sync" {
		t.Fatalf("cron delivery mismatch: header=%q body=%+v", cronDeliveryHeader, cronReceived)
	}
	if r := results["cronjob00000001"]; !r.Success || r.StatusCode != 200 {
		t.Fatalf("cron result = %+v", r)
	}
	if maxBytesHeader != fmt.Sprintf("%d", int64(2<<30)) {
		t.Fatalf("X-Drop-Max-Bytes = %q", maxBytesHeader)
	}
	if r := results["capjob000000001"]; !r.Success || r.Bytes != int64(len(archiveData)) || r.SHA256 != archiveSHA {
		t.Fatalf("capture result = %+v", r)
	}

	// 2. Run presigned backup restore (pass 1 stages -> 202; pass 2 checks restore-status -> 200 -> reports success).
	pendingJobs = []dropapi.AgentJob{
		{
			ID:         "resjob000000001",
			Kind:       "backup_restore",
			AppID:      appID,
			SourceApp:  appID,
			InstanceID: depID,
			BackupID:   backupID,
			Bytes:      int64(len(archiveData)),
			SHA256:     archiveSHA,
		},
	}
	a.drainJobs(ctx)
	if restoredPayload != archiveData {
		t.Fatalf("restored payload = %q", restoredPayload)
	}
	if restoreMaxBytes != fmt.Sprintf("%d", len(archiveData)) {
		t.Fatalf("restore X-Drop-Max-Bytes = %q", restoreMaxBytes)
	}
	if _, finished := results["resjob000000001"]; finished {
		t.Fatal("restore reported finished before restore-status returned 200")
	}
	restoreApplied = true
	a.drainJobs(ctx)
	if r := results["resjob000000001"]; !r.Success {
		t.Fatalf("restore final result = %+v", r)
	}
}

func TestJobPoolDecouplesBackupsFromCronsAndDeduplicatesInFlight(t *testing.T) {
	dir := t.TempDir()
	desiredPath := filepath.Join(dir, "desired.json")
	const appID = "d-aaaaaaaaaaaaaaa"
	const depID = "d-aaaaaaaaaaaaaaa-dep-1"
	if err := os.WriteFile(desiredPath, []byte(fmt.Sprintf(`{"instances":[{"appId":%q,"deploymentId":%q,"desiredState":"running"}]}`, appID, depID)), 0600); err != nil {
		t.Fatal(err)
	}

	sock := filepath.Join(dir, "guest-connections.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	backupStarted := make(chan struct{}, 2)
	releaseBackup := make(chan struct{})
	cronDone := make(chan struct{}, 2)
	var backupCalls atomic.Int32
	var cronCalls atomic.Int32

	guestControl := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/control/backup"):
			backupCalls.Add(1)
			backupStarted <- struct{}{}
			<-releaseBackup
			w.WriteHeader(http.StatusInternalServerError)
		case strings.HasSuffix(r.URL.Path, "/control/cron"):
			cronCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = guestControl.Serve(ln) }()
	defer guestControl.Close()

	var mu sync.Mutex
	var pendingJobs []dropapi.AgentJob
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == dropapi.AgentJobsRoute:
			mu.Lock()
			jobsCopy := append([]dropapi.AgentJob(nil), pendingJobs...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(dropapi.AgentJobsResult{Jobs: jobsCopy})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/result"):
			if strings.Contains(r.URL.Path, "cronjob00000002") {
				cronDone <- struct{}{}
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer cp.Close()

	cfg := Config{Server: cp.URL, Desired: desiredPath, StateDir: dir, GuestControlSocket: sock}
	client := NewClient(cfg, "secret", "test")
	client.token = "node-test-token"
	a := &Agent{cfg: cfg, client: client}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Start a slow backup capture.
	mu.Lock()
	pendingJobs = []dropapi.AgentJob{{
		ID:         "capjob000000002",
		Kind:       "backup_capture",
		AppID:      appID,
		SourceApp:  appID,
		InstanceID: depID,
		BackupID:   "bbbbbbbbbbbbbb2",
		MaxBytes:   1 << 20,
	}}
	mu.Unlock()
	a.dispatchJobs(ctx)
	select {
	case <-backupStarted:
	case <-ctx.Done():
		t.Fatal("backup did not start")
	}

	// Re-dispatching while backup is still running must NOT duplicate it, AND a
	// newly arrived cron job must run immediately without waiting for the backup.
	mu.Lock()
	pendingJobs = append(pendingJobs, dropapi.AgentJob{
		ID:          "cronjob00000002",
		Kind:        "cron",
		AppID:       appID,
		InstanceID:  depID,
		ScheduleID:  "sched0000000002",
		JobName:     "fast-tick",
		ParamsJSON:  "{}",
		ScheduledAt: time.Now().Unix(),
		TimeoutSec:  10,
	})
	mu.Unlock()
	a.dispatchJobs(ctx)

	select {
	case <-cronDone:
	case <-ctx.Done():
		t.Fatal("cron job was blocked by in-flight backup")
	}
	if got := backupCalls.Load(); got != 1 {
		t.Fatalf("in-flight backup dispatched %d times, want 1", got)
	}
	if got := cronCalls.Load(); got != 1 {
		t.Fatalf("cron calls = %d, want 1", got)
	}

	close(releaseBackup)
	a.jobs.wait()
}

func TestAgentActionInboxSyncActionAndPostCronRefresh(t *testing.T) {
	dir := t.TempDir()
	const appID = "d-inboxapp0000001"
	const depID = appID + "-dep-1"

	desiredPath := filepath.Join(dir, "desired.json")
	desired := fmt.Sprintf(`{"instances":[{"appId":%q,"deploymentId":%q,"desiredState":"on-request"}]}`, appID, depID)
	if err := os.WriteFile(desiredPath, []byte(desired), 0o600); err != nil {
		t.Fatal(err)
	}

	sock := filepath.Join(dir, "guest-connections.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var mu sync.Mutex
	var gotAction dropapi.InboxActionRequest
	snapJSON := `{"schema":"drop.inbox/v1","app":"lead-triage","app_name":"Lead Triage","generated_at":"2026-12-23T12:00:00Z","revision":"rev1","counts":{"approvals":1,"needs_attention":0,"failed":0,"total":1},"items":[{"item_id":"apr_1","kind":"approval","status":"pending","title":"Approve Acme","created_at":"2026-12-23T11:55:00Z","updated_at":"2026-12-23T11:55:00Z","deep_link_path":"/?tab=approvals&approval_id=apr_1","actions":["approve","reject"]}]}`
	emptySnapJSON := `{"schema":"drop.inbox/v1","app":"lead-triage","app_name":"Lead Triage","generated_at":"2026-12-23T12:01:00Z","revision":"rev2","counts":{"approvals":0,"needs_attention":0,"failed":0,"total":0},"items":[]}`

	guestControl := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix := "/v1/apps/" + appID + "/deployments/" + depID + "/control/"
		if !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		tail := strings.TrimPrefix(r.URL.Path, prefix)
		switch {
		case r.Method == http.MethodGet && tail == "inbox":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(snapJSON))
		case r.Method == http.MethodPost && tail == "inbox/action":
			var req dropapi.InboxActionRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			gotAction = req
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"item_id":"apr_1","kind":"approval","action":"approve","result":{"status":"approved"},"inbox":` + emptySnapJSON + `}`))
		case r.Method == http.MethodPost && tail == "cron":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = guestControl.Serve(ln) }()
	defer guestControl.Close()

	var pendingJobs []dropapi.AgentJob
	results := map[string]dropapi.AgentJobResult{}
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == dropapi.AgentJobsRoute:
			mu.Lock()
			jobsCopy := append([]dropapi.AgentJob(nil), pendingJobs...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(dropapi.AgentJobsResult{Jobs: jobsCopy})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/result"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, dropapi.AgentJobsRoute+"/"), "/result")
			var res dropapi.AgentJobResult
			_ = json.NewDecoder(r.Body).Decode(&res)
			mu.Lock()
			results[id] = res
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer cp.Close()

	cfg := Config{Server: cp.URL, Desired: desiredPath, StateDir: dir, GuestControlSocket: sock}
	client := NewClient(cfg, "secret", "test")
	client.token = "node-test-token"
	a := &Agent{cfg: cfg, client: client}

	pendingJobs = []dropapi.AgentJob{
		{ID: "inbsync00000001", Kind: "inbox_sync", AppID: appID, InstanceID: depID},
		{
			ID:           "inbact000000001",
			Kind:         "inbox_action",
			AppID:        appID,
			InstanceID:   depID,
			InboxPayload: `{"item_id":"apr_1","kind":"approval","action":"approve","comment":"ok","actor_email":"owner@acme.test"}`,
		},
		{
			ID:             "croninb00000001",
			Kind:           "cron",
			AppID:          appID,
			InstanceID:     depID,
			ScheduleID:     "sched0000000099",
			JobName:        "tick",
			ParamsJSON:     "{}",
			ScheduledAt:    time.Now().Unix(),
			TimeoutSec:     10,
			SyncInboxAfter: true,
		},
	}
	a.drainJobs(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if r := results["inbsync00000001"]; !r.Success || !strings.Contains(string(r.InboxSnapshot), `"apr_1"`) {
		t.Fatalf("unexpected inbox_sync result: %+v", r)
	}
	if gotAction.ItemID != "apr_1" || gotAction.ActorEmail != "owner@acme.test" {
		t.Fatalf("unexpected forwarded inbox_action: %+v", gotAction)
	}
	if r := results["inbact000000001"]; !r.Success || !strings.Contains(string(r.InboxSnapshot), `"rev2"`) || !strings.Contains(string(r.ActionResult), `"approved"`) {
		t.Fatalf("unexpected inbox_action result: %+v", r)
	}
	if r := results["croninb00000001"]; !r.Success || !strings.Contains(string(r.InboxSnapshot), `"apr_1"`) {
		t.Fatalf("expected post-cron inbox snapshot, got %+v", r)
	}
}
