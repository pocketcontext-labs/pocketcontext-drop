package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/hostservices"
)

const (
	maxQueuedInboxApps    = 64
	inboxPushBridgeHeader = "X-Drop-App-Id"
	inboxPushDepHeader    = "X-Drop-Deployment-Id"
)

type inboxPushBuffer struct {
	mu       sync.Mutex
	pending  map[string]dropapi.InboxReportSnapshot
	lastSent map[string]string // appID -> deploymentID + ":" + revision
}

func (b *inboxPushBuffer) enqueue(appID, deploymentID string, payload []byte) (bool, error) {
	if len(payload) == 0 || len(payload) > dropapi.MaxInboxSnapshotBytes {
		return false, errors.New("inbox snapshot exceeds bounds")
	}
	var head struct {
		Schema   string `json:"schema"`
		Revision string `json:"revision"`
	}
	if err := json.Unmarshal(payload, &head); err != nil || head.Schema != dropapi.InboxSnapshotSchema {
		return false, errors.New("invalid drop.inbox/v1 snapshot")
	}
	rev := head.Revision
	if len(rev) > 128 {
		rev = rev[:128]
	}
	key := deploymentID + ":" + rev

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		b.pending = map[string]dropapi.InboxReportSnapshot{}
		b.lastSent = map[string]string{}
	}
	if rev != "" && b.lastSent[appID] == key {
		if _, queued := b.pending[appID]; !queued {
			return false, nil
		}
	}
	if _, exists := b.pending[appID]; !exists && len(b.pending) >= maxQueuedInboxApps {
		return false, errors.New("inbox push queue full")
	}
	rawCopy := append(json.RawMessage(nil), payload...)
	b.pending[appID] = dropapi.InboxReportSnapshot{
		AppID:        appID,
		DeploymentID: deploymentID,
		Revision:     rev,
		Snapshot:     rawCopy,
	}
	return true, nil
}

func (b *inboxPushBuffer) takeBatch() ([]dropapi.InboxReportSnapshot, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pending) == 0 {
		return nil, false
	}
	ids := make([]string, 0, len(b.pending))
	for id := range b.pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	batch := make([]dropapi.InboxReportSnapshot, 0, min(len(ids), dropapi.MaxReportInboxSnapshots))
	totalBytes := 0
	for _, id := range ids {
		item := b.pending[id]
		if len(batch) >= dropapi.MaxReportInboxSnapshots {
			break
		}
		if len(batch) > 0 && totalBytes+len(item.Snapshot) > dropapi.MaxReportInboxBytes {
			break
		}
		batch = append(batch, item)
		totalBytes += len(item.Snapshot)
	}
	return batch, len(b.pending) > len(batch)
}

func (b *inboxPushBuffer) ack(sent []dropapi.InboxReportSnapshot, accepted []string) bool {
	if len(sent) == 0 || len(accepted) == 0 {
		return false
	}
	acceptedSet := make(map[string]bool, len(accepted))
	for _, id := range accepted {
		acceptedSet[id] = true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range sent {
		if !acceptedSet[s.AppID] {
			continue
		}
		cur, ok := b.pending[s.AppID]
		if ok && cur.DeploymentID == s.DeploymentID && cur.Revision == s.Revision {
			delete(b.pending, s.AppID)
			if s.Revision != "" {
				b.lastSent[s.AppID] = s.DeploymentID + ":" + s.Revision
			}
		}
	}
	return len(b.pending) > 0
}

const maxQueuedWakeApps = 64

type wakeRingBuffer struct {
	mu      sync.Mutex
	pending map[string]dropapi.WakeRingReport // appID -> coalesced ring
}

func sanitizeWakeTopic(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) > dropapi.MaxWakeRingTopicBytes {
		s = s[:dropapi.MaxWakeRingTopicBytes]
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func (b *wakeRingBuffer) enqueue(appID, deploymentID, topic string) bool {
	if !appspec.AppIDPattern.MatchString(appID) || !appspec.DeploymentIDOK(appID, deploymentID) {
		return false
	}
	cleanTopic := sanitizeWakeTopic(topic)
	now := time.Now().UTC().Unix()

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		b.pending = map[string]dropapi.WakeRingReport{}
	}
	cur, exists := b.pending[appID]
	if !exists && len(b.pending) >= maxQueuedWakeApps {
		return false
	}
	if exists && cur.DeploymentID == deploymentID {
		cur.Count++
		if cleanTopic != "" {
			cur.Topic = cleanTopic
		}
		cur.At = now
		b.pending[appID] = cur
		return false // already nudged for this batch
	}
	b.pending[appID] = dropapi.WakeRingReport{
		AppID:        appID,
		DeploymentID: deploymentID,
		Topic:        cleanTopic,
		Count:        1,
		At:           now,
	}
	return true
}

func (b *wakeRingBuffer) takeBatch() ([]dropapi.WakeRingReport, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pending) == 0 {
		return nil, false
	}
	ids := make([]string, 0, len(b.pending))
	for id := range b.pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	limit := min(len(ids), dropapi.MaxReportWakeRings)
	batch := make([]dropapi.WakeRingReport, 0, limit)
	for _, id := range ids[:limit] {
		batch = append(batch, b.pending[id])
	}
	return batch, len(b.pending) > len(batch)
}

func (b *wakeRingBuffer) ack(sent []dropapi.WakeRingReport, accepted []string) bool {
	if len(sent) == 0 || len(accepted) == 0 {
		return false
	}
	acceptedSet := make(map[string]bool, len(accepted))
	for _, id := range accepted {
		acceptedSet[id] = true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range sent {
		if !acceptedSet[s.AppID] {
			continue
		}
		cur, ok := b.pending[s.AppID]
		if ok && cur.DeploymentID == s.DeploymentID && cur.Count <= s.Count {
			delete(b.pending, s.AppID)
		} else if ok && cur.DeploymentID == s.DeploymentID {
			cur.Count -= s.Count
			b.pending[s.AppID] = cur
		}
	}
	return len(b.pending) > 0
}

// handleWakeRing queues a coalesced guest wake_stream_v1 doorbell ring and
// nudges an immediate node report for control-plane Web Push delivery.
func (a *Agent) handleWakeRing(_ context.Context, appID, deploymentID, topic string) error {
	if a.wakeRings.enqueue(appID, deploymentID, topic) {
		a.nudgeReport()
	}
	return nil
}

// handleInboxPush accepts a guest-pushed drop.inbox/v1 snapshot from either
// the embedded host-services listener or the split-process inbox-push bridge
// and immediately nudges a node report so the control plane persists it and
// broadcasts PocketBase Realtime events.
func (a *Agent) handleInboxPush(_ context.Context, appID, deploymentID string, payload []byte) error {
	queued, err := a.inboxPushes.enqueue(appID, deploymentID, payload)
	if err != nil {
		return err
	}
	if queued {
		a.nudgeReport()
	}
	return nil
}

// runInboxHostServices starts the node's inbox push listener:
//   - When standalone `drop agent host-services` (DROP_AGENT_HOST_SERVICES=s3)
//     is OFF (e.g. dev / single-unit nodes), drop-agent binds
//     /run/drop-agent/host-services.sock directly for NibRunner vsock 51007.
//   - When DROP_AGENT_HOST_SERVICES=s3 is ON (production Standard/Enterprise
//     nodes with a separate drop-agent-host-services.service), drop-agent binds
//     <StateDir>/inbox-push.sock (mode 0600, same-UID SO_PEERCRED) to receive
//     validated pushes forwarded from drop-agent-host-services.
func (a *Agent) runInboxHostServices(ctx context.Context) {
	if a.cfg.StateDir == "" {
		return
	}
	if a.cfg.HostServices {
		sock := a.cfg.InboxPushSocket
		if sock == "" {
			sock = filepath.Join(a.cfg.StateDir, InboxPushSocketFile)
		}
		if err := serveInboxPushBridgeWithWake(ctx, sock, uint32(os.Geteuid()), a.handleInboxPush, a.handleWakeRing, a.logf); err != nil && ctx.Err() == nil {
			a.logf("inbox push bridge (%s): %v", sock, err)
		}
		return
	}
	sock := a.cfg.HostServicesSocket
	if sock == "" {
		sock = hostservices.DefaultSocketPath
	}
	registry := &hostservices.Registry{AppsPath: filepath.Join(a.cfg.StateDir, HostServicesAppsFile)}
	srv := &hostservices.Server{
		Socket:      sock,
		PeerUID:     a.cfg.HostServicesPeerUID,
		Lookup:      registry.LookupApp,
		InboxPush:   a.handleInboxPush,
		WakeForward: a.handleWakeRing,
		Logf:        a.logf,
	}
	l, err := srv.Listen()
	if err != nil {
		a.logf("inbox host services disabled (%s): %v", sock, err)
		return
	}
	a.logf("inbox host services: listening on %s for uid %d", sock, a.cfg.HostServicesPeerUID)
	if err := srv.Serve(ctx, l); err != nil && ctx.Err() == nil {
		a.logf("inbox host services: %v", err)
	}
}

// listenInboxBridgeSocket creates a mode-0600 Unix domain socket (replacing
// any stale socket at sock) and returns the listener.
func listenInboxBridgeSocket(sock string) (*net.UnixListener, error) {
	if sock == "" || !filepath.IsAbs(sock) {
		return nil, errors.New("inbox push socket must be an absolute path")
	}
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		return nil, err
	}
	if st, err := os.Lstat(sock); err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", sock)
		}
		if err := os.Remove(sock); err != nil {
			return nil, err
		}
	}
	old := syscall.Umask(0o177)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	l.SetUnlinkOnClose(true)
	return l, nil
}

// peerUIDListener wraps a UnixListener and closes connections whose SO_PEERCRED
// UID does not match wantUID before http.Server ever sees them.
type peerUIDListener struct {
	*net.UnixListener
	wantUID uint32
	logf    func(string, ...any)
}

func (l *peerUIDListener) Accept() (net.Conn, error) {
	for {
		c, err := l.UnixListener.AcceptUnix()
		if err != nil {
			return nil, err
		}
		if err := checkUnixPeerUID(c, l.wantUID); err != nil {
			if l.logf != nil {
				l.logf("inbox push bridge: %v", err)
			}
			_ = c.Close()
			continue
		}
		return c, nil
	}
}

func checkUnixPeerUID(c *net.UnixConn, wantUID uint32) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if credErr != nil {
		return credErr
	}
	if cred.Uid != wantUID {
		return fmt.Errorf("connection from uid %d refused (want %d)", cred.Uid, wantUID)
	}
	return nil
}

// serveInboxPushBridge listens on sock (shared StateDirectory=drop-agent) and
// hands validated guest snapshots forwarded from drop-agent-host-services to fn.
func serveInboxPushBridge(
	ctx context.Context,
	sock string,
	peerUID uint32,
	fn func(context.Context, string, string, []byte) error,
	logf func(string, ...any),
) error {
	return serveInboxPushBridgeWithWake(ctx, sock, peerUID, fn, nil, logf)
}

func serveInboxPushBridgeWithWake(
	ctx context.Context,
	sock string,
	peerUID uint32,
	inboxFn func(context.Context, string, string, []byte) error,
	wakeFn func(context.Context, string, string, string) error,
	logf func(string, ...any),
) error {
	ul, err := listenInboxBridgeSocket(sock)
	if err != nil {
		return err
	}
	if logf != nil {
		logf("inbox push bridge: listening on %s for uid %d", sock, peerUID)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/push", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		appID := r.Header.Get(inboxPushBridgeHeader)
		depID := r.Header.Get(inboxPushDepHeader)
		if !appspec.AppIDPattern.MatchString(appID) || !appspec.DeploymentIDOK(appID, depID) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, dropapi.MaxInboxSnapshotBytes+1))
		if err != nil || len(body) == 0 || len(body) > dropapi.MaxInboxSnapshotBytes {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if inboxFn == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err := inboxFn(r.Context(), appID, depID, body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/wake-ring", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		appID := r.Header.Get(inboxPushBridgeHeader)
		depID := r.Header.Get(inboxPushDepHeader)
		if !appspec.AppIDPattern.MatchString(appID) || !appspec.DeploymentIDOK(appID, depID) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var payload struct {
			Topic string `json:"topic"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(io.LimitReader(r.Body, 512)).Decode(&payload)
		}
		if wakeFn != nil {
			if err := wakeFn(r.Context(), appID, depID, payload.Topic); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    4 << 10,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	err = srv.Serve(&peerUIDListener{UnixListener: ul, wantUID: peerUID, logf: logf})
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// newInboxPushForwarder returns a hostservices.Server.InboxPush callback for
// standalone `drop agent host-services` that forwards validated guest
// drop.inbox/v1 snapshots to `drop agent run` over the shared Unix socket.
func newInboxPushForwarder(sock string) func(context.Context, string, string, []byte) error {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	client := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sock)
			},
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return func(ctx context.Context, appID, deploymentID string, payload []byte) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/push", bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(inboxPushBridgeHeader, appID)
		req.Header.Set(inboxPushDepHeader, deploymentID)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("inbox push bridge returned HTTP %d", resp.StatusCode)
		}
		return nil
	}
}

// newWakeRingForwarder returns a hostservices.Server.WakeForward callback that
// forwards validated guest wake_stream_v1 rings to `drop agent run` over the
// shared Unix bridge socket.
func newWakeRingForwarder(sock string) func(context.Context, string, string, string) error {
	dialer := &net.Dialer{Timeout: 1 * time.Second}
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sock)
			},
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return func(ctx context.Context, appID, deploymentID, topic string) error {
		payload, err := json.Marshal(struct {
			Topic string `json:"topic,omitempty"`
		}{Topic: sanitizeWakeTopic(topic)})
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/wake-ring", bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(inboxPushBridgeHeader, appID)
		req.Header.Set(inboxPushDepHeader, deploymentID)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("wake ring bridge returned HTTP %d", resp.StatusCode)
		}
		return nil
	}
}
