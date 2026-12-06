package dropserver_test

import (
	"bufio"
	"io"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func TestPrivateAppMetadataOnlyVisibleToOwner(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "probe")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: socket})
	operator := h.Token(h.Owner())
	account, developer := h.User("owner-preview@example.test", "user")
	h.MustOp(operator, "user.set", map[string]any{"user": account.Id, "role": "developer"})
	_, _, nodeToken := h.Node("preview-node", hostA)
	h.MustOp(operator, "node.set_pool", map[string]any{"node": "preview-node", "pool": "shared"})
	ready := reportOf(hostA)
	versions := ready["nibrunner"].(map[string]any)["versions"].(map[string]any)
	versions[dropapi.CustomPublicIngress] = true
	versions["cpuQuarterQuota"] = true
	if code, resp := report(t, h, nodeToken, ready); code != 200 {
		t.Fatal(resp)
	}
	public := newApp(t, h, developer, "ordinary-app")
	body := droptest.ELF(4096, 17)
	digest := sha(body)
	done := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		if _, err := r.ReadString('\n'); err != nil {
			done <- err
			return
		}
		if _, err := io.CopyN(io.Discard, r, int64(len(body))); err != nil {
			done <- err
			return
		}
		_, err = io.WriteString(c, `{"outcome":"success","manifest":{"schema":"drop.manifest/v1","app":"private-preview","version":"1.0.0","http_port":8080,"hook_port":0,"health":"tcp","hooks":[],"requires":[],"minimum":{"cpu_quarters":1,"memory_mib":256,"disk_mib":512}}}`)
		done <- err
	}()
	link := h.MustOp(developer, "developer.build_upload", nil)
	if reply := h.Upload(link["path"].(string), body); reply.Code != 200 {
		t.Fatal(reply.Body)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	created := appOf(t, h.MustOp(developer, "developer.build_create", map[string]any{"sha256": digest, "name": "Private Preview", "multiplier": 1}))
	id := created["id"].(string)
	slug := created["slug"].(string)
	releaseID := created["current_release"].(string)
	ref := map[string]any{"app": id}
	for _, op := range []string{"app.get", "release.list", "secret.list", "app.status", "usage.get", "event.list", "placement.clear", "catalog.upgrade_app"} {
		wantError(t, h.Op(operator, op, ref), 404, "not_found")
	}
	all := h.MustOp(operator, "app.list", map[string]any{"all": true})["apps"].([]any)
	if len(all) != 1 || all[0].(map[string]any)["id"] != public {
		t.Fatalf("admin app list: %v", all)
	}
	for _, pair := range []struct{ collection, id string }{{"apps", id}, {"releases", releaseID}} {
		path := "/api/collections/" + pair.collection + "/records/" + pair.id
		if w := routerGet(h, path, operator); w.Code != 404 {
			t.Fatalf("%s returned %d for admin", pair.collection, w.Code)
		}
		if w := routerGet(h, path, developer); w.Code != 200 {
			t.Fatalf("%s returned %d for owner", pair.collection, w.Code)
		}
	}
	// Migration 76 regression guard: hosted admins must NOT see private-app placements.
	if n := listCount(t, h, "/api/collections/placements/records?filter="+url.QueryEscape("app='"+id+"'"), operator); n != 0 {
		t.Fatalf("admin sees %d placements for developer_private app", n)
	}
	if w := routerGet(h, "/api/collections/placements/records?filter="+url.QueryEscape("app='"+public+"'"), operator); w.Code != 200 {
		t.Fatalf("admin should still see non-private placements, got %d", w.Code)
	}

	// Known immutable IDs and slugs must not confirm or expose deleted private
	// apps through shared audit, admin billing and deletion receipt interfaces.
	if _, err := h.App.DB().NewQuery("INSERT INTO drop_credit_ledger(owner,app,kind,delta,source) VALUES ({:owner},{:app},'adjustment',1,'private-test')").Bind(dbx.Params{"owner": account.Id, "app": id}).Execute(); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{operator, developer} {
		input := map[string]any{"account": account.Id, "search": slug, "kind": "adjustment", "limit": 1}
		result := h.MustOp(token, "billing.get", input)
		count := len(result["entries"].([]any))
		if (token == operator && count != 0) || (token == developer && count != 1) {
			t.Fatalf("search visibility returned %d entries", count)
		}
	}
	for i := range 2 {
		if r := h.Op(operator, "billing.adjust", map[string]any{"account": account.Id, "microcredits": i + 1}, "adjust-"+strconv.Itoa(i)); r.Status != 200 {
			t.Fatal(r.Raw)
		}
	}
	first := h.MustOp(developer, "billing.get", map[string]any{"kind": "adjustment", "limit": 1})
	firstID := first["entries"].([]any)[0].(map[string]any)["id"].(float64)
	if !first["has_more"].(bool) {
		t.Fatal("missing more entries")
	}
	second := h.MustOp(developer, "billing.get", map[string]any{"kind": "adjustment", "limit": 1, "before": firstID})
	if second["entries"].([]any)[0].(map[string]any)["id"].(float64) >= firstID {
		t.Fatal("repeated cursor")
	}
	assertPrivate := func() {
		t.Helper()
		for _, q := range []struct {
			op    string
			input map[string]any
		}{{"event.list", map[string]any{"all": true}}, {"billing.get", map[string]any{"account": account.Id}}, {"app.deletions", ref}} {
			res := h.Op(operator, q.op, q.input)
			if res.Status != 200 || strings.Contains(res.Raw, id) || strings.Contains(res.Raw, slug) {
				t.Fatalf("private metadata in %s: %s", q.op, res.Raw)
			}
		}
		path := "/api/collections/events/records?filter=" + url.QueryEscape("action='developer.build_create'")
		if n := listCount(t, h, path, operator); n != 0 {
			t.Fatalf("admin sees %d private creation events", n)
		}
	}
	assertPrivate()
	if n := listCount(t, h, "/api/collections/events/records?filter="+url.QueryEscape("action='developer.build_create'"), developer); n != 1 {
		t.Fatalf("owner sees %d private creation events", n)
	}
	del := map[string]any{"app": id, "confirm_slug": slug}
	wantError(t, h.Op(operator, "app.delete", del), 404, "not_found")
	h.MustOp(developer, "app.delete", del)
	assertPrivate()
	d, _ := desired(t, h, nodeToken)
	ack := reportOf(hostA)
	ack["desiredSeq"] = d.DesiredSeq
	ack["deleted"] = d.Deleted
	if status, result := report(t, h, nodeToken, ack); status != 200 {
		t.Fatal(result)
	}
	if err := dropserver.FinishAppDeletionForTest(t.Context(), h.App, id); err != nil {
		t.Fatal(err)
	}
	assertPrivate()
	wantError(t, h.Op(operator, "app.delete", del), 404, "not_found")
	if r := h.MustOp(developer, "app.deletions", ref)["deletions"].([]any); len(r) != 1 || !r[0].(map[string]any)["completed"].(bool) {
		t.Fatalf("owner receipt: %v", r)
	}
}
