package privateingress

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/hostservices"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/render"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/wakebroker"
)

func TestAppRootAndRetiredSession(t *testing.T) {
	const host = "test.apps.example.test"
	const control = "https://drop.example.test"
	const valid = "header.claims.signature"
	calls := 0
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Host != host {
			t.Errorf("wrong guest host %q", r.Host)
		}
		if _, err := r.Cookie(sessionCookie); err != http.ErrNoCookie {
			t.Error("browser gateway cookie reached the guest")
		}
		if r.Header.Get(render.PrivateAccessHeader) != "" {
			t.Error("legacy ticket reached the guest")
		}
		if c, err := r.Cookie("guest"); calls > 1 && (err != nil || c.Value != "yes") {
			t.Error("guest session cookie missing")
		}
		w.Header().Set("Cache-Control", "public, immutable")
		w.Header().Set("Cloudflare-CDN-Cache-Control", "public")
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "guest-chosen"})
		http.SetCookie(w, &http.Cookie{Name: "ordinary", Value: "session"})
		_, _ = io.WriteString(w, "private content")
	}))
	defer origin.Close()
	addr, _ := url.Parse(origin.URL)
	g, err := New(addr.Host, "apps.example.test", control)
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, origin, body, cookie string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://"+host+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		if cookie != "" {
			r.Header.Set(render.PrivateAccessHeader, valid)
		}
		r.Header.Set("Cookie", cookie)
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w
	}
	get := request("GET", sessionPath, "", "", "")
	if get.Code != http.StatusSeeOther || get.Header().Get("Location") != "/" || calls != 0 {
		t.Fatal("old session bookmark did not redirect to root")
	}
	if w := request("POST", sessionPath, control, `{"token":"old"}`, ""); w.Code != http.StatusGone || calls != 0 {
		t.Fatal("old session POST reached the guest")
	}
	if w := request("GET", "/", "", "", ""); w.Code != 200 || w.Body.String() != "private content" {
		t.Fatal("clean browser could not open the app")
	}
	ok := request("GET", "/", "", "", sessionCookie+"="+valid+"; guest=yes")
	if ok.Code != 200 || len(ok.Result().Cookies()) != 1 || ok.Result().Cookies()[0].Name != "ordinary" {
		t.Fatal("guest cookies were not isolated from the former gateway cookie")
	}
}

func TestGatewayConfiguration(t *testing.T) {
	for _, v := range [][3]string{{"guest.example.org:80", "apps.example.com", "https://drop.example.net"}, {"192.0.2.1:80", "apps.example.com", "https://drop.example.net"}, {"127.0.0.1:80", "apps.example.com", "http://drop.example.net"}, {"127.0.0.1:80", "apps.example.com", "https://login.apps.example.com"}} {
		if _, err := New(v[0], v[1], v[2]); err == nil {
			t.Fatalf("unsafe configuration accepted: %v", v)
		}
	}
}

func TestUnknownHostNotFoundPage(t *testing.T) {
	const domain = "apps.example.test"
	const control = "https://drop.example.test"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNotFound)
		if r.Host == "real-app."+domain {
			_, _ = io.WriteString(w, "custom app 404 body\n")
			return
		}
		_, _ = io.WriteString(w, runnerNotFoundBody)
	}))
	defer upstream.Close()
	addr, _ := url.Parse(upstream.URL)
	g, err := New(addr.Host, domain, control)
	if err != nil {
		t.Fatal(err)
	}

	// Browser navigation to an unassigned hostname gets the interactive Drop HTML 404 page.
	req := httptest.NewRequest(http.MethodGet, "https://missing."+domain+"/", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("content-type = %q, want text/html", ct)
	}
	body := w.Body.String()
	if !strings.Contains(body, "PocketContext Drop") || !strings.Contains(body, control) || !strings.Contains(body, "missing."+domain) {
		t.Fatalf("expected branded 404 page with control link and hostname, got: %s", body[:min(len(body), 300)])
	}

	// Non-HTML clients (e.g. curl/API) keep the plain-text 404.
	apiReq := httptest.NewRequest(http.MethodGet, "https://missing."+domain+"/", nil)
	apiReq.Header.Set("Accept", "*/*")
	apiW := httptest.NewRecorder()
	g.ServeHTTP(apiW, apiReq)
	if apiW.Code != http.StatusNotFound || apiW.Body.String() != runnerNotFoundBody {
		t.Fatalf("plain-text client got %d %q, want 404 %q", apiW.Code, apiW.Body.String(), runnerNotFoundBody)
	}

	// A real app's own plain-text 404 is never overwritten.
	appReq := httptest.NewRequest(http.MethodGet, "https://real-app."+domain+"/nope", nil)
	appReq.Header.Set("Accept", "text/html")
	appW := httptest.NewRecorder()
	g.ServeHTTP(appW, appReq)
	if appW.Code != http.StatusNotFound || appW.Body.String() != "custom app 404 body\n" {
		t.Fatalf("real app 404 altered: %d %q", appW.Code, appW.Body.String())
	}

	// Nested or non-matching hosts under the gateway also serve the HTML 404 page for browsers.
	nestedReq := httptest.NewRequest(http.MethodGet, "https://a.b."+domain+"/", nil)
	nestedReq.Header.Set("Accept", "text/html")
	nestedW := httptest.NewRecorder()
	g.ServeHTTP(nestedW, nestedReq)
	if nestedW.Code != http.StatusNotFound || !strings.HasPrefix(nestedW.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("nested host browser 404 got %d %q", nestedW.Code, nestedW.Header().Get("Content-Type"))
	}
}

func TestWakeStreamEndToEndSleepToZero(t *testing.T) {
	const (
		appID        = "d-abc123456789012"
		deploymentID = "d-abc123456789012-dep-1"
		domain       = "apps.example.test"
		appHost      = "crew.apps.example.test"
		control      = "https://drop.example.test"
	)

	dir := t.TempDir()
	wakeSock := filepath.Join(dir, "wake-broker.sock")
	hsSock := filepath.Join(dir, "host-services.sock")
	wakeHostsPath := filepath.Join(dir, "wake-hosts.json")

	secret, err := wakebroker.GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := wakebroker.WriteHostsFile(wakeHostsPath, []wakebroker.HostEntry{
		{AppID: appID, Hostnames: []string{appHost}, Secret: secret},
	}); err != nil {
		t.Fatal(err)
	}

	// Upstream NibRunner mock: must receive ZERO requests during wake SSE & ring!
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		_, _ = io.WriteString(w, "woke-microvm")
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	broker := wakebroker.New()
	broker.Keepalive = time.Hour
	wakeL, err := wakebroker.ListenRingSocket(wakeSock)
	if err != nil {
		t.Fatal(err)
	}
	defer wakeL.Close()
	go func() { _ = broker.ServeRingListener(ctx, wakeL) }()

	reg := &wakebroker.HostsRegistry{HostsPath: wakeHostsPath, OnReload: broker.PruneApps}
	gwHandler, err := NewWithWake(upURL.Host, domain, control, broker, reg.Lookup)
	if err != nil {
		t.Fatal(err)
	}
	gwSrv := httptest.NewServer(gwHandler)
	defer gwSrv.Close()

	// Host services server forwarding POST /_drop/wake -> wake-broker.sock.
	hsSrv := &hostservices.Server{
		Socket:  hsSock,
		PeerUID: uint32(os.Getuid()),
		Lookup: func(gotApp, gotDep string) (hostservices.App, bool) {
			if gotApp == appID && gotDep == deploymentID {
				return hostservices.App{AppID: appID, DeploymentID: deploymentID, Bucket: "bkt-test", Region: "eu-north-1"}, true
			}
			return hostservices.App{}, false
		},
		Proxy:    &hostservices.Proxy{},
		WakeRing: wakebroker.NewRingSocketClient(wakeSock).Ring,
	}
	hsL, err := hsSrv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer hsL.Close()
	go func() { _ = hsSrv.Serve(ctx, hsL) }()

	// Mint a topic-scoped pcw1 token for agent-b.
	payloadRaw, _ := json.Marshal(wakebroker.TokenPayload{App: appID, Iat: time.Now().Unix(), Topics: []string{"agent-b"}})
	encoded := base64.RawURLEncoding.EncodeToString(payloadRaw)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("drop-wake-v1\x00"))
	mac.Write([]byte(encoded))
	token := "pcw1." + encoded + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	// Connect watcher to privateingress /.well-known/drop/wake.
	sseCtx, sseCancel := context.WithCancel(context.Background())
	defer sseCancel()
	req, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, gwSrv.URL+wakebroker.PublicWakePath, nil)
	req.Host = appHost
	req.Header.Set("X-Drop-Wake-Token", token)
	resp, err := gwSrv.Client().Do(req)
	if err != nil {
		t.Fatalf("open SSE: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", resp.StatusCode)
	}
	rd := bufio.NewReader(resp.Body)
	if line, err := rd.ReadString('\n'); err != nil || !strings.HasPrefix(line, ": connected ") {
		t.Fatalf("expected connected line, got %q err=%v", line, err)
	}
	_, _ = rd.ReadString('\n')

	// Simulate guest microVM ringing host-services over NibRunner's CONNECT socket:
	// first for agent-a (must be filtered out), then for agent-b (must arrive!).
	sendGuestRing := func(topic string) {
		t.Helper()
		conn, err := net.Dial("unix", hsSock)
		if err != nil {
			t.Fatalf("dial host-services: %v", err)
		}
		defer conn.Close()
		body := fmt.Sprintf(`{"topic":%q}`, topic)
		rawReq := fmt.Sprintf("CONNECT %s %s\nPOST /_drop/wake HTTP/1.1\r\nHost: host-services\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
			appID, deploymentID, len(body), body)
		if _, err := io.WriteString(conn, rawReq); err != nil {
			t.Fatalf("write guest ring: %v", err)
		}
		respBytes, err := io.ReadAll(conn)
		if err != nil || !strings.Contains(string(respBytes), "204 No Content") {
			t.Fatalf("guest ring response = %q err=%v", string(respBytes), err)
		}
	}

	sendGuestRing("agent-a")
	sendGuestRing("agent-b")

	// Read the single SSE wake frame delivered to watcher B.
	var evName, evData string
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if v, ok := strings.CutPrefix(line, "event:"); ok {
			evName = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "data:"); ok {
			evData = strings.TrimSpace(v)
		}
	}
	if evName != "wake" || !strings.Contains(evData, `"seq":2`) || !strings.Contains(evData, `"topic":"agent-b"`) {
		t.Fatalf("unexpected SSE frame: event=%q data=%q", evName, evData)
	}

	// Prove sleep-to-zero: NibRunner upstream was NEVER touched!
	if got := upstreamCalls.Load(); got != 0 {
		t.Fatalf("NibRunner upstream was hit %d times during wake stream; sleeping microVM would have been woken!", got)
	}
}
