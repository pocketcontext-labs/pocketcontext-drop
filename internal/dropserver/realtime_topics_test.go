package dropserver_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/subscriptions"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func registerRealtimeClient(t *testing.T, h *droptest.Hosted, token string, topics ...string) (*subscriptions.DefaultClient, int) {
	t.Helper()
	client := subscriptions.NewDefaultClient()
	h.App.SubscriptionsBroker().Register(client)
	t.Cleanup(func() {
		h.App.SubscriptionsBroker().Unregister(client.Id())
	})
	body, err := json.Marshal(map[string]any{
		"clientId":      client.Id(),
		"subscriptions": topics,
	})
	if err != nil {
		t.Fatal(err)
	}
	w := h.Request(http.MethodPost, "/api/realtime", token, string(body))
	return client, w.Code
}

func waitRealtimeMsg(t *testing.T, client subscriptions.Client, wantName string) map[string]any {
	t.Helper()
	select {
	case msg := <-client.Channel():
		if msg.Name != wantName {
			t.Fatalf("got realtime message name=%q, want %q (data=%s)", msg.Name, wantName, string(msg.Data))
		}
		var out map[string]any
		if err := json.Unmarshal(msg.Data, &out); err != nil {
			t.Fatalf("invalid realtime JSON %q: %v", string(msg.Data), err)
		}
		return out
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for realtime message %q", wantName)
		return nil
	}
}

func assertNoRealtimeMsg(t *testing.T, client subscriptions.Client, label string) {
	t.Helper()
	select {
	case msg := <-client.Channel():
		t.Fatalf("%s unexpectedly received realtime message %q: %s", label, msg.Name, string(msg.Data))
	case <-time.After(50 * time.Millisecond):
	}
}

func TestRealtimeCustomTopicAuthorizationAndIsolation(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	adminTok := h.Token(h.Owner())
	alice, aliceTok := h.User("alice@example.test", "user")
	_, bobTok := h.User("bob@example.test", "user")
	dev1, dev1Tok := h.User("dev1@example.test", "developer")
	_, dev2Tok := h.User("dev2@example.test", "developer")

	// 1. Subscription-time authorization checks.
	if _, code := registerRealtimeClient(t, h, "", "drop_incidents"); code != http.StatusForbidden {
		t.Fatalf("anonymous drop_incidents subscribe: status=%d, want 403", code)
	}
	if _, code := registerRealtimeClient(t, h, "", "drop_support"); code != http.StatusForbidden {
		t.Fatalf("anonymous drop_support subscribe: status=%d, want 403", code)
	}
	if _, code := registerRealtimeClient(t, h, aliceTok, "drop_incidents"); code != http.StatusForbidden {
		t.Fatalf("standard user drop_incidents subscribe: status=%d, want 403", code)
	}

	adminClient, code := registerRealtimeClient(t, h, adminTok, "drop_incidents", "drop_support")
	if code != http.StatusNoContent {
		t.Fatalf("admin subscribe: status=%d, want 204", code)
	}
	aliceClient, code := registerRealtimeClient(t, h, aliceTok, "drop_support")
	if code != http.StatusNoContent {
		t.Fatalf("alice drop_support subscribe: status=%d, want 204", code)
	}
	bobClient, code := registerRealtimeClient(t, h, bobTok, "drop_support")
	if code != http.StatusNoContent {
		t.Fatalf("bob drop_support subscribe: status=%d, want 204", code)
	}
	dev1Client, code := registerRealtimeClient(t, h, dev1Tok, "drop_incidents", "drop_support")
	if code != http.StatusNoContent {
		t.Fatalf("dev1 subscribe: status=%d, want 204", code)
	}
	dev2Client, code := registerRealtimeClient(t, h, dev2Tok, "drop_incidents")
	if code != http.StatusNoContent {
		t.Fatalf("dev2 subscribe: status=%d, want 204", code)
	}

	// 2. Support ticket creation: admin + owner receive; bob does not.
	created := decodeMap[dropapi.SupportTicketResult](t, h.MustOp(aliceTok, "support.create", map[string]any{
		"kind":    "help",
		"subject": "Live support check",
		"body":    "Hello support",
	}))
	tid := created.Ticket.ID
	if msg := waitRealtimeMsg(t, adminClient, "drop_support"); msg["id"] != tid {
		t.Fatalf("admin got wrong ticket id: %v", msg)
	}
	if msg := waitRealtimeMsg(t, aliceClient, "drop_support"); msg["id"] != tid {
		t.Fatalf("alice got wrong ticket id: %v", msg)
	}
	assertNoRealtimeMsg(t, bobClient, "bob after alice ticket create")

	// 3. Admin internal note: ONLY admin receives; owner (alice) must NOT receive.
	h.MustOp(adminTok, "support.reply", map[string]any{
		"ticket":        tid,
		"body":          "Internal triage note",
		"internal_note": true,
	})
	if msg := waitRealtimeMsg(t, adminClient, "drop_support"); msg["id"] != tid {
		t.Fatalf("admin got wrong ticket id for internal note: %v", msg)
	}
	assertNoRealtimeMsg(t, aliceClient, "alice after admin internal note")
	assertNoRealtimeMsg(t, bobClient, "bob after admin internal note")

	// 4. Admin public reply: admin + alice receive; bob does not.
	h.MustOp(adminTok, "support.reply", map[string]any{
		"ticket": tid,
		"body":   "Public answer",
	})
	waitRealtimeMsg(t, adminClient, "drop_support")
	waitRealtimeMsg(t, aliceClient, "drop_support")
	assertNoRealtimeMsg(t, bobClient, "bob after public reply")

	// 5. Status update: admin + alice receive; bob does not.
	h.MustOp(aliceTok, "support.update", map[string]any{
		"ticket": tid,
		"status": "closed",
	})
	waitRealtimeMsg(t, adminClient, "drop_support")
	waitRealtimeMsg(t, aliceClient, "drop_support")
	assertNoRealtimeMsg(t, bobClient, "bob after ticket close")

	// 6. Platform incident: ONLY admin receives; developers do not.
	dropserver.RecordTestIncident(h.App, "plat:test-1", "node_offline", "critical", dropapi.IncidentOriginPlatform, "", "Platform node down")
	waitRealtimeMsg(t, adminClient, "drop_incidents")
	assertNoRealtimeMsg(t, dev1Client, "dev1 after platform incident")
	assertNoRealtimeMsg(t, dev2Client, "dev2 after platform incident")

	// 7. Custom app incident owned by dev1: admin + dev1 receive; dev2 does not.
	dropserver.RecordTestIncident(h.App, "custom:dev1-app-1", "app_crash_loop", "warning", dropapi.IncidentOriginCustom, dev1.Id, "Custom app crash loop")
	waitRealtimeMsg(t, adminClient, "drop_incidents")
	incMsg := waitRealtimeMsg(t, dev1Client, "drop_incidents")
	assertNoRealtimeMsg(t, dev2Client, "dev2 after dev1 custom incident")

	// 8. Incident status update: admin + dev1 receive; dev2 does not.
	incID, _ := incMsg["id"].(string)
	h.MustOp(dev1Tok, "incident.update", map[string]any{
		"incident": incID,
		"status":   "acknowledged",
	})
	waitRealtimeMsg(t, adminClient, "drop_incidents")
	waitRealtimeMsg(t, dev1Client, "drop_incidents")
	assertNoRealtimeMsg(t, dev2Client, "dev2 after dev1 incident update")

	// 8b. Auto-resolve incident by key: admin + dev1 receive; dev2 does not.
	dropserver.ResolveTestIncidentByKey(h.App, "custom:dev1-app-1", "system")
	waitRealtimeMsg(t, adminClient, "drop_incidents")
	waitRealtimeMsg(t, dev1Client, "drop_incidents")
	assertNoRealtimeMsg(t, dev2Client, "dev2 after auto-resolve")

	// 9. Suspended user with an already-open SSE client stops receiving broadcasts.
	alice.Set("suspended", true)
	if err := h.App.Save(alice); err != nil {
		t.Fatal(err)
	}
	h.MustOp(adminTok, "support.reply", map[string]any{
		"ticket": tid,
		"body":   "After suspension",
	})
	waitRealtimeMsg(t, adminClient, "drop_support")
	assertNoRealtimeMsg(t, aliceClient, "suspended alice after admin reply")
}
