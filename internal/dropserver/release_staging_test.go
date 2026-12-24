package dropserver_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func sendReleaseChunk(h *droptest.Hosted, path string, start, end, total int, chunk []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPut, "https://"+droptest.Domain+path, bytes.NewReader(chunk))
	r.TLS, r.Host = nil, droptest.Domain
	r.RemoteAddr = "198.51.100.88:41000"
	r.ContentLength = int64(len(chunk))
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	w := httptest.NewRecorder()
	h.Server.Public().ServeHTTP(w, r)
	return w
}

func TestChunkedReleaseUploadAndOffsetResume(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: droptest.StartManifestProbe(t)})
	_, dev := h.User("chunk-dev@example.test", "developer")
	_, _, node := h.Node("node-a", hostA)
	h.MustOp(h.Token(h.Owner()), "node.set_pool", map[string]any{"node": "node-a", "pool": "shared"})
	ready := reportOf(hostA)
	versions := ready["nibrunner"].(map[string]any)["versions"].(map[string]any)
	versions[dropapi.CustomPublicIngress] = true
	versions["cpuQuarterQuota"] = true
	if code, resp := report(t, h, node, ready); code != 200 {
		t.Fatal(resp)
	}

	// Create custom app via standard build upload first.
	initBody := droptest.ELF(4096, 1)
	initLink := h.MustOp(dev, "developer.build_upload", nil)
	if w := h.Upload(initLink["path"].(string), initBody); w.Code != http.StatusOK {
		t.Fatalf("init build upload: %d %s", w.Code, w.Body)
	}
	app := appOf(t, h.MustOp(dev, "developer.build_create", map[string]any{
		"sha256": sha(initBody), "name": "Chunked App", "multiplier": 1,
	}))
	appID := app["id"].(string)

	// Request upload link with activate: true and upload in sequential Content-Range chunks.
	link := h.MustOp(dev, "developer.upload_link", map[string]any{
		"app": appID, "note": "chunked v2", "activate": true,
	})
	if int64(num(link["max_bytes"])) != dropapi.MaxReleaseBytes || int64(num(link["single_max_bytes"])) != dropapi.MaxSingleUploadBytes || int64(num(link["chunk_bytes"])) != dropapi.ReleaseChunkBytes || link["upload_id"] == "" {
		t.Fatalf("unexpected upload_link metadata: %v", link)
	}
	path := link["path"].(string)
	uploadID := link["upload_id"].(string)
	body := droptest.ELF(12288, 2)
	total := len(body)

	// Out-of-order first chunk is refused with 409 upload_offset_mismatch.
	w := sendReleaseChunk(h, path, 4096, 8191, total, body[4096:8192])
	if w.Code != http.StatusConflict {
		t.Fatalf("out-of-order chunk = %d %s, want 409", w.Code, w.Body)
	}
	var mismatch map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &mismatch)
	if mismatch["code"] != "upload_offset_mismatch" || num(mismatch["data"].(map[string]any)["received_bytes"]) != 0 {
		t.Fatalf("unexpected mismatch payload: %v", mismatch)
	}

	// Send 3 sequential chunks of 4096 bytes each.
	for i := 0; i < 3; i++ {
		start := i * 4096
		end := start + 4096
		w = sendReleaseChunk(h, path, start, end-1, total, body[start:end])
		wantCode := http.StatusAccepted
		if i == 2 {
			wantCode = http.StatusOK
		}
		if w.Code != wantCode {
			t.Fatalf("chunk %d = %d %s, want %d", i, w.Code, w.Body, wantCode)
		}
	}
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	rel := result["release"].(map[string]any)
	if rel["sha256"] != sha(body) || rel["note"] != "chunked v2" || result["created"] != true || result["deployed"] != true {
		t.Fatalf("unexpected chunked upload result: %v", result)
	}
	// Staging object must be purged after finalization; final release must exist.
	stagingKey, _ := awsx.ReleaseStagingKey(uploadID)
	if _, err := h.Releases.Head(t.Context(), stagingKey); err == nil {
		t.Fatalf("staging object %s was not purged", stagingKey)
	}
	if _, err := h.Releases.Head(t.Context(), "releases/"+sha(body)); err != nil {
		t.Fatalf("final release missing: %v", err)
	}
	// Reusing the spent link returns 404.
	if w := sendReleaseChunk(h, path, 0, total-1, total, body); w.Code != http.StatusNotFound {
		t.Fatalf("reused link = %d, want 404", w.Code)
	}
}

func TestChunkedPrivateBuildUpload(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{ProbeSocket: droptest.StartManifestProbe(t)})
	_, dev := h.User("chunk-builder@example.test", "developer")

	link := h.MustOp(dev, "developer.build_upload", nil)
	path := link["path"].(string)
	uploadID := link["upload_id"].(string)
	body := droptest.ELF(8192, 9)
	total := len(body)

	w1 := sendReleaseChunk(h, path, 0, 4095, total, body[:4096])
	if w1.Code != http.StatusAccepted {
		t.Fatalf("build chunk 1 = %d %s, want 202", w1.Code, w1.Body)
	}
	w2 := sendReleaseChunk(h, path, 4096, total-1, total, body[4096:])
	if w2.Code != http.StatusOK {
		t.Fatalf("build chunk 2 = %d %s, want 200", w2.Code, w2.Body)
	}
	var info map[string]any
	if err := json.Unmarshal(w2.Body.Bytes(), &info); err != nil || info["sha256"] != sha(body) || info["product"] == "" {
		t.Fatalf("unexpected chunked build result: %v %v", info, err)
	}
	stagingKey, _ := awsx.ReleaseStagingKey(uploadID)
	if _, err := h.Releases.Head(t.Context(), stagingKey); err == nil {
		t.Fatalf("staging object %s was not purged", stagingKey)
	}
	st := h.MustOp(dev, "developer.build_status", nil)
	if st["pending_upload"] != false || st["build"].(map[string]any)["sha256"] != sha(body) {
		t.Fatalf("build_status after chunked upload = %v", st)
	}
}

func TestDirectS3PresignedReleaseAndBuildComplete(t *testing.T) {
	memReleases := awsx.NewMemBlobStore()
	presignedStore, err := awsx.StartPresignedFakeReleaseStore(memReleases)
	if err != nil {
		t.Fatal(err)
	}
	defer presignedStore.Close()
	h := droptest.NewHosted(t, droptest.Options{
		Releases:    presignedStore,
		ProbeSocket: droptest.StartManifestProbe(t),
	})

	_, dev := h.User("s3-dev@example.test", "developer")
	_, otherDev := h.User("s3-other@example.test", "developer")
	_, user := h.User("s3-user@example.test", "user")
	admin := h.Token(h.Owner())

	_, _, node := h.Node("s3-node", hostA)
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "s3-node", "pool": "shared"})
	ready := reportOf(hostA)
	versions := ready["nibrunner"].(map[string]any)["versions"].(map[string]any)
	versions[dropapi.CustomPublicIngress] = true
	versions["cpuQuarterQuota"] = true
	if code, resp := report(t, h, node, ready); code != 200 {
		t.Fatal(resp)
	}

	// 1. Direct S3 presigned build upload -> developer.build_complete -> developer.build_create
	buildBody := droptest.ELF(6144, 7)
	buildLink := h.MustOp(dev, "developer.build_upload", nil)
	directBuild, _ := buildLink["direct_upload"].(map[string]any)
	if directBuild == nil || directBuild["url"] == "" || buildLink["upload_id"] == "" {
		t.Fatalf("expected direct_upload from developer.build_upload: %v", buildLink)
	}
	buildUploadID := buildLink["upload_id"].(string)

	// Role and tenant isolation on developer.build_complete
	wantError(t, h.Op(user, "developer.build_complete", map[string]any{"upload_id": buildUploadID}), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(admin, "developer.build_complete", map[string]any{"upload_id": buildUploadID}), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(otherDev, "developer.build_complete", map[string]any{"upload_id": buildUploadID}), 404, dropapi.CodeNotFound)
	// Before uploading to S3, build_complete answers 409 upload_missing.
	wantError(t, h.Op(dev, "developer.build_complete", map[string]any{"upload_id": buildUploadID}), 409, "upload_missing")

	// Direct PUT to presigned S3 URL (bypassing Drop's upload route completely).
	putToPresigned(t, directBuild, buildBody)

	completedBuild := h.MustOp(dev, "developer.build_complete", map[string]any{"upload_id": buildUploadID})
	if completedBuild["sha256"] != sha(buildBody) || completedBuild["product"] == "" {
		t.Fatalf("unexpected build_complete result: %v", completedBuild)
	}
	// Staging object purged; one-time completion cannot be replayed.
	buildStagingKey, _ := awsx.ReleaseStagingKey(buildUploadID)
	if _, err := memReleases.Head(t.Context(), buildStagingKey); err == nil {
		t.Fatalf("build staging object %s was not purged", buildStagingKey)
	}
	wantError(t, h.Op(dev, "developer.build_complete", map[string]any{"upload_id": buildUploadID}), 404, dropapi.CodeNotFound)

	app := appOf(t, h.MustOp(dev, "developer.build_create", map[string]any{
		"sha256": sha(buildBody), "name": "Direct S3 App", "multiplier": 1,
	}))
	appID := app["id"].(string)

	// 2. Direct S3 presigned release upload -> developer.upload_complete (with activate: true)
	relBody := droptest.ELF(8192, 11)
	relLink := h.MustOp(dev, "developer.upload_link", map[string]any{
		"app": appID, "note": "direct s3 v2", "activate": true, "bytes": len(relBody), "sha256": sha(relBody),
	})
	directRel, _ := relLink["direct_upload"].(map[string]any)
	if directRel == nil || directRel["url"] == "" || relLink["upload_id"] == "" {
		t.Fatalf("expected direct_upload from developer.upload_link: %v", relLink)
	}
	relUploadID := relLink["upload_id"].(string)

	// Role and tenant isolation on developer.upload_complete
	wantError(t, h.Op(user, "developer.upload_complete", map[string]any{"upload_id": relUploadID}), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(admin, "developer.upload_complete", map[string]any{"upload_id": relUploadID}), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(otherDev, "developer.upload_complete", map[string]any{"upload_id": relUploadID}), 404, dropapi.CodeNotFound)
	wantError(t, h.Op(dev, "developer.upload_complete", map[string]any{"upload_id": relUploadID}), 409, "upload_missing")

	putToPresigned(t, directRel, relBody)

	completedRel := h.MustOp(dev, "developer.upload_complete", map[string]any{"upload_id": relUploadID})
	rel := completedRel["release"].(map[string]any)
	if rel["sha256"] != sha(relBody) || rel["note"] != "direct s3 v2" || completedRel["created"] != true || completedRel["deployed"] != true {
		t.Fatalf("unexpected upload_complete result: %v", completedRel)
	}
	relStagingKey, _ := awsx.ReleaseStagingKey(relUploadID)
	if _, err := memReleases.Head(t.Context(), relStagingKey); err == nil {
		t.Fatalf("release staging object %s was not purged", relStagingKey)
	}
	if _, err := memReleases.Head(t.Context(), "releases/"+sha(relBody)); err != nil {
		t.Fatalf("promoted release missing: %v", err)
	}
	wantError(t, h.Op(dev, "developer.upload_complete", map[string]any{"upload_id": relUploadID}), 404, dropapi.CodeNotFound)
}

func putToPresigned(t *testing.T, signed map[string]any, body []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, signed["url"].(string), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(len(body))
	if headers, ok := signed["headers"].(map[string]any); ok {
		for k, v := range headers {
			req.Header.Set(k, v.(string))
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("direct presigned PUT status = %d, want 200", resp.StatusCode)
	}
}
