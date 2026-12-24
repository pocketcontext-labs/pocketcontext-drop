package agent

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/hostservices"
)

func TestInboxPushBufferCoalescesDedupsAndAcks(t *testing.T) {
	var buf inboxPushBuffer

	snap1 := []byte(`{"schema":"drop.inbox/v1","revision":"rev-1","items":[]}`)
	snap2 := []byte(`{"schema":"drop.inbox/v1","revision":"rev-2","items":[{"item_id":"apr_1"}]}`)

	if queued, err := buf.enqueue("d-000000000000001", "d-000000000000001-dep-1", snap1); err != nil || !queued {
		t.Fatalf("first enqueue failed: queued=%v err=%v", queued, err)
	}
	// Coalesce newer snapshot for same app before report runs.
	if queued, err := buf.enqueue("d-000000000000001", "d-000000000000001-dep-1", snap2); err != nil || !queued {
		t.Fatalf("second enqueue failed: queued=%v err=%v", queued, err)
	}
	batch, more := buf.takeBatch()
	if len(batch) != 1 || more || batch[0].Revision != "rev-2" {
		t.Fatalf("unexpected batch: %+v more=%v", batch, more)
	}

	// Ack rev-2 clears queue and remembers lastSent.
	if rem := buf.ack(batch, []string{"d-000000000000001"}); rem {
		t.Fatal("expected empty queue after ack")
	}
	// Re-pushing identical rev-2 is deduplicated.
	if queued, err := buf.enqueue("d-000000000000001", "d-000000000000001-dep-1", snap2); err != nil || queued {
		t.Fatalf("expected duplicate revision to be skipped: queued=%v err=%v", queued, err)
	}
	// Invalid schema is rejected.
	if _, err := buf.enqueue("d-000000000000001", "d-000000000000001-dep-1", []byte(`{"schema":"wrong"}`)); err == nil {
		t.Fatal("expected invalid schema error")
	}
}

func TestSplitProcessHostServicesToAgentInboxBridge(t *testing.T) {
	dir := t.TempDir()
	const (
		appID = "d-000000000000009"
		depID = "d-000000000000009-dep-2"
	)

	// 1. Write host-services.json with an ActionInbox-enabled app.
	appsPath := filepath.Join(dir, HostServicesAppsFile)
	if err := hostservices.WriteAppsFile(appsPath, []hostservices.AppEntry{
		{AppID: appID, DeploymentID: depID, ActionInbox: true},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Start drop-agent side bridge listener (<StateDir>/inbox-push.sock).
	bridgeSock := filepath.Join(dir, InboxPushSocketFile)
	a := &Agent{
		cfg:       Config{StateDir: dir, HostServices: true, InboxPushSocket: bridgeSock},
		reportNow: make(chan struct{}, 1),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bridgeDone := make(chan struct{})
	go func() {
		defer close(bridgeDone)
		a.runInboxHostServices(ctx)
	}()

	// Wait until bridgeSock exists.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(bridgeSock); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 3. Start standalone drop-agent-host-services Server forwarding POST /_drop/inbox to bridgeSock.
	hsSock := filepath.Join(dir, "host-services.sock")
	reg := &hostservices.Registry{AppsPath: appsPath}
	hsSrv := &hostservices.Server{
		Socket:    hsSock,
		PeerUID:   uint32(os.Geteuid()),
		Lookup:    reg.LookupApp,
		InboxPush: newInboxPushForwarder(bridgeSock),
	}
	l, err := hsSrv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	hsDone := make(chan struct{})
	go func() {
		defer close(hsDone)
		_ = hsSrv.Serve(ctx, l)
	}()

	// 4. Simulate NibRunner relaying a guest POST /_drop/inbox into host-services.sock.
	payload := `{"schema":"drop.inbox/v1","revision":"rev-split-1","counts":{"approvals":1,"total":1},"items":[{"item_id":"apr_split_1"}]}`
	conn, err := net.Dial("unix", hsSock)
	if err != nil {
		t.Fatalf("dial host-services.sock: %v", err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "CONNECT %s %s\nPOST /_drop/inbox HTTP/1.1\r\nHost: host\r\nContent-Length: %d\r\n\r\n%s", appID, depID, len(payload), payload)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 No Content from split-process push, got %d", resp.StatusCode)
	}

	// 5. Verify drop-agent buffered the snapshot AND nudged an immediate report!
	select {
	case <-a.reportNow:
	case <-time.After(time.Second):
		t.Fatal("expected drop-agent to nudgeReport() immediately after split-process push")
	}
	batch, more := a.inboxPushes.takeBatch()
	if len(batch) != 1 || more || batch[0].AppID != appID || batch[0].DeploymentID != depID || batch[0].Revision != "rev-split-1" {
		t.Fatalf("unexpected buffered batch: %+v more=%v", batch, more)
	}

	// 6. Clean shutdown unlinks sockets cleanly.
	cancel()
	<-hsDone
	<-bridgeDone
}

func TestSplitProcessWakeRingBridgeEndToEnd(t *testing.T) {
	dir := t.TempDir()
	appID := "d-wake12345678901"
	depID := appID + "-dep-2"

	appsPath := filepath.Join(dir, HostServicesAppsFile)
	if err := hostservices.WriteAppsFile(appsPath, []hostservices.AppEntry{
		{AppID: appID, DeploymentID: depID, WakeStream: true},
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bridgeSock := filepath.Join(dir, InboxPushSocketFile)
	a := &Agent{reportNow: make(chan struct{}, 1)}
	bridgeDone := make(chan struct{})
	go func() {
		defer close(bridgeDone)
		_ = serveInboxPushBridgeWithWake(ctx, bridgeSock, uint32(os.Geteuid()), a.handleInboxPush, a.handleWakeRing, nil)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(bridgeSock); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	hsSock := filepath.Join(dir, "host-services.sock")
	reg := &hostservices.Registry{AppsPath: appsPath}
	var localRings int
	hsSrv := &hostservices.Server{
		Socket:  hsSock,
		PeerUID: uint32(os.Geteuid()),
		Lookup:  reg.LookupApp,
		WakeRing: func(_ context.Context, gotApp, gotTopic string) error {
			localRings++
			return nil
		},
		WakeForward: newWakeRingForwarder(bridgeSock),
	}
	l, err := hsSrv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	hsDone := make(chan struct{})
	go func() {
		defer close(hsDone)
		_ = hsSrv.Serve(ctx, l)
	}()

	// Send two rapid guest POST /_drop/wake rings and verify coalescing.
	for i := 0; i < 2; i++ {
		payload := `{"topic":"form_lead"}`
		conn, err := net.Dial("unix", hsSock)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, "CONNECT %s %s\nPOST /_drop/wake HTTP/1.1\r\nHost: host\r\nContent-Length: %d\r\n\r\n%s", appID, depID, len(payload), payload)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		_ = conn.Close()
		if err != nil || resp.StatusCode != http.StatusNoContent {
			t.Fatalf("ring %d: resp=%v err=%v", i, resp, err)
		}
	}
	if localRings != 2 {
		t.Fatalf("local WakeRing called %d times, want 2", localRings)
	}

	select {
	case <-a.reportNow:
	case <-time.After(time.Second):
		t.Fatal("expected drop-agent to nudgeReport() after wake ring")
	}
	batch, more := a.wakeRings.takeBatch()
	if len(batch) != 1 || more || batch[0].AppID != appID || batch[0].DeploymentID != depID || batch[0].Topic != "form_lead" || batch[0].Count != 2 {
		t.Fatalf("unexpected wake ring batch: %+v more=%v", batch, more)
	}
	if a.wakeRings.ack(batch, []string{appID}) {
		t.Fatal("expected wake ring buffer empty after ack")
	}

	cancel()
	<-hsDone
	<-bridgeDone
}
