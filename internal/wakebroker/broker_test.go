package wakebroker

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mintTestToken(appID string, secret []byte, topics []string) string {
	raw, _ := json.Marshal(TokenPayload{App: appID, Iat: time.Now().Unix(), Topics: topics})
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("drop-wake-v1\x00"))
	mac.Write([]byte(encoded))
	return tokenPrefix + encoded + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func TestBrokerVerifyTopicIsolationAndUnixRingSocket(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	appID := "d-abc123456789012"
	tokA := mintTestToken(appID, secret, []string{"agentA"})
	tokAll := mintTestToken(appID, secret, nil)

	if p, ok := VerifyToken(appID, secret, tokA); !ok || len(p.Topics) != 1 || p.Topics[0] != "agentA" {
		t.Fatalf("expected valid scoped token, got ok=%v p=%+v", ok, p)
	}
	if _, ok := VerifyToken("d-other1234567890", secret, tokA); ok {
		t.Fatal("token unexpectedly verified for wrong appID")
	}

	b := New()
	b.Keepalive = time.Hour

	sock := filepath.Join(t.TempDir(), "wake.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = b.ServeRingSocket(ctx, sock) }()
	time.Sleep(30 * time.Millisecond)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.ServeSSE(w, r, appID, secret)
	}))
	defer srv.Close()

	// Scoped token for agentA cannot subscribe to agentB -> 403.
	reqForb, _ := http.NewRequest(http.MethodGet, srv.URL+"?topics=agentB", nil)
	reqForb.Header.Set("X-Drop-Wake-Token", tokA)
	respForb, err := srv.Client().Do(reqForb)
	if err != nil {
		t.Fatalf("forbidden check: %v", err)
	}
	respForb.Body.Close()
	if respForb.StatusCode != http.StatusForbidden {
		t.Fatalf("want 403 for out-of-scope topic, got %d", respForb.StatusCode)
	}

	// Open SSE for agentA (via scoped token) and agentB (via unscoped token + ?topics=agentB).
	sseCtxA, sseCancelA := context.WithCancel(context.Background())
	defer sseCancelA()
	reqA, _ := http.NewRequestWithContext(sseCtxA, http.MethodGet, srv.URL, nil)
	reqA.Header.Set("X-Drop-Wake-Token", tokA)
	respA, err := srv.Client().Do(reqA)
	if err != nil {
		t.Fatalf("SSE A: %v", err)
	}
	defer respA.Body.Close()
	rdA := bufio.NewReader(respA.Body)
	if line, err := rdA.ReadString('\n'); err != nil || !strings.HasPrefix(line, ": connected ") {
		t.Fatalf("expected connected A, got %q err=%v", line, err)
	}
	_, _ = rdA.ReadString('\n')

	sseCtxB, sseCancelB := context.WithCancel(context.Background())
	defer sseCancelB()
	reqB, _ := http.NewRequestWithContext(sseCtxB, http.MethodGet, srv.URL+"?topics=agentB", nil)
	reqB.Header.Set("X-Drop-Wake-Token", tokAll)
	respB, err := srv.Client().Do(reqB)
	if err != nil {
		t.Fatalf("SSE B: %v", err)
	}
	defer respB.Body.Close()
	rdB := bufio.NewReader(respB.Body)
	if line, err := rdB.ReadString('\n'); err != nil || !strings.HasPrefix(line, ": connected ") {
		t.Fatalf("expected connected B, got %q err=%v", line, err)
	}
	_, _ = rdB.ReadString('\n')

	rc := NewRingSocketClient(sock)
	// Ring agentA (seq 1) then agentB (seq 2): A must see seq 1, B must skip seq 1 and see seq 2!
	if err := rc.Ring(context.Background(), appID, "agentA"); err != nil {
		t.Fatalf("Ring agentA: %v", err)
	}
	if err := rc.Ring(context.Background(), appID, "agentB"); err != nil {
		t.Fatalf("Ring agentB: %v", err)
	}

	readFrame := func(rd *bufio.Reader) (id, name, data string) {
		for {
			l, err := rd.ReadString('\n')
			if err != nil {
				t.Fatalf("readFrame: %v", err)
			}
			l = strings.TrimRight(l, "\r\n")
			if l == "" {
				return id, name, data
			}
			if v, ok := strings.CutPrefix(l, "id:"); ok {
				id = strings.TrimSpace(v)
			} else if v, ok := strings.CutPrefix(l, "event:"); ok {
				name = strings.TrimSpace(v)
			} else if v, ok := strings.CutPrefix(l, "data:"); ok {
				data = strings.TrimSpace(v)
			}
		}
	}

	idA, nameA, dataA := readFrame(rdA)
	if nameA != "wake" || !strings.HasSuffix(idA, ":1") || !strings.Contains(dataA, `"topic":"agentA"`) {
		t.Fatalf("unexpected frame A: id=%q name=%q data=%q", idA, nameA, dataA)
	}
	idB, nameB, dataB := readFrame(rdB)
	if nameB != "wake" || !strings.HasSuffix(idB, ":2") || !strings.Contains(dataB, `"topic":"agentB"`) {
		t.Fatalf("unexpected frame B (should skip seq 1!): id=%q name=%q data=%q", idB, nameB, dataB)
	}
}

func TestHostsFileAndRegistry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wake-hosts.json")
	sec, err := GenerateSecret()
	if err != nil || len(sec) != 64 {
		t.Fatalf("GenerateSecret() = %q, %v", sec, err)
	}
	entries := []HostEntry{
		{AppID: "d-abc123456789012", Hostnames: []string{"crew.apps.example.test", "custom.example.org"}, Secret: sec},
	}
	if err := WriteHostsFile(path, entries); err != nil {
		t.Fatalf("WriteHostsFile: %v", err)
	}
	pruned := false
	reg := &HostsRegistry{
		HostsPath: path,
		OnReload: func(active map[string]bool) {
			pruned = active["d-abc123456789012"]
		},
	}
	appID, gotSec, ok := reg.Lookup("crew.apps.example.test")
	if !ok || appID != "d-abc123456789012" || string(gotSec) != sec || !pruned {
		t.Fatalf("Lookup platform host = (%q, len=%d, %v, pruned=%v)", appID, len(gotSec), ok, pruned)
	}
	appID2, _, ok2 := reg.Lookup("CUSTOM.EXAMPLE.ORG")
	if !ok2 || appID2 != "d-abc123456789012" {
		t.Fatalf("Lookup custom host = (%q, %v)", appID2, ok2)
	}
	if _, _, ok3 := reg.Lookup("missing.apps.example.test"); ok3 {
		t.Fatal("expected unknown host to miss")
	}
}
