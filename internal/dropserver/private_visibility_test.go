package dropserver_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/leakscan"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/privateblob"
)

func TestAdminVisibilityKillSwitchAndLegacyPrivateBlob(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "probe")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: socket})
	operator := h.Token(h.Owner())
	account, developer := h.User("owner-preview@example.test", "user")
	_, otherDev := h.User("other-dev@example.test", "developer")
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
	h.MustOp(operator, "placement.set", map[string]any{"app": public, "node": "preview-node"})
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

	// Store a secret on the custom app and ensure its value NEVER leaks to admin reads.
	secretSentinel := "drop-secret-sentinel-987654321"
	h.MustOp(developer, "secret.set", map[string]any{"app": id, "name": "CUSTOM_TOKEN", "value": secretSentinel})

	// New custom build is stored in plaintext at releases/<sha256> and desired.json uses no PrivateKey.
	if _, err := h.Releases.Head(t.Context(), "releases/"+digest); err != nil {
		t.Fatalf("new custom build missing plaintext S3 object: %v", err)
	}
	dBefore, _ := desired(t, h, nodeToken)
	var customDesired *dropapi.DesiredApp
	for i := range dBefore.Apps {
		if dBefore.Apps[i].AppID == "d-"+id {
			customDesired = &dBefore.Apps[i]
		}
	}
	if customDesired == nil || customDesired.Release.PrivateKey != "" || customDesired.Release.S3Key != "releases/"+digest || !customDesired.DeveloperPrivate {
		t.Fatalf("unexpected desired custom app: %+v", customDesired)
	}

	// Admin CAN read custom apps across all read operations (never secret values!).
	ref := map[string]any{"app": id}
	for _, op := range []string{"app.get", "release.list", "secret.list", "app.status", "usage.get", "event.list"} {
		res := h.Op(operator, op, ref)
		if res.Status != 200 {
			t.Fatalf("admin %s on custom app returned %d: %s", op, res.Status, res.Raw)
		}
		leakscan.Require(t, []leakscan.Sentinel{{Label: "CUSTOM_TOKEN", Value: secretSentinel}}, leakscan.Bytes(op, []byte(res.Raw)))
	}
	// Secret metadata is visible to admin without value.
	secList := h.MustOp(operator, "secret.list", ref)["secrets"].([]any)
	if len(secList) != 1 || secList[0].(map[string]any)["name"] != "CUSTOM_TOKEN" {
		t.Fatalf("admin secret.list unexpected: %v", secList)
	}
	// Admin CANNOT write owner-only operations on another account's custom app.
	for _, writeCase := range []struct {
		op    string
		input map[string]any
	}{
		{"app.rename", map[string]any{"app": id, "name": "Admin Hijack"}},
		{"app.set", map[string]any{"app": id, "name": "Admin Hijack"}},
		{"app.start", ref},
		{"app.stop", ref},
		{"secret.set", map[string]any{"app": id, "name": "CUSTOM_TOKEN", "value": "x"}},
		{"secret.delete", map[string]any{"app": id, "name": "CUSTOM_TOKEN"}},
		{"developer.upload_link", ref},
		{"developer.deploy", map[string]any{"app": id, "release": releaseID}},
	} {
		wantError(t, h.Op(operator, writeCase.op, writeCase.input), 403, dropapi.CodeForbidden)
	}

	// Admin app.list(all=true) includes BOTH catalog and custom apps.
	all := h.MustOp(operator, "app.list", map[string]any{"all": true})["apps"].([]any)
	if len(all) != 2 {
		t.Fatalf("admin app.list(all=true) want 2 apps, got %d: %v", len(all), all)
	}
	// Admin node.list counts BOTH placed apps (catalog + custom).
	nodes := h.MustOp(operator, "node.list", nil)["nodes"].([]any)
	if len(nodes) != 1 || int(nodes[0].(map[string]any)["apps"].(float64)) != 2 {
		t.Fatalf("admin node.list expected 2 placed apps, got %v", nodes)
	}
	// Admin user.directory apps count matches apps_count (2).
	dirUsers := h.MustOp(operator, "user.directory", map[string]any{"search": "owner-preview@example.test"})["users"].([]any)
	if len(dirUsers) != 1 || int(dirUsers[0].(map[string]any)["apps"].(float64)) != 2 {
		t.Fatalf("admin user.directory expected 2 apps, got %v", dirUsers)
	}

	// PocketBase collection rules allow admin reads for custom apps and refuse other non-owner developers.
	for _, pair := range []struct{ collection, id string }{{"apps", id}, {"releases", releaseID}} {
		path := "/api/collections/" + pair.collection + "/records/" + pair.id
		if w := routerGet(h, path, operator); w.Code != 200 {
			t.Fatalf("%s returned %d for admin, want 200", pair.collection, w.Code)
		}
		if w := routerGet(h, path, developer); w.Code != 200 {
			t.Fatalf("%s returned %d for owner, want 200", pair.collection, w.Code)
		}
		if w := routerGet(h, path, otherDev); w.Code != 404 {
			t.Fatalf("%s returned %d for other developer, want 404", pair.collection, w.Code)
		}
	}
	if n := listCount(t, h, "/api/collections/placements/records?filter="+url.QueryEscape("app='"+id+"'"), operator); n != 1 {
		t.Fatalf("admin sees %d placements for custom app, want 1", n)
	}
	if n := listCount(t, h, "/api/collections/events/records?filter="+url.QueryEscape("action='developer.build_create'"), operator); n != 1 {
		t.Fatalf("admin sees %d custom creation events, want 1", n)
	}
	if n := listCount(t, h, "/api/collections/events/records?filter="+url.QueryEscape("action='developer.build_create'"), otherDev); n != 0 {
		t.Fatalf("other developer sees %d custom creation events, want 0", n)
	}

	// Billing visibility: admin sees custom app ID unmasked in ledger and in apps list matching apps_count.
	if _, err := h.App.DB().NewQuery("INSERT INTO drop_credit_ledger(owner,app,kind,delta,source) VALUES ({:owner},{:app},'adjustment',1,'private-test')").Bind(dbx.Params{"owner": account.Id, "app": id}).Execute(); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{operator, developer} {
		input := map[string]any{"account": account.Id, "search": slug, "kind": "adjustment", "limit": 1}
		result := h.MustOp(token, "billing.get", input)
		entries := result["entries"].([]any)
		if len(entries) != 1 || entries[0].(map[string]any)["app"] != id {
			t.Fatalf("billing.get search expected unmasked app %s, got %v", id, entries)
		}
		appsList := result["apps"].([]any)
		if len(appsList) != 2 {
			t.Fatalf("billing.get expected 2 apps matching apps_count, got %d: %v", len(appsList), appsList)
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

	// Admin kill-switch (app.suspend): suspends ONLY the custom app without suspending the owner account or other apps.
	wantError(t, h.Op(developer, "app.suspend", map[string]any{"app": id, "suspended": true}), 403, dropapi.CodeForbidden)
	suspRes := appOf(t, h.MustOp(operator, "app.suspend", map[string]any{
		"app":       id,
		"suspended": true,
		"reason":    "Policy review",
	}))
	if suspRes["admin_suspended"] != true || suspRes["admin_suspended_reason"] != "Policy review" {
		t.Fatalf("unexpected app.suspend result: %v", suspRes)
	}
	// Desired state for the suspended custom app is now stopped; the owner's account is NOT suspended and ordinary app still runs.
	dSusp, _ := desired(t, h, nodeToken)
	for _, a := range dSusp.Apps {
		if a.AppID == "d-"+id && a.DesiredState != "stopped" {
			t.Fatalf("admin-suspended app desired_state = %q, want stopped", a.DesiredState)
		}
	}
	ownerRec, _ := h.App.FindRecordById("users", account.Id)
	if ownerRec.GetBool("suspended") {
		t.Fatal("app.suspend must not suspend the owner account")
	}
	// Owner cannot start, deploy, or create upload links on the suspended app (409 app_suspended),
	// while owner CAN still interact with their other non-suspended app!
	wantError(t, h.Op(developer, "app.start", ref), 409, dropapi.CodeAppSuspended)
	wantError(t, h.Op(developer, "developer.upload_link", ref), 409, dropapi.CodeAppSuspended)
	wantError(t, h.Op(developer, "developer.deploy", map[string]any{"app": id, "release": releaseID}), 409, dropapi.CodeAppSuspended)
	h.MustOp(developer, "app.rename", map[string]any{"app": public, "name": "Still Active"})

	// Resume via app.suspend(suspended=false): desired state returns to on-request and owner can start/upload again.
	resumed := appOf(t, h.MustOp(operator, "app.suspend", map[string]any{"app": id, "suspended": false}))
	if resumed["admin_suspended"] == true {
		t.Fatalf("app still suspended after resume: %v", resumed)
	}
	dResumed, _ := desired(t, h, nodeToken)
	for _, a := range dResumed.Apps {
		if a.AppID == "d-"+id && a.DesiredState != "on-request" {
			t.Fatalf("resumed app desired_state = %q, want on-request", a.DesiredState)
		}
	}
	h.MustOp(developer, "app.start", ref)

	// Backward compatibility: a legacy encrypted privateblob release on a custom app STILL receives its PrivateKey in desired.json
	// and opens cleanly with privateblob.Open.
	legacyMaster := privateblob.NewMaster()
	legacyKey, err := privateblob.Key(legacyMaster, digest)
	if err != nil {
		t.Fatal(err)
	}
	var sealed bytes.Buffer
	if err := privateblob.Seal(&sealed, bytes.NewReader(body), legacyKey, int64(len(body))); err != nil {
		t.Fatal(err)
	}
	sealedSum := sha256.Sum256(sealed.Bytes())
	sealedDigest := hex.EncodeToString(sealedSum[:])
	legacyS3Key, _ := awsx.ReleaseKey(sealedDigest)
	if _, err := h.Releases.PutIfAbsent(t.Context(), legacyS3Key, bytes.NewReader(sealed.Bytes()), int64(sealed.Len()), sealedDigest); err != nil {
		t.Fatal(err)
	}
	appRec, _ := h.App.FindRecordById("apps", id)
	appRec.Set("private_release_master", legacyMaster)
	if err := h.App.Save(appRec); err != nil {
		t.Fatal(err)
	}
	relRec, _ := h.App.FindRecordById("releases", releaseID)
	relRec.Set("s3_key", legacyS3Key)
	if err := h.App.Save(relRec); err != nil {
		t.Fatal(err)
	}
	dLegacy, _ := desired(t, h, nodeToken)
	var legacyDesired *dropapi.DesiredApp
	for i := range dLegacy.Apps {
		if dLegacy.Apps[i].AppID == "d-"+id {
			legacyDesired = &dLegacy.Apps[i]
		}
	}
	if legacyDesired == nil || legacyDesired.Release.PrivateKey != legacyKey || legacyDesired.Release.S3Key != legacyS3Key {
		t.Fatalf("legacy encrypted release did not derive PrivateKey: %+v", legacyDesired)
	}
	var reopened bytes.Buffer
	if err := privateblob.Open(&reopened, bytes.NewReader(sealed.Bytes()), legacyDesired.Release.PrivateKey, int64(len(body))); err != nil || !bytes.Equal(reopened.Bytes(), body) {
		t.Fatalf("legacy encrypted release failed to open: err=%v len=%d", err, reopened.Len())
	}

	// Admin can delete custom app with explicit immutable ID + exact slug, and read deletion receipt.
	del := map[string]any{"app": id, "confirm_slug": slug}
	wantError(t, h.Op(otherDev, "app.delete", del), 404, dropapi.CodeNotFound)
	h.MustOp(operator, "app.delete", del)
	dDel, _ := desired(t, h, nodeToken)
	ack := reportOf(hostA)
	ack["desiredSeq"] = dDel.DesiredSeq
	ack["deleted"] = dDel.Deleted
	if status, result := report(t, h, nodeToken, ack); status != 200 {
		t.Fatal(result)
	}
	if err := dropserver.FinishAppDeletionForTest(t.Context(), h.App, id); err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{operator, developer} {
		r := h.MustOp(tok, "app.deletions", ref)["deletions"].([]any)
		if len(r) != 1 || !r[0].(map[string]any)["completed"].(bool) {
			t.Fatalf("deletion receipt: %v", r)
		}
	}
	if r := h.MustOp(otherDev, "app.deletions", ref)["deletions"].([]any); len(r) != 0 {
		t.Fatalf("other developer saw deletion receipt: %v", r)
	}
	if !strings.Contains(h.Op(operator, "event.list", map[string]any{"all": true}).Raw, slug) {
		t.Fatal("admin event.list(all=true) missing custom app events")
	}
}
