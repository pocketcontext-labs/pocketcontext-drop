package dropserver_test

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/agent"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func TestPrivateDeveloperRelease(t *testing.T) {
	for _, withManifest := range []bool{false, true} {
		t.Run(fmt.Sprintf("manifest=%t", withManifest), func(t *testing.T) {
			testPrivateDeveloperRelease(t, withManifest)
		})
	}
}

func testPrivateDeveloperRelease(t *testing.T, withManifest bool) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "probe")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	done := make(chan error, 1)
	go func() {
		c, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		line, err := r.ReadString('\n')
		if err == nil {
			var digest string
			var size int64
			if _, err = fmt.Sscan(line, &digest, &size); err == nil {
				_, err = io.CopyN(io.Discard, r, size)
			}
		}
		if err == nil {
			reply := `{"Outcome":"invalid"}`
			if withManifest {
				manifest := strings.NewReplacer(`"s3_replica",`, "", `"minimum":`, `"optional":["s3_replica"],"minimum":`).Replace(validCrewManifest)
				reply = `{"outcome":"success","manifest":` + manifest + `}`
			}
			_, err = io.WriteString(c, reply)
		}
		done <- err
	}()
	store := awsx.NewMemBlobStore()
	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: socket, Releases: store})
	h.Releases = store
	owner := h.Owner()
	admin := h.Token(owner)
	joe, user := h.User("private-developer@example.test", "user")
	_, other := h.User("other-private@example.test", "user")
	wantError(t, h.Op(user, "developer.build_upload", nil), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(admin, "developer.build_upload", nil), 403, dropapi.CodeForbidden)
	h.MustOp(admin, "user.set", map[string]any{"user": joe.Id, "role": "developer"})
	fields := map[string]any{"name": "Developer build"}
	if withManifest {
		fields["executable_name"] = "crew"
		fields["hook_port"] = 8081
		fields["crew_owner_email"] = joe.Email()
		fields["sign_in_email_enabled"] = true
		fields["crew_enrollment"] = "fresh"
	}
	id := newDevAppWith(t, h, user, "private-build", fields)
	app := appOf(t, h.MustOp(user, "app.get", map[string]any{"app": id}))
	if app["developer_private"] != true {
		t.Fatal(app)
	}
	ref := map[string]any{"app": id}
	path := h.MustOp(user, "developer.upload_link", ref)["path"].(string)
	raw := droptest.ELF(8192, 67)
	res := upload(t, h, path, raw)
	if res.Status != 200 {
		t.Fatal(res.Raw)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	rel := res.Result.Release
	if rel.SHA256 != sha(raw) || rel.S3Key != "releases/"+sha(raw) {
		t.Fatal(rel)
	}
	if _, err := h.Releases.Head(t.Context(), "releases/"+sha(raw)); err != nil {
		t.Fatalf("custom developer executable missing plaintext object in S3: %v", err)
	}
	var global int
	if err := h.App.DB().NewQuery("SELECT COUNT(*) FROM drop_beta_catalog").Row(&global); err != nil || global != 0 {
		t.Fatal("private inspection registered public digest", global, err)
	}
	wantError(t, h.Op(other, "release.list", ref), 404, dropapi.CodeNotFound)
	deploy := map[string]any{"app": id, "release": rel.ID}
	wantError(t, h.Op(other, "developer.deploy", deploy), 403, dropapi.CodeForbidden)
	_, _, oldNode := h.Node("old-node", hostA)
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "old-node", "pool": "shared"})
	if code, _ := report(t, h, oldNode, reportOf(hostA)); code != 200 {
		t.Fatal(code)
	}
	wantError(t, h.Op(user, "developer.deploy", deploy), 409, "no_capacity")
	_, _, node := h.Node("new-node", hostB)
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "new-node", "pool": "shared"})
	ready := reportOf(hostB)
	versions := ready["nibrunner"].(map[string]any)["versions"].(map[string]any)
	versions[dropapi.CustomPublicIngress] = true
	if code, _ := report(t, h, node, ready); code != 200 {
		t.Fatal(code)
	}
	h.MustOp(user, "developer.deploy", deploy)
	if withManifest {
		// A resize must continue to honor the installed private manifest.
		wantError(t, h.Op(user, "app.set", map[string]any{"app": id, "http_port": 9090}), 400, dropapi.CodeInvalidInput)
	}
	d, _ := desired(t, h, node)
	wantHost := app["hostname"].(string)
	if len(d.Apps) != 1 || d.Apps[0].PrivateRoute != nil || d.Apps[0].Release.PrivateKey != "" || !d.Apps[0].DeveloperPrivate || d.Apps[0].Release.S3Key != "releases/"+sha(raw) || len(d.Apps[0].Hostnames) != 1 || d.Apps[0].Hostnames[0].Hostname != wantHost || d.Apps[0].Hostnames[0].Kind != "platform" {
		t.Fatalf("unexpected desired app for plaintext custom release: %+v", d.Apps)
	}
	// Recreate the persisted state of an app placed before public custom
	// routing. The upgraded agent's first capability report must switch
	// that same deployment and volume to the normal platform hostname.
	if _, err := h.App.DB().NewQuery("UPDATE apps SET hostname='' WHERE id={:id}").Bind(dbx.Params{"id": id}).Execute(); err != nil {
		t.Fatal(err)
	}
	delete(versions, dropapi.CustomPublicIngress)
	versions["privateIngress"] = true
	if code, resp := report(t, h, node, ready); code != 200 {
		t.Fatal(resp)
	}
	before, _ := desired(t, h, node)
	if len(before.Apps) != 1 || before.Apps[0].PrivateRoute == nil || before.Apps[0].PrivateRoute.Hostname != wantHost {
		t.Fatal("legacy agent lost its placed route")
	}
	versions[dropapi.CustomPublicIngress] = true
	if code, resp := report(t, h, node, ready); code != 200 {
		t.Fatal(resp)
	}
	after, _ := desired(t, h, node)
	if len(after.Apps) != 1 || after.DesiredSeq <= before.DesiredSeq || after.Apps[0].PrivateRoute != nil || len(after.Apps[0].Hostnames) != 1 || after.Apps[0].Hostnames[0].Hostname != wantHost || after.Apps[0].DeploymentID != before.Apps[0].DeploymentID || after.Apps[0].Volume.VolumeID != before.Apps[0].Volume.VolumeID {
		t.Fatal("placed custom app did not reconcile to its public route")
	}
	inactive, _ := desired(t, h, oldNode)
	if len(inactive.Apps) != 0 {
		t.Fatal("other node received custom app")
	}
	stager := agent.Stager{Dir: filepath.Join(dir, "artifacts"), Blobs: h.Releases, Cache: map[string]agent.ArtifactInfo{}}
	if err := stager.Stage(t.Context(), d.Apps[0].Release); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(stager.Dir, rel.SHA256))
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatal("staged bytes differ", err)
	}
	wantError(t, h.Op(user, "developer.submit", deploy), 400, dropapi.CodeInvalidInput)
	path = h.MustOp(user, "developer.upload_link", ref)["path"].(string)
	h.MustOp(admin, "user.set", map[string]any{"user": joe.Id, "role": "user"})
	wantUploadError(t, upload(t, h, path, raw), 404, dropapi.CodeUploadLinkInvalid)
	wantError(t, h.Op(user, "developer.deploy", deploy), 403, dropapi.CodeForbidden)
	if withManifest {
		testCatalogSourceDeletion(t, h, user, node, id, rel)
	}
}

func TestDeveloperUploadActivateAndLogTailIsolation(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: droptest.StartFakeProbe(t)})
	_, _, nodeToken := readyBetaNode(t, h, "dev-fast-node", hostA)
	admin := h.Token(h.Owner())
	dev, devToken := h.User("fast-dev@example.test", "developer")
	_, otherToken := h.User("other-dev@example.test", "developer")

	appID := newDevApp(t, h, devToken, "dev-fast-app")

	// One-shot developer.upload_link with activate:true places and deploys on upload.
	link := h.MustOp(devToken, "developer.upload_link", map[string]any{
		"app":      appID,
		"note":     "dev iteration 1",
		"activate": true,
	})
	if link["activate"] != true {
		t.Fatalf("expected activate=true, got %v", link)
	}
	raw := droptest.ELF(4096, 91)
	res := upload(t, h, link["path"].(string), raw)
	if res.Status != 200 || !res.Result.Created || !res.Result.Deployed || !res.Result.Release.Current {
		t.Fatalf("activate upload failed: status=%d body=%s", res.Status, res.Raw)
	}
	dep1 := res.Result.DeploymentID
	if dep1 == "" {
		t.Fatalf("expected non-empty deployment_id: %+v", res.Result)
	}

	// Second one-shot upload with new bytes immediately bumps deployment without calling developer.deploy.
	link2 := h.MustOp(devToken, "developer.upload_link", map[string]any{
		"app":      appID,
		"note":     "dev iteration 2",
		"activate": true,
	})
	raw2 := droptest.ELF(4096, 92)
	res2 := upload(t, h, link2["path"].(string), raw2)
	if res2.Status != 200 || !res2.Result.Created || !res2.Result.Deployed || res2.Result.DeploymentID == dep1 {
		t.Fatalf("second activate upload failed: status=%d body=%s", res2.Status, res2.Raw)
	}
	dep2 := res2.Result.DeploymentID

	// Report a logTail for the matching deployment of the developer-private app.
	rep := reportOf(hostA)
	rep["apps"] = []map[string]any{{
		"appId":        "d-" + appID,
		"deploymentId": dep2,
		"phase":        "running",
		"message":      "",
		"logTail":      "stdout: server ready\nstderr: warning sample\n",
	}}
	if code, body := report(t, h, nodeToken, rep); code != 200 {
		t.Fatalf("report failed: %d %s", code, body)
	}

	// Owner sees log_tail in app.status; admin sees status metadata (never log_tail); other developers get 404.
	devStatus := h.MustOp(devToken, "app.status", map[string]any{"app": appID})
	if devStatus["log_tail"] != "stdout: server ready\nstderr: warning sample\n" {
		t.Fatalf("developer owner missing log_tail: %v", devStatus)
	}
	adminStatus := h.MustOp(admin, "app.status", map[string]any{"app": appID})
	if adminStatus["phase"] != "running" || (adminStatus["log_tail"] != nil && adminStatus["log_tail"] != "") {
		t.Fatalf("admin app.status unexpected: %v", adminStatus)
	}
	wantError(t, h.Op(otherToken, "app.status", map[string]any{"app": appID}), 404, dropapi.CodeNotFound)

	// Stale deployment logTail is not surfaced.
	staleRep := reportOf(hostA)
	staleRep["apps"] = []map[string]any{{
		"appId":        "d-" + appID,
		"deploymentId": dep1,
		"phase":        "deploying",
		"logTail":      "stderr: old dep output\n",
	}}
	if code, body := report(t, h, nodeToken, staleRep); code != 200 {
		t.Fatalf("stale report failed: %d %s", code, body)
	}
	staleStatus := h.MustOp(devToken, "app.status", map[string]any{"app": appID})
	if staleStatus["log_tail"] != nil && staleStatus["log_tail"] != "" {
		t.Fatalf("stale deployment leaked log_tail: %v", staleStatus)
	}
	_ = dev
}
