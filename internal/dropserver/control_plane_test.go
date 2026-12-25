package dropserver_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func TestControlPlaneStatusIsolationAndTelemetry(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	admin := h.Token(h.Owner())
	_, userTok := h.User("member@example.test", "user")
	_, devTok := h.User("dev@example.test", "developer")

	wantError(t, h.Op("", "control_plane.status", nil), 401, "unauthenticated")
	wantError(t, h.Op(userTok, "control_plane.status", nil), 403, "forbidden")
	wantError(t, h.Op(devTok, "control_plane.status", nil), 403, "forbidden")

	res := h.MustOp(admin, "control_plane.status", nil)
	if res["status"] != "healthy" {
		t.Fatalf("status=%v, want healthy", res["status"])
	}
	if res["version"] == "" || res["go_version"] == "" || res["started_at"] == "" {
		t.Fatalf("missing process metadata: %+v", res)
	}
	if num(res["num_cpu"]) <= 0 || num(res["goroutines"]) <= 0 || num(res["heap_alloc_bytes"]) <= 0 {
		t.Fatalf("missing runtime telemetry: %+v", res)
	}
	db, ok := res["database"].(map[string]any)
	if !ok || num(db["main_bytes"]) <= 0 {
		t.Fatalf("missing database size: %+v", res["database"])
	}
	for k := range db {
		if strings.Contains(k, "path") {
			t.Fatalf("database object must not expose filesystem paths: %+v", db)
		}
	}
	replica, ok := res["replica"].(map[string]any)
	if !ok || replica["enabled"] != false {
		t.Fatalf("expected replica disabled in default test server: %+v", res["replica"])
	}
	realtime, ok := res["realtime"].(map[string]any)
	if !ok || realtime["sse_clients"] == nil || realtime["wake_subscribers"] == nil {
		t.Fatalf("missing realtime counts: %+v", res["realtime"])
	}
	subsystems, ok := res["subsystems"].(map[string]any)
	if !ok || subsystems["open_platform_incidents"] == nil || subsystems["pending_cleanup_jobs"] == nil {
		t.Fatalf("missing subsystem summary: %+v", res["subsystems"])
	}

	// Simulate replica sync failure -> status degrades; subsequent success -> recovers.
	dropserver.RecordReplicaSyncForTest(h.App, 42*time.Millisecond, errors.New("socket timeout"))
	degraded := h.MustOp(admin, "control_plane.status", nil)
	if degraded["status"] != "degraded" {
		t.Fatalf("status=%v, want degraded after replica error", degraded["status"])
	}
	repErr := degraded["replica"].(map[string]any)
	if repErr["last_error"] != "socket timeout" || num(repErr["error_count"]) != 1 {
		t.Fatalf("unexpected replica error state: %+v", repErr)
	}

	dropserver.RecordReplicaSyncForTest(h.App, 18*time.Millisecond, nil)
	recovered := h.MustOp(admin, "control_plane.status", nil)
	if recovered["status"] != "healthy" {
		t.Fatalf("status=%v, want healthy after replica recovery", recovered["status"])
	}
	repOK := recovered["replica"].(map[string]any)
	if repOK["last_error"] != nil || num(repOK["last_sync_ms"]) != 18 || num(repOK["sync_count"]) != 1 {
		t.Fatalf("unexpected replica recovered state: %+v", repOK)
	}
}
