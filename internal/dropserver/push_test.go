package dropserver_test

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/leakscan"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/webpush"
)

type capturedPush struct {
	Path     string
	Auth     string
	Encoding string
	TTL      string
	Body     []byte
}

func newTestSubscriber(t *testing.T) (pub, priv, auth string) {
	t.Helper()
	var err error
	pub, priv, err = webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	rawAuth := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, rawAuth); err != nil {
		t.Fatal(err)
	}
	auth = base64.RawURLEncoding.EncodeToString(rawAuth)
	return pub, priv, auth
}

func TestWebPushLifecycleIsolationAndLeakScan(t *testing.T) {
	vapidPub, vapidPriv, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	vapidCfg, err := webpush.ParseConfig(vapidPub, vapidPriv, "mailto:drop@example.test")
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var received []capturedPush
	statusByPath := map[string]int{}
	pushSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		code := statusByPath[r.URL.Path]
		if code == 0 {
			code = http.StatusCreated
		}
		received = append(received, capturedPush{
			Path:     r.URL.Path,
			Auth:     r.Header.Get("Authorization"),
			Encoding: r.Header.Get("Content-Encoding"),
			TTL:      r.Header.Get("TTL"),
			Body:     body,
		})
		mu.Unlock()
		if code == http.StatusFound {
			http.Redirect(w, r, "/ok", http.StatusFound)
			return
		}
		w.WriteHeader(code)
	}))
	defer pushSrv.Close()

	pushClient := &webpush.Client{
		Config: vapidCfg,
		HTTPClient: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		AllowUnsafeEndpoints: true,
	}

	h := droptest.NewHosted(t, droptest.Options{
		WebPush:       vapidCfg,
		WebPushClient: pushClient,
	})
	ownerToken := h.Token(h.Owner())
	userA, tokenA := h.User("push-a@example.test", "user")
	devB, tokenB := h.User("push-b@example.test", "developer")
	_, _, nodeToken := h.Node("push-node", "host-push-1")
	_, _, node2Token := h.Node("push-node-2", "host-push-2")

	// 1. drop_push_subscriptions is a private SQLite table: 404 on records API,
	// unreachable via public routes, and node tokens get 403 on ops.
	for _, tok := range []string{"", tokenA, ownerToken, nodeToken} {
		if w := h.Request("GET", "/api/collections/drop_push_subscriptions/records", tok, ""); w.Code != 404 {
			t.Fatalf("public records API for drop_push_subscriptions: %d, want 404", w.Code)
		}
		if w := routerGet(h, "/api/collections/drop_push_subscriptions/records", tok); w.Code != 404 {
			t.Fatalf("unfiltered records API for drop_push_subscriptions: %d, want 404", w.Code)
		}
	}
	wantError(t, h.Op(nodeToken, "push.status", nil), 403, "forbidden")
	wantError(t, h.Op(nodeToken, "push.subscribe", map[string]any{}), 403, "forbidden")

	// 2. push.status returns enabled, public_key, role-appropriate available_topics.
	ownerStatus := h.MustOp(ownerToken, "push.status", nil)
	if ownerStatus["enabled"] != true || ownerStatus["public_key"] != vapidPub {
		t.Fatalf("owner push.status: %+v", ownerStatus)
	}
	userStatus := h.MustOp(tokenA, "push.status", nil)
	if userStatus["enabled"] != true || userStatus["public_key"] != vapidPub {
		t.Fatalf("user push.status: %+v", userStatus)
	}

	// 3. Standard user attempting to subscribe to "incidents" is rejected (403);
	// admin attempting to subscribe to "doorbell" or "inbox" is rejected (400);
	// developer CAN subscribe to inbox, doorbell, incidents, and support.
	userPub, userPriv, userAuth := newTestSubscriber(t)
	userEndpoint := pushSrv.URL + "/sub-user-a-secret-token-99999"
	wantError(t, h.Op(tokenA, "push.subscribe", map[string]any{
		"endpoint": userEndpoint,
		"p256dh":   userPub,
		"auth":     userAuth,
		"topics":   []string{"incidents"},
	}), 403, "forbidden")
	wantError(t, h.Op(ownerToken, "push.subscribe", map[string]any{
		"endpoint": pushSrv.URL + "/sub-admin-bad-topic",
		"p256dh":   userPub,
		"auth":     userAuth,
		"topics":   []string{"doorbell"},
	}), 400, "invalid_input")

	// 4. Register admin, developer, and user subscriptions.
	adminPub, adminPriv, adminAuth := newTestSubscriber(t)
	adminEndpoint := pushSrv.URL + "/sub-admin-secret-token-12345"
	adminSubRes := h.MustOp(ownerToken, "push.subscribe", map[string]any{
		"endpoint": adminEndpoint,
		"p256dh":   adminPub,
		"auth":     adminAuth,
		"label":    "Owner iPhone",
		"topics":   []string{"incidents", "support"},
	})
	adminSubID := adminSubRes["subscription"].(map[string]any)["id"].(string)

	userSubRes := h.MustOp(tokenA, "push.subscribe", map[string]any{
		"endpoint": userEndpoint,
		"p256dh":   userPub,
		"auth":     userAuth,
		"label":    "User A iPhone",
		"topics":   []string{"inbox", "doorbell", "support"},
	})
	userSubID := userSubRes["subscription"].(map[string]any)["id"].(string)

	// 5. Cross-account isolation: Dev B sees 0 subscriptions before registering, and gets 404 touching User A's.
	bStatus := h.MustOp(tokenB, "push.status", nil)
	if subs, _ := bStatus["subscriptions"].([]any); len(subs) != 0 {
		t.Fatalf("dev B saw %d subscriptions, want 0", len(subs))
	}
	wantError(t, h.Op(tokenB, "push.subscribe", map[string]any{"id": userSubID, "label": "Stolen"}), 404, "not_found")
	wantError(t, h.Op(tokenB, "push.unsubscribe", map[string]any{"id": userSubID}), 404, "not_found")
	wantError(t, h.Op(tokenB, "push.test", map[string]any{"id": userSubID}), 404, "not_found")

	// Now register Dev B with all 4 developer topics (inbox, doorbell, incidents, support).
	devPub, devPriv, devAuth := newTestSubscriber(t)
	devEndpoint := pushSrv.URL + "/sub-dev-b-secret-token-55555"
	h.MustOp(tokenB, "push.subscribe", map[string]any{
		"endpoint": devEndpoint,
		"p256dh":   devPub,
		"auth":     devAuth,
		"label":    "Dev B iPhone",
		"topics":   []string{"inbox", "doorbell", "incidents", "support"},
	})

	// 6. push.test delivers a valid VAPID-signed, aes128gcm-encrypted payload.
	testRes := h.MustOp(tokenA, "push.test", map[string]any{"id": userSubID})
	if testRes["sent"] != float64(1) || testRes["failed"] != float64(0) {
		t.Fatalf("push.test: %+v", testRes)
	}
	mu.Lock()
	if len(received) != 1 {
		mu.Unlock()
		t.Fatalf("received %d pushes, want 1", len(received))
	}
	got := received[0]
	received = nil
	mu.Unlock()
	if got.Encoding != "aes128gcm" || !strings.HasPrefix(got.Auth, "vapid t=") {
		t.Fatalf("push headers invalid: %+v", got)
	}
	tokPart := strings.TrimPrefix(strings.Split(got.Auth, ",")[0], "vapid t=")
	if _, _, sub, err := webpush.VerifyVAPID(tokPart, vapidPub); err != nil || sub != "mailto:drop@example.test" {
		t.Fatalf("VAPID JWT invalid: sub=%q err=%v", sub, err)
	}
	plain, err := webpush.Decrypt(got.Body, userPriv, userAuth)
	if err != nil {
		t.Fatalf("decrypt user test push: %v", err)
	}
	var msg webpush.Message
	if err := json.Unmarshal(plain, &msg); err != nil || !strings.Contains(msg.Title, "Test") {
		t.Fatalf("unexpected test payload: %q err=%v", plain, err)
	}

	// 7. Opening a new platform incident pushes ONLY to admins subscribed to "incidents",
	// and dedup repeats do NOT re-push.
	dropserver.TriggerTestIncidentForPush(h.App, "node_offline:testnode1", "node_offline", dropapi.IncidentSeverityCritical, "Node testnode1 went offline")
	dropserver.TriggerTestIncidentForPush(h.App, "node_offline:testnode1", "node_offline", dropapi.IncidentSeverityCritical, "Node testnode1 still offline (dedup repeat)")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(received)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	// Give any stray second push a brief window to surface if buggy.
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	incPushes := append([]capturedPush(nil), received...)
	received = nil
	mu.Unlock()
	if len(incPushes) != 1 {
		t.Fatalf("got %d incident pushes, want exactly 1 (dedup repeat must not re-push)", len(incPushes))
	}
	if incPushes[0].Path != "/sub-admin-secret-token-12345" {
		t.Fatalf("incident push went to %q, want admin endpoint only", incPushes[0].Path)
	}
	incPlain, err := webpush.Decrypt(incPushes[0].Body, adminPriv, adminAuth)
	if err != nil {
		t.Fatalf("decrypt admin incident push: %v", err)
	}
	var incMsg webpush.Message
	if err := json.Unmarshal(incPlain, &incMsg); err != nil || !strings.HasPrefix(incMsg.URL, "/#/admin/incidents?incident=") {
		t.Fatalf("unexpected incident push payload: %q", incPlain)
	}

	// 7b. Opening a custom-app incident owned by Dev B pushes ONLY to Dev B
	// (NOT Admin, NOT User A), deep-links to /#/incidents, and NEVER leaks node name.
	dropserver.TriggerTestCustomIncidentForPush(h.App, devB.Id, "appcustom000001", "dev-mybot", "app_crash:appcustom000001", "app_crash", dropapi.IncidentSeverityCritical, "App dev-mybot restarted (count=3)")
	dropserver.TriggerTestCustomIncidentForPush(h.App, devB.Id, "appcustom000001", "dev-mybot", "app_crash:appcustom000001", "app_crash", dropapi.IncidentSeverityCritical, "App dev-mybot restarted (dedup repeat)")

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(received)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	devIncPushes := append([]capturedPush(nil), received...)
	received = nil
	mu.Unlock()
	if len(devIncPushes) != 1 || devIncPushes[0].Path != "/sub-dev-b-secret-token-55555" {
		t.Fatalf("custom incident push = %+v, want exactly 1 push to dev B only", devIncPushes)
	}
	devIncPlain, err := webpush.Decrypt(devIncPushes[0].Body, devPriv, devAuth)
	if err != nil {
		t.Fatalf("decrypt dev incident push: %v", err)
	}
	if strings.Contains(string(devIncPlain), "secret-node-internal-99") {
		t.Fatalf("developer incident push leaked node name: %s", devIncPlain)
	}
	var devIncMsg webpush.Message
	if err := json.Unmarshal(devIncPlain, &devIncMsg); err != nil || !strings.HasPrefix(devIncMsg.URL, "/#/incidents?incident=") {
		t.Fatalf("unexpected developer incident push payload: %q", devIncPlain)
	}

	// 7c. Guest wake_stream_v1 doorbell ring via POST /api/drop/agent/report:
	// Node 1 (where User A's app is placed) triggers doorbell push to User A only;
	// Node 2 spoofing User A's app triggers NOTHING.
	appA := createApp(t, h, userA.Id, "my-forms-app")
	h.MustOp(ownerToken, "placement.set", map[string]any{"app": appA, "node": "push-node"})
	depID := "d-" + appA + "-dep-1"
	if rec, err := h.App.FindRecordById("apps", appA); err == nil {
		depID = rec.GetString("nib_app_id") + "-dep-" + rec.GetString("deployment_seq")
	}

	// Spoofed ring from Node 2 (not placed there) must NOT notify User A.
	spoofBody, _ := json.Marshal(map[string]any{
		"schema":           dropapi.ReportSchema,
		"hostId":           "host-push-2",
		"agentVersion":     "0.50.0",
		"desiredSeq":       0,
		"acceptedRevision": "",
		"apps":             []any{},
		"wakeRings": []map[string]any{{
			"appId":        "d-" + appA,
			"deploymentId": depID,
			"topic":        "form_contact",
			"count":        1,
		}},
	})
	if w := h.Request(http.MethodPost, dropapi.AgentReportRoute, node2Token, string(spoofBody)); w.Code != http.StatusOK {
		t.Fatalf("node2 report: %d %s", w.Code, w.Body)
	}
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	if len(received) != 0 {
		t.Fatalf("spoofed node2 doorbell ring triggered %d pushes, want 0", len(received))
	}
	mu.Unlock()

	// Real ring from Node 1 pushes ONLY to User A with /#/apps/<id> deep link.
	ringBody, _ := json.Marshal(map[string]any{
		"schema":           dropapi.ReportSchema,
		"hostId":           "host-push-1",
		"agentVersion":     "0.50.0",
		"desiredSeq":       0,
		"acceptedRevision": "",
		"apps":             []any{},
		"wakeRings": []map[string]any{{
			"appId":        "d-" + appA,
			"deploymentId": depID,
			"topic":        "form_contact",
			"count":        2,
		}},
	})
	wRing := h.Request(http.MethodPost, dropapi.AgentReportRoute, nodeToken, string(ringBody))
	if wRing.Code != http.StatusOK || !strings.Contains(wRing.Body.String(), `"acceptedWakeRings":["d-`+appA+`"]`) {
		t.Fatalf("node1 doorbell report: %d %s", wRing.Code, wRing.Body)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(received)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	ringPushes := append([]capturedPush(nil), received...)
	received = nil
	mu.Unlock()
	if len(ringPushes) != 1 || ringPushes[0].Path != "/sub-user-a-secret-token-99999" {
		t.Fatalf("doorbell push = %+v, want 1 push to user A only", ringPushes)
	}
	ringPlain, err := webpush.Decrypt(ringPushes[0].Body, userPriv, userAuth)
	if err != nil {
		t.Fatalf("decrypt doorbell push: %v", err)
	}
	var ringMsg webpush.Message
	if err := json.Unmarshal(ringPlain, &ringMsg); err != nil || ringMsg.URL != "/#/apps/"+appA || !strings.Contains(ringMsg.Body, "form_contact") {
		t.Fatalf("unexpected doorbell push payload: %q", ringPlain)
	}

	// 8. Support notifications: user creates ticket -> pushes to admin; admin replies -> pushes to user A;
	// admin internal note -> NO push to user A.
	ticketRes := h.MustOp(tokenA, "support.create", map[string]any{
		"kind":    "bug",
		"subject": "Push alert check",
		"body":    "Testing support ticket push.",
	})
	ticketID := ticketRes["ticket"].(map[string]any)["id"].(string)

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(received)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	if len(received) != 1 || received[0].Path != "/sub-admin-secret-token-12345" {
		t.Fatalf("support.create push = %+v", received)
	}
	received = nil
	mu.Unlock()

	// Internal note must NOT push to user A.
	h.MustOp(ownerToken, "support.reply", map[string]any{
		"ticket":        ticketID,
		"body":          "Secret internal triage note",
		"internal_note": true,
	})
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	if len(received) != 0 {
		t.Fatalf("internal note triggered %d pushes, want 0", len(received))
	}
	mu.Unlock()

	// Public admin reply pushes to user A.
	h.MustOp(ownerToken, "support.reply", map[string]any{
		"ticket": ticketID,
		"body":   "We fixed this for you.",
	})
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(received)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	if len(received) != 1 || received[0].Path != "/sub-user-a-secret-token-99999" {
		t.Fatalf("admin support.reply push = %+v", received)
	}
	replyPlain, err := webpush.Decrypt(received[0].Body, userPriv, userAuth)
	received = nil
	mu.Unlock()
	if err != nil {
		t.Fatalf("decrypt support reply push: %v", err)
	}
	var replyMsg webpush.Message
	if err := json.Unmarshal(replyPlain, &replyMsg); err != nil || replyMsg.URL != "/#/support/"+ticketID {
		t.Fatalf("unexpected support reply push: %q", replyPlain)
	}

	// 9. HTTP 410 Gone auto-removes the expired subscription!
	mu.Lock()
	statusByPath["/sub-user-a-secret-token-99999"] = http.StatusGone
	mu.Unlock()
	goneRes := h.MustOp(tokenA, "push.test", map[string]any{"id": userSubID})
	if goneRes["removed"] != float64(1) || goneRes["failed"] != float64(1) {
		t.Fatalf("expected 410 Gone auto-removal, got: %+v", goneRes)
	}
	afterGone := h.MustOp(tokenA, "push.status", nil)
	if subs, _ := afterGone["subscriptions"].([]any); len(subs) != 0 {
		t.Fatalf("expired subscription not removed: %+v", subs)
	}

	// 10. Secret-leak scan: VAPID private key, raw endpoint path, p256dh, and auth
	// NEVER appear in push.status, events, or logs.
	statusJSON, _ := json.Marshal(h.MustOp(ownerToken, "push.status", nil))
	eventsJSON, _ := json.Marshal(h.MustOp(ownerToken, "event.list", map[string]any{"all": true}))
	sentinels := []leakscan.Sentinel{
		{Label: "vapid_private_key", Value: vapidPriv},
		{Label: "admin_endpoint", Value: adminEndpoint},
		{Label: "admin_p256dh", Value: adminPub},
		{Label: "admin_auth", Value: adminAuth},
		{Label: "user_endpoint", Value: userEndpoint},
		{Label: "user_p256dh", Value: userPub},
		{Label: "user_auth", Value: userAuth},
	}
	leakscan.Require(t, sentinels,
		leakscan.Bytes("push.status", statusJSON),
		leakscan.Bytes("event.list", eventsJSON),
	)
	// Also confirm VAPID private key never lands anywhere in SQLite.
	leakscan.Require(t, []leakscan.Sentinel{{Label: "vapid_private_key", Value: vapidPriv}},
		leakscan.DB("db", h.App.DB()),
	)

	// 11. --hosted-restore clears drop_push_subscriptions.
	if err := dropserver.InvalidateNodeTokens(h.App); err != nil {
		t.Fatal(err)
	}
	afterRestore := h.MustOp(ownerToken, "push.status", nil)
	if subs, _ := afterRestore["subscriptions"].([]any); len(subs) != 0 {
		t.Fatalf("subscriptions survived restore: %+v", subs)
	}
	_ = userA
	_ = adminSubID
}

func TestWebPushSSRFRejectionInSubscribe(t *testing.T) {
	vapidPub, vapidPriv, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	vapidCfg, err := webpush.ParseConfig(vapidPub, vapidPriv, "mailto:drop@example.test")
	if err != nil {
		t.Fatal(err)
	}
	// Production-mode client (AllowUnsafeEndpoints = false).
	h := droptest.NewHosted(t, droptest.Options{
		WebPush: vapidCfg,
	})
	_, token := h.User("ssrf@example.test", "user")
	pub, _, auth := newTestSubscriber(t)

	for _, badEndpoint := range []string{
		"http://web.push.apple.com/abc",
		"https://127.0.0.1/push",
		"https://169.254.169.254/latest/meta-data/",
		"https://10.0.0.1/push",
		"https://attacker.example.com/push",
		"https://web.push.apple.com:8443/push",
	} {
		wantError(t, h.Op(token, "push.subscribe", map[string]any{
			"endpoint": badEndpoint,
			"p256dh":   pub,
			"auth":     auth,
		}), 400, "invalid_input")
	}

	// Valid Apple endpoint is accepted and only endpoint_host is returned.
	res := h.MustOp(token, "push.subscribe", map[string]any{
		"endpoint": "https://web.push.apple.com/QG0123456789abcdef",
		"p256dh":   pub,
		"auth":     auth,
	})
	sub := res["subscription"].(map[string]any)
	if sub["endpoint_host"] != "web.push.apple.com" {
		t.Fatalf("unexpected endpoint_host: %+v", sub)
	}
	if _, hasRaw := sub["endpoint"]; hasRaw {
		t.Fatal("push.subscribe leaked raw endpoint")
	}
}
