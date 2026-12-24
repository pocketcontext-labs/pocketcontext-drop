package dropserver_test

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func TestPrivateBuildCreateFromInspection(t *testing.T) {
	t.Run("executable", func(t *testing.T) { testPrivateBuild(t, false) })
	t.Run("tar.gz", func(t *testing.T) { testPrivateBuild(t, true) })
}

func tarGzipBuild(t *testing.T, files ...[]byte) []byte {
	t.Helper()
	var output bytes.Buffer
	gz := gzip.NewWriter(&output)
	tw := tar.NewWriter(gz)
	for index, file := range files {
		name := fmt.Sprintf("release/member%d", index)
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(file))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(file); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func testPrivateBuild(t *testing.T, archive bool) {
	socket := filepath.Join(t.TempDir(), "probe")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: socket})
	_, dev := h.User("builder@example.test", "developer")
	_, other := h.User("second@example.test", "developer")
	_, user := h.User("reader@example.test", "user")
	body := droptest.ELF(4096, 5)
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
		line, err := r.ReadString('\n')
		buf := make([]byte, len(body))
		if err != nil || line != fmt.Sprintf("%s %d\n", digest, len(body)) {
			done <- fmt.Errorf("bad probe header %q", line)
			return
		}
		if _, err := io.ReadFull(r, buf); err != nil || !bytes.Equal(buf, body) {
			done <- fmt.Errorf("bad probe body")
			return
		}
		_, err = io.WriteString(c, `{"outcome":"success","manifest":{"schema":"drop.manifest/v1","app":"field-notes","version":"1.2.3","http_port":8040,"hook_port":0,"health":"tcp","hooks":[],"requires":["verified_owner_email"],"minimum":{"cpu_quarters":2,"memory_mib":256,"disk_mib":500}}}`)
		done <- err
	}()
	input := map[string]any{"sha256": digest, "name": "My Field Notes", "multiplier": 2}
	for _, token := range []string{user, h.Token(h.Owner())} {
		wantError(t, h.Op(token, "developer.build_upload", nil), 403, dropapi.CodeForbidden)
		wantError(t, h.Op(token, "developer.build_status", nil), 403, dropapi.CodeForbidden)
		wantError(t, h.Op(token, "developer.build_create", input), 403, dropapi.CodeForbidden)
		wantError(t, h.Op(token, "developer.build_import", map[string]any{"url": "https://example.org/bin"}), 403, dropapi.CodeForbidden)
	}
	wantError(t, h.Op(dev, "developer.build_import", map[string]any{"url": "http://example.org/bin"}), 400, dropapi.CodeInvalidInput)
	if st := h.MustOp(dev, "developer.build_status", nil); st["pending_upload"] != false || st["build"] != nil {
		t.Fatalf("initial build_status = %v, want idle", st)
	}
	link := h.MustOp(dev, "developer.build_upload", nil)
	if st := h.MustOp(dev, "developer.build_status", nil); st["pending_upload"] != true || st["build"] != nil {
		t.Fatalf("pending build_status = %v, want pending_upload=true", st)
	}
	// Another developer never sees dev's pending upload link or inspected build.
	if st := h.MustOp(other, "developer.build_status", nil); st["pending_upload"] != false || st["build"] != nil {
		t.Fatalf("other developer saw pending upload: %v", st)
	}
	// Token never leaks in developer.build_status response.
	uploadToken := strings.TrimPrefix(link["path"].(string), dropapi.UploadRoutePrefix)
	if rawStatus := h.Op(dev, "developer.build_status", nil).Raw; strings.Contains(rawStatus, uploadToken) {
		t.Fatalf("upload token leaked in developer.build_status")
	}
	payload := body
	if archive {
		payload = tarGzipBuild(t, body, []byte("license"))
		for _, invalid := range [][]byte{tarGzipBuild(t, body, body), tarGzipBuild(t, []byte("no executable")), payload[:len(payload)-1]} {
			wantUploadError(t, upload(t, h, link["path"].(string), invalid), 400, dropapi.CodeInvalidRelease)
		}
	}
	reply := h.Upload(link["path"].(string), payload)
	if reply.Code != 200 {
		t.Fatal(reply.Body)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	if err := json.Unmarshal(reply.Body.Bytes(), &info); err != nil || info["sha256"] != digest || info["product"] != "field-notes" || info["version"] != "1.2.3" || num(info["minimum_multiplier"]) != 2 {
		t.Fatal(info, err)
	}
	// After remote PUT completes, developer.build_status returns the inspected build only to dev.
	st := h.MustOp(dev, "developer.build_status", nil)
	inspected, _ := st["build"].(map[string]any)
	if st["pending_upload"] != false || inspected == nil || inspected["sha256"] != digest || inspected["product"] != "field-notes" || inspected["version"] != "1.2.3" || num(inspected["minimum_multiplier"]) != 2 || num(inspected["size_bytes"]) != len(body) || inspected["inspected_at"] == "" || inspected["expires_at"] == "" {
		t.Fatalf("post-upload build_status = %v", st)
	}
	if otherSt := h.MustOp(other, "developer.build_status", nil); otherSt["pending_upload"] != false || otherSt["build"] != nil {
		t.Fatalf("other developer saw inspected build: %v", otherSt)
	}
	wantUploadError(t, upload(t, h, link["path"].(string), body), 404, dropapi.CodeUploadLinkInvalid)
	wantError(t, h.Op(other, "developer.build_create", input), 409, "inspection_expired")
	input["multiplier"] = 0
	wantError(t, h.Op(dev, "developer.build_create", input), 400, dropapi.CodeInvalidInput)
	input["multiplier"] = 1
	wantError(t, h.Op(dev, "developer.build_create", input), 409, "no_capacity")
	_, _, node := h.Node("test-node", hostA)
	h.MustOp(h.Token(h.Owner()), "node.set_pool", map[string]any{"node": "test-node", "pool": "shared"})
	ready := reportOf(hostA)
	versions := ready["nibrunner"].(map[string]any)["versions"].(map[string]any)
	versions[dropapi.CustomPublicIngress] = true
	versions["cpuQuarterQuota"] = true
	if code, resp := report(t, h, node, ready); code != 200 {
		t.Fatal(resp)
	}
	app := appOf(t, h.MustOp(dev, "developer.build_create", input))
	if !strings.HasPrefix(app["slug"].(string), "dev-") || app["developer_private"] != true || app["kind"] != "managed" || app["executable_name"] != "field-notes" || num(app["http_port"]) != 8040 || num(app["memory_mib"]) != 256 || num(app["disk_mib"]) != 2048 {
		t.Fatal(app)
	}
	detail := appOf(t, h.MustOp(dev, "app.get", map[string]any{"app": app["id"]}))
	if detail["private_tiered"] != true || detail["installed_version"] != "1.2.3" {
		t.Fatal(detail)
	}
	resized := appOf(t, h.MustOp(dev, "app.resize", map[string]any{"app": app["id"], "multiplier": 2}))
	if num(resized["memory_mib"]) != 512 || resized["developer_private"] != true {
		t.Fatal(resized)
	}
	r, err := h.App.FindRecordById("apps", app["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	rel, err := h.App.FindRecordById("releases", r.GetString("current_release"))
	if err != nil || rel.GetString("sha256") != digest || rel.GetString("s3_key") != "releases/"+digest || r.GetString("official_product") != "" {
		t.Fatal(rel, err)
	}
	if _, err := h.Releases.Head(t.Context(), "releases/"+digest); err != nil {
		t.Fatalf("custom build missing plaintext release in store: %v", err)
	}
}
