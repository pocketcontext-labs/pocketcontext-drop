package dropserver_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

// fakeBarrier stands in for Litestream's control socket. check runs inside
// Wait, so a test can look at what is committed at that moment.
type fakeBarrier struct {
	mu    sync.Mutex
	fail  bool
	calls int
	check func()
}

func (b *fakeBarrier) Wait(context.Context) error {
	b.mu.Lock()
	b.calls++
	fail, check := b.fail, b.check
	b.mu.Unlock()
	if check != nil {
		check()
	}
	if fail {
		return errors.New("synthetic replica outage")
	}
	return nil
}

func (b *fakeBarrier) set(fail bool) {
	b.mu.Lock()
	b.fail = fail
	b.mu.Unlock()
}

func (b *fakeBarrier) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

func useBarrier(h *droptest.Hosted, b *fakeBarrier) {
	dropserver.SetServices(h.App, dropserver.Services{Secrets: h.Secrets, Releases: h.Releases, AppDomain: droptest.AppDomain, Replica: b})
}

func pendingDeletions(t *testing.T, h *droptest.Hosted) int {
	t.Helper()
	var n int
	if err := h.App.DB().NewQuery("SELECT count(*) FROM drop_secret_deletions").Row(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestSecretSetAnswersAfterReplica: secret.set waits for the replica after its
// commit (the wait sees the committed pin, so it runs outside the
// transaction), and a failed wait answers a retriable 503 while the pinned
// version stays committed and readable in the store.
func TestSecretSetAnswersAfterReplica(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, owner := h.User("barrier-owner@example.test", "developer")
	id := newApp(t, h, owner, "barrier")
	b := &fakeBarrier{}
	useBarrier(h, b)
	committed := -1
	b.check = func() {
		var n int
		if err := h.App.DB().NewQuery("SELECT count(*) FROM app_secret_names WHERE name='TOKEN'").Row(&n); err == nil {
			committed = n
		}
	}
	h.MustOp(owner, "secret.set", map[string]any{"app": id, "name": "TOKEN", "value": "one"})
	if b.count() != 1 || committed != 1 {
		t.Fatalf("barrier calls %d, committed rows seen during the wait %d", b.count(), committed)
	}
	b.check = nil
	b.set(true)
	got := h.Op(owner, "secret.set", map[string]any{"app": id, "name": "TOKEN", "value": "two"})
	if got.Status != 503 || got.Error["code"] != dropapi.CodeReplicaUnavailable {
		t.Fatalf("%d %s", got.Status, got.Raw)
	}
	path := "/drop/apps/" + id + "/TOKEN"
	if v, err := h.Secrets.Get(context.Background(), path, 2); err != nil || v != "two" {
		t.Fatal("the committed version is not in the store")
	}
	if v, err := h.Secrets.Get(context.Background(), path, 1); err != nil || v != "one" {
		t.Fatal("the previous version, pinned by an older replica, is gone")
	}
}

// TestSecretDeleteWaitsForReplica: the SSM delete of secret.delete happens only
// once the replica holds the removal. On failure the value stays, the cleanup
// entry stays, the caller gets 503, a recreation is refused rather than deleting
// inside its transaction, and the cleanup worker finishes once the replica answers.
func TestSecretDeleteWaitsForReplica(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, owner := h.User("barrier-delete@example.test", "developer")
	id := newApp(t, h, owner, "barrier-delete")
	b := &fakeBarrier{}
	useBarrier(h, b)
	path := "/drop/apps/" + id + "/TOKEN"
	h.MustOp(owner, "secret.set", map[string]any{"app": id, "name": "TOKEN", "value": "kept"})

	b.set(true)
	got := h.Op(owner, "secret.delete", map[string]any{"app": id, "name": "TOKEN"})
	if got.Status != 503 || got.Error["code"] != dropapi.CodeReplicaUnavailable {
		t.Fatalf("%d %s", got.Status, got.Raw)
	}
	if v, err := h.Secrets.Get(context.Background(), path, 1); err != nil || v != "kept" {
		t.Fatal("the SSM delete ran without the replica")
	}
	if pendingDeletions(t, h) != 1 {
		t.Fatal("the deletion was not left queued")
	}
	dropserver.CleanSecretsOnceForTest(context.Background(), h.App)
	if _, err := h.Secrets.Get(context.Background(), path, 1); err != nil || pendingDeletions(t, h) != 1 {
		t.Fatal("the cleanup worker deleted without the replica")
	}
	b.set(false)
	got = h.Op(owner, "secret.set", map[string]any{"app": id, "name": "TOKEN", "value": "again"})
	if got.Status != 503 || got.Error["code"] != dropapi.CodeReplicaUnavailable {
		t.Fatalf("recreation during a pending deletion: %d %s", got.Status, got.Raw)
	}
	dropserver.CleanSecretsOnceForTest(context.Background(), h.App)
	if _, err := h.Secrets.Get(context.Background(), path, 1); err == nil || pendingDeletions(t, h) != 0 {
		t.Fatal("the cleanup worker did not finish the deletion")
	}
	h.MustOp(owner, "secret.set", map[string]any{"app": id, "name": "TOKEN", "value": "again"})

	// With the replica answering, delete and SSM delete follow at once.
	h.MustOp(owner, "secret.delete", map[string]any{"app": id, "name": "TOKEN"})
	if _, err := h.Secrets.Get(context.Background(), path, 1); err == nil || pendingDeletions(t, h) != 0 {
		t.Fatal("the deletion did not finish after the barrier")
	}
}

// TestNodeSecretAndDesiredWaitForReplica: a node's password is answered, and
// a desired document served, only once the replica holds them.
func TestNodeSecretAndDesiredWaitForReplica(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, _, token := h.Node("barrier-node", "barrier-host")
	b := &fakeBarrier{}
	useBarrier(h, b)
	if w := h.Request("GET", dropapi.AgentDesiredRoute, token, ""); w.Code != 200 || b.count() != 1 {
		t.Fatalf("desired %d, barrier calls %d", w.Code, b.count())
	}
	b.set(true)
	if w := h.Request("GET", dropapi.AgentDesiredRoute, token, ""); w.Code != 503 {
		t.Fatalf("desired without the replica: %d %s", w.Code, w.Body.String())
	}
	owner := h.Token(h.Owner())
	got := h.Op(owner, "node.create", map[string]any{"name": "barrier-two", "host_id": "barrier-host-two"})
	if got.Status != 503 || got.Error["code"] != dropapi.CodeReplicaUnavailable {
		t.Fatalf("node.create: %d %s", got.Status, got.Raw)
	}
	if got.Result != nil || strings.Contains(got.Raw, "password") {
		t.Fatal("the password left without the replica")
	}
}

// TestMailWaitsForReplica: a queued message leaves only once the replica holds
// it; otherwise the worker gives its lease back without spending an attempt.
func TestMailWaitsForReplica(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	sent := 0
	h.App.OnMailerSend().BindFunc(func(e *core.MailerEvent) error { sent++; return nil })
	if r := h.Request("POST", "/api/drop/waitlist/request", "", `{"email":"barrier-mail@example.test","terms_version":"2026-11-26-waitlist"}`); r.Code != 202 {
		t.Fatal(r.Body.String())
	}
	b := &fakeBarrier{fail: true}
	useBarrier(h, b)
	did, err := dropserver.DeliverWaitMailForTest(h.App)
	if err != nil || did || sent != 0 {
		t.Fatalf("did %v err %v sent %d", did, err, sent)
	}
	var attempts int
	if err := h.App.DB().NewQuery("SELECT attempts FROM drop_waitlist_mail WHERE state='queued'").Row(&attempts); err != nil || attempts != 0 {
		t.Fatalf("lease not returned: attempts %d %v", attempts, err)
	}
	if _, err := h.App.DB().NewQuery("UPDATE drop_waitlist_mail SET due=0").Execute(); err != nil {
		t.Fatal(err)
	}
	b.set(false)
	if did, err := dropserver.DeliverWaitMailForTest(h.App); err != nil || !did || sent != 1 {
		t.Fatalf("did %v err %v sent %d", did, err, sent)
	}
}
