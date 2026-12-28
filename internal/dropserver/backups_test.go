package dropserver_test

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropserver"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func syntheticPortableZip(t *testing.T, product string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	mw, err := zw.Create("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mw.Write([]byte(`{"format":"drop-backup/v1","app":"` + product + `","version":"0.45.4","created_at":"2026-12-04T08:00:00Z"}`)); err != nil {
		t.Fatal(err)
	}
	dw, err := zw.Create("local/data.db")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dw.Write([]byte("SQLite format 3\x00synthetic")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Exercise owner isolation and node transfer via the normal hosted route allowlist.
func checkBackupRoundTrip(t *testing.T, h *droptest.Hosted, alice, bob, node string, app map[string]any) {
	args := map[string]any{"app": app["id"]}
	wantError(t, h.Op(bob, "backup.create", args), 404, dropapi.CodeNotFound)
	// Exhausting the overdraft limit blocks both scheduled and manual backups;
	// topping up (or a fresh zero-balance account within overdraft) allows them.
	admin := h.Token(h.Owner())
	if r := h.Op(admin, "billing.configure", map[string]any{
		"pack": 50, "cap": 10000, "starting": 0, "overdraft_limit": 50,
		"euro_micros_per_credit": 10000,
	}); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	aliceRec := appRecord(t, h, app["id"].(string))
	if r := h.Op(admin, "billing.adjust", map[string]any{"account": aliceRec.GetString("owner"), "target_microcredits": -50_000_000}, "exhaust-backups"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	wantError(t, h.Op(alice, "backup.create", args), 409, "backup_credits_required")
	wantError(t, h.Op(alice, "backup.configure", map[string]any{"app": app["id"], "enabled": true}), 409, "backup_credits_required")
	if r := h.Op(alice, "billing.buy", nil, "fund-backups-1"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	// Still at €0.00 after one pack; must return strictly > €0.00 to unblock.
	wantError(t, h.Op(alice, "backup.create", args), 409, "backup_credits_required")
	if r := h.Op(alice, "billing.buy", nil, "fund-backups-2"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	// Manual capture works directly even before automatic backups are enabled.
	capture := h.MustOp(alice, "backup.create", args)
	h.MustOp(alice, "backup.configure", map[string]any{"app": app["id"], "enabled": true})
	wantError(t, h.Op(alice, "backup.create", args), 409, "backup_busy")
	id := capture["backup"].(string)
	wantError(t, h.Op(alice, "backup.delete", map[string]any{"backup": ""}), 400, dropapi.CodeInvalidInput)
	wantError(t, h.Op(bob, "backup.delete", map[string]any{"backup": id}), 404, dropapi.CodeNotFound)
	wantError(t, h.Op(h.Token(h.Owner()), "backup.delete", map[string]any{"backup": id}), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(alice, "backup.delete", map[string]any{"backup": id}), 409, "backup_busy")
	// backup.download_link validation, ownership isolation, and pending-state refusal.
	wantError(t, h.Op(alice, "backup.download_link", map[string]any{"backup": ""}), 400, dropapi.CodeInvalidInput)
	wantError(t, h.Op(alice, "backup.download_link", map[string]any{"backup": "bad-id!"}), 400, dropapi.CodeInvalidInput)
	wantError(t, h.Op(bob, "backup.download_link", map[string]any{"backup": id}), 404, dropapi.CodeNotFound)
	wantError(t, h.Op(h.Token(h.Owner()), "backup.download_link", map[string]any{"backup": id}), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(alice, "backup.download_link", map[string]any{"backup": id}), 409, "backup_not_ready")
	jobs := dropapi.AgentBackupJobsRoute
	upload := jobs + "/" + capture["job"].(string) + "/archive"
	const archive = "archive fixture with content"
	foreign := h.MustOp(h.Token(h.Owner()), "node.create", map[string]any{"name": "other-backup-node", "host_id": hostB})
	_, foreignToken := h.NodeLogin("other-backup-node", foreign["password"].(string))
	if w := h.Request("PUT", upload, foreignToken, archive); w.Code != 404 {
		t.Fatalf("foreign node write %d %s", w.Code, w.Body.String())
	}
	for _, token := range []string{"", bob} {
		w := h.Request("PUT", upload, token, archive)
		if w.Code != 401 && w.Code != 403 {
			t.Fatal("capture denied", w.Code, w.Body.String())
		}
	}
	// Queue time does not consume days from the downloadable retention window.
	if _, err := h.App.DB().NewQuery("UPDATE drop_backups SET created=unixepoch()-86400 WHERE id={:id}").Bind(dbx.Params{"id": id}).Execute(); err != nil {
		t.Fatal(err)
	}
	if w := h.Request("PUT", upload, node, archive); w.Code != 204 {
		t.Fatal("capture", w.Code, w.Body.String())
	}
	var archiveAge int64
	if err := h.App.DB().NewQuery("SELECT unixepoch()-created FROM drop_backups WHERE id={:id}").Bind(dbx.Params{"id": id}).Row(&archiveAge); err != nil || archiveAge >= 86400 {
		t.Fatal("queue time counted against retention", archiveAge, err)
	}
	download := dropapi.BackupDownloadPrefix + id + "/download"
	if w := h.Request("GET", download, bob, ""); w.Code != 404 {
		t.Fatal("foreign download", w.Code)
	}
	if w := h.Request("GET", download, alice, ""); w.Code != 200 || w.Body.String() != archive {
		t.Fatal("download", w.Code, w.Body.String())
	}
	// Fallback tokenized backup.download_link (non-presigned store): happy path,
	// cross-tenant isolation, OnceResult idempotency, audit hygiene, expiry, and restore invalidation.
	wantError(t, h.Op(bob, "backup.download_link", map[string]any{"backup": id}), 404, dropapi.CodeNotFound)
	wantError(t, h.Op(h.Token(h.Owner()), "backup.download_link", map[string]any{"backup": id}), 403, dropapi.CodeForbidden)
	dlLinkRes := h.Op(alice, "backup.download_link", map[string]any{"backup": id}, "dl-link-once-1")
	if dlLinkRes.Status != 200 {
		t.Fatalf("backup.download_link: %d %s", dlLinkRes.Status, dlLinkRes.Raw)
	}
	wantError(t, h.Op(alice, "backup.download_link", map[string]any{"backup": id}, "dl-link-once-1"), 409, dropapi.CodeIdempotencyNoResult)
	dlLink := dlLinkRes.Result
	archiveSHA := sha([]byte(archive))
	wantFilename := "backup-" + id + ".zip"
	if dlLink["backup"] != id || dlLink["method"] != http.MethodGet || dlLink["filename"] != wantFilename ||
		dlLink["bytes"] != float64(len(archive)) || dlLink["sha256"] != archiveSHA {
		t.Fatalf("unexpected backup.download_link metadata: %+v", dlLink)
	}
	if _, err := time.Parse(time.RFC3339, dlLink["expires_at"].(string)); err != nil {
		t.Fatalf("invalid expires_at: %v (%+v)", err, dlLink)
	}
	dlURLStr, _ := dlLink["url"].(string)
	parsedDL, err := url.Parse(dlURLStr)
	if err != nil || !strings.HasPrefix(parsedDL.Path, dropapi.BackupDownloadLinkRoutePrefix) {
		t.Fatalf("expected fallback tokenized download URL, got %q (%v)", dlURLStr, err)
	}
	rawToken := strings.TrimPrefix(parsedDL.Path, dropapi.BackupDownloadLinkRoutePrefix)
	if !dropapi.UploadTokenPattern.MatchString(rawToken) {
		t.Fatalf("invalid download token shape: %q", rawToken)
	}
	if ex, _ := dlLink["example"].(string); !strings.Contains(ex, "curl -fsSL") || !strings.Contains(ex, wantFilename) {
		t.Fatalf("unexpected example command: %q", ex)
	}
	// Downloading via the tokenized URL works without Drop auth headers and sets security headers.
	if w := h.Request("GET", parsedDL.Path, "", ""); w.Code != 200 || w.Body.String() != archive ||
		w.Header().Get("Cache-Control") != "private, no-store" ||
		w.Header().Get("X-Content-Type-Options") != "nosniff" ||
		w.Header().Get("Content-Disposition") != `attachment; filename="`+wantFilename+`"` {
		t.Fatalf("fallback tokenized download failed: code=%d headers=%v body=%q", w.Code, w.Header(), w.Body.String())
	}
	// Audit hygiene: neither events nor op_keys nor drop_backup_download_links may hold the raw token or URL.
	var eventDetails []string
	if err := h.App.DB().NewQuery("SELECT CAST(detail AS TEXT) FROM events WHERE action='backup.download_link'").Column(&eventDetails); err != nil || len(eventDetails) == 0 {
		t.Fatalf("expected backup.download_link audit event, got %v %v", eventDetails, err)
	}
	for _, det := range eventDetails {
		if strings.Contains(det, rawToken) || strings.Contains(det, dlURLStr) {
			t.Fatalf("backup.download_link audit event leaked token/URL: %s", det)
		}
		if !strings.Contains(det, id) || !strings.Contains(det, `"bytes"`) || !strings.Contains(det, `"expires_at"`) {
			t.Fatalf("backup.download_link audit event missing metadata: %s", det)
		}
	}
	var opKeyResults []string
	if err := h.App.DB().NewQuery("SELECT CAST(result AS TEXT) FROM op_keys WHERE op='backup.download_link'").Column(&opKeyResults); err != nil || len(opKeyResults) == 0 {
		t.Fatalf("expected op_keys row for backup.download_link, got %v %v", opKeyResults, err)
	}
	for _, res := range opKeyResults {
		if strings.Contains(res, rawToken) || strings.Contains(res, dlURLStr) {
			t.Fatalf("op_keys leaked backup.download_link token/URL: %s", res)
		}
	}
	var rawTokenMatches int
	if err := h.App.DB().NewQuery("SELECT COUNT(*) FROM drop_backup_download_links WHERE token_hash={:raw}").Bind(dbx.Params{"raw": rawToken}).Row(&rawTokenMatches); err != nil || rawTokenMatches != 0 {
		t.Fatalf("raw download token stored unhashed: count=%d err=%v", rawTokenMatches, err)
	}
	// Expired token is rejected with 404.
	if _, err := h.App.DB().NewQuery("UPDATE drop_backup_download_links SET expires_at=unixepoch()-10 WHERE backup_id={:id}").Bind(dbx.Params{"id": id}).Execute(); err != nil {
		t.Fatal(err)
	}
	if w := h.Request("GET", parsedDL.Path, "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("expired download token status = %d, want 404", w.Code)
	}
	// Unknown token with valid 32-char shape is rejected with 404.
	if w := h.Request("GET", dropapi.BackupDownloadLinkRoutePrefix+strings.Repeat("z", 32), "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("unknown download token status = %d, want 404", w.Code)
	}
	wantError(t, h.Op(bob, "backup.restore", map[string]any{"backup": id, "new_name": "clone"}), 404, dropapi.CodeNotFound)
	wantError(t, h.Op(alice, "backup.restore", map[string]any{"backup": id, "same_app": "wrong"}), 400, dropapi.CodeInvalidInput)
	for _, dest := range []map[string]any{{"same_app": app["slug"]}, {"new_name": "Restored Crew"}} {
		dest["backup"] = id
		out := h.MustOp(alice, "backup.restore", dest)
		if _, clone := dest["new_name"]; clone == (out["app"] == app["id"]) {
			t.Fatal("restore target", out)
		}
		wantError(t, h.Op(alice, "backup.delete", map[string]any{"backup": id}), 409, "backup_busy")
		path := jobs + "/" + out["job"].(string)
		if w := h.Request("GET", path+"/archive", node, ""); w.Code != 200 || w.Body.String() != archive {
			t.Fatal(w.Code, w.Body.String())
		}
		if w := h.Request("POST", path+"/result", node, `{"success":true}`); w.Code != http.StatusNoContent {
			t.Fatal(w.Code, w.Body.String())
		}
		if w := h.Request("GET", path+"/archive", node, ""); w.Code != 404 {
			t.Fatal("consumed job", w.Code)
		}
	}
	if got := h.MustOp(bob, "backup.list", nil)["backups"].([]any); len(got) != 0 {
		t.Fatal("foreign list", got)
	}
	// A due schedule runs once, and expiration removes both metadata and the owner's download.
	now := time.Now()
	if _, err := h.App.DB().NewQuery("UPDATE drop_backup_policies SET next_at={:t} WHERE app={:a}").Bind(dbx.Params{"t": now.Unix(), "a": app["id"]}).Execute(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := dropserver.MaintainBackupsForTest(context.Background(), h.App, now); err != nil {
			t.Fatal(err)
		}
	}
	list := h.MustOp(alice, "backup.list", nil)
	if len(list["backups"].([]any)) != 2 {
		t.Fatal("duplicate or missing scheduled capture", list)
	}
	// Disabling daily backups marks the pending scheduled capture failed; owners can delete failed and ready backups.
	h.MustOp(alice, "backup.configure", map[string]any{"app": app["id"], "enabled": false})
	var failedID string
	for _, entry := range h.MustOp(alice, "backup.list", nil)["backups"].([]any) {
		row := entry.(map[string]any)
		if row["state"] == "failed" {
			failedID = row["id"].(string)
		}
	}
	if failedID == "" {
		t.Fatal("expected failed scheduled backup")
	}
	// Failed backups cannot issue download links.
	wantError(t, h.Op(alice, "backup.download_link", map[string]any{"backup": failedID}), 409, "backup_not_ready")
	// Issue a fresh unexpired download link before deleting the ready backup,
	// verify it works now, then verify deletion invalidates it immediately.
	preDeleteDL := h.MustOp(alice, "backup.download_link", map[string]any{"backup": id})
	preDeleteURL, err := url.Parse(preDeleteDL["url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if w := h.Request("GET", preDeleteURL.Path, "", ""); w.Code != http.StatusOK || w.Body.String() != archive {
		t.Fatalf("pre-delete download link failed: %d", w.Code)
	}
	wantError(t, h.Op(bob, "backup.delete", map[string]any{"backup": id}), 404, dropapi.CodeNotFound)
	deleted := h.Op(alice, "backup.delete", map[string]any{"backup": id}, "delete-ready-backup")
	if deleted.Status != 200 || deleted.Result["deleted"] != id {
		t.Fatalf("backup.delete ready: %d %s", deleted.Status, deleted.Raw)
	}
	if w := h.Request("GET", preDeleteURL.Path, "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("deleted backup download link status = %d, want 404", w.Code)
	}
	wantError(t, h.Op(alice, "backup.download_link", map[string]any{"backup": id}), 404, dropapi.CodeNotFound)
	replayed := h.Op(alice, "backup.delete", map[string]any{"backup": id}, "delete-ready-backup")
	if replayed.Status != 200 || !replayed.Replayed || replayed.Result["deleted"] != id {
		t.Fatalf("backup.delete replay: %d %s", replayed.Status, replayed.Raw)
	}
	wantError(t, h.Op(alice, "backup.delete", map[string]any{"backup": id}), 404, dropapi.CodeNotFound)
	if w := h.Request("GET", download, alice, ""); w.Code != 404 {
		t.Fatal("deleted backup download", w.Code)
	}
	wantError(t, h.Op(alice, "backup.restore", map[string]any{"backup": id, "new_name": "after-delete"}), 404, dropapi.CodeNotFound)
	var remaining int
	if err := h.App.DB().NewQuery("SELECT COUNT(*) FROM drop_backups WHERE id={:id}").Bind(dbx.Params{"id": id}).Row(&remaining); err != nil || remaining != 0 {
		t.Fatalf("deleted backup row still present: %d %v", remaining, err)
	}
	if failedDel := h.Op(alice, "backup.delete", map[string]any{"backup": failedID}, "delete-failed-backup"); failedDel.Status != 200 || failedDel.Result["deleted"] != failedID {
		t.Fatalf("backup.delete failed: %d %s", failedDel.Status, failedDel.Raw)
	}
	if list := h.MustOp(alice, "backup.list", nil); len(list["backups"].([]any)) != 0 {
		t.Fatal("deleted backups still listed", list)
	} else {
		prods := list["import_products"].([]any)
		if len(prods) == 0 || prods[0].(map[string]any)["product"] != "crew" {
			t.Fatalf("expected crew in import_products, got %v", prods)
		}
	}
	if err := dropserver.MaintainBackupsForTest(context.Background(), h.App, now.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	// External portable backup import: isolation, manifest validation, proxy upload, and restore.
	zipBytes := syntheticPortableZip(t, "crew")
	badZipBytes := syntheticPortableZip(t, "atlas")
	wantError(t, h.Op(bob, "backup.import_begin", map[string]any{"target_app": app["id"], "bytes": len(zipBytes)}), 404, dropapi.CodeNotFound)
	wantError(t, h.Op(h.Token(h.Owner()), "backup.import_begin", map[string]any{"product": "crew", "bytes": len(zipBytes)}), 403, dropapi.CodeForbidden)

	began := h.MustOp(alice, "backup.import_begin", map[string]any{"target_app": app["id"], "bytes": len(zipBytes)})
	importID := began["backup"].(string)
	proxyPath := began["proxy_upload"].(map[string]any)["path"].(string)

	// Wrong product manifest is rejected without consuming the upload link.
	if w := h.Request("PUT", proxyPath, "", string(badZipBytes)); w.Code != 400 {
		t.Fatalf("wrong product zip accepted: %d %s", w.Code, w.Body.String())
	}
	// Valid ZIP uploads cleanly and spends the one-time token.
	if w := h.Request("PUT", proxyPath, "", string(zipBytes)); w.Code != 200 {
		t.Fatalf("portable backup proxy upload failed: %d %s", w.Code, w.Body.String())
	}
	if w := h.Request("PUT", proxyPath, "", string(zipBytes)); w.Code != 404 {
		t.Fatalf("reused import link accepted: %d %s", w.Code, w.Body.String())
	}
	// Another user cannot apply Alice's uploaded backup.
	wantError(t, h.Op(bob, "backup.import_apply", map[string]any{"backup": importID, "new_name": "Stolen"}), 404, dropapi.CodeNotFound)
	// Alice applies the imported backup into her existing app with slug confirmation.
	wantError(t, h.Op(alice, "backup.import_apply", map[string]any{"backup": importID, "target_app": app["id"], "same_app": "wrong-slug"}), 400, dropapi.CodeInvalidInput)
	applied := h.MustOp(alice, "backup.import_apply", map[string]any{"backup": importID, "target_app": app["id"], "same_app": app["slug"]})
	wantError(t, h.Op(alice, "app.upgrade", map[string]any{"app": app["id"]}), 409, "restore_in_progress")
	wantError(t, h.Op(alice, "app.resize", map[string]any{"app": app["id"], "multiplier": 2}), 409, "restore_in_progress")
	importJobPath := jobs + "/" + applied["job"].(string)
	if w := h.Request("GET", importJobPath+"/archive", node, ""); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), zipBytes) {
		t.Fatalf("node download of imported zip failed: %d", w.Code)
	}
	if w := h.Request("POST", importJobPath+"/result", node, `{"success":true}`); w.Code != http.StatusNoContent {
		t.Fatalf("import restore result failed: %d %s", w.Code, w.Body.String())
	}
	// Alice can also import into a brand-new app with an explicit developer multiplier.
	appliedNew := h.MustOp(alice, "backup.import_apply", map[string]any{"backup": importID, "new_name": "Imported Crew", "multiplier": 1})
	if appliedNew["app"] == app["id"] {
		t.Fatalf("expected new app for new_name import, got %v", appliedNew)
	}
	if importedApp := h.MustOp(alice, "app.get", map[string]any{"app": appliedNew["app"]})["app"].(map[string]any); importedApp["memory_mib"] != float64(256) {
		t.Fatalf("expected developer multiplier=1 (256 MiB), got %v", importedApp["memory_mib"])
	}
	newJobPath := jobs + "/" + appliedNew["job"].(string)
	if w := h.Request("POST", newJobPath+"/result", node, `{"success":true}`); w.Code != http.StatusNoContent {
		t.Fatalf("new app import restore result failed: %d %s", w.Code, w.Body.String())
	}

	// Standard users see no sizing metadata in backup.list, cannot pass explicit
	// multiplier on import/restore, and succeed when letting Drop auto-size.
	_, plainUser := h.User("plain-backup@example.test", "user")
	if r := h.Op(plainUser, "billing.buy", map[string]any{}, "plain-backup-credits"); r.Status != 200 {
		t.Fatal(r.Raw)
	}
	plainList := h.MustOp(plainUser, "backup.list", nil)
	plainProds := plainList["import_products"].([]any)
	if len(plainProds) == 0 {
		t.Fatalf("expected crew in user import_products, got %v", plainProds)
	}
	if _, has := plainProds[0].(map[string]any)["minimum_multiplier"]; has {
		t.Fatalf("user backup.list leaked minimum_multiplier: %v", plainProds[0])
	}
	wantError(t, h.Op(plainUser, "backup.import_begin", map[string]any{"product": "crew", "bytes": len(zipBytes), "multiplier": 4}), 403, dropapi.CodeForbidden)
	plainBegan := h.MustOp(plainUser, "backup.import_begin", map[string]any{"product": "crew", "bytes": len(zipBytes)})
	plainImportID := plainBegan["backup"].(string)
	plainProxy := plainBegan["proxy_upload"].(map[string]any)["path"].(string)
	if w := h.Request("PUT", plainProxy, "", string(zipBytes)); w.Code != 200 {
		t.Fatalf("user portable backup proxy upload failed: %d %s", w.Code, w.Body.String())
	}
	wantError(t, h.Op(plainUser, "backup.import_apply", map[string]any{"backup": plainImportID, "new_name": "Blocked Size", "multiplier": 4}), 403, dropapi.CodeForbidden)
	wantError(t, h.Op(plainUser, "backup.restore", map[string]any{"backup": plainImportID, "new_name": "Blocked Restore", "multiplier": 4}), 403, dropapi.CodeForbidden)
	plainApplied := h.MustOp(plainUser, "backup.import_apply", map[string]any{"backup": plainImportID, "new_name": "Auto Sized Import"})
	if plainApplied["app"] == "" {
		t.Fatalf("expected auto-sized user app, got %v", plainApplied)
	}

	// Chunked same-origin upload via Content-Range (works for any archive up to 5 GiB without S3 CORS).
	chunkedBegan := h.MustOp(plainUser, "backup.import_begin", map[string]any{"product": "crew", "bytes": len(zipBytes)})
	chunkedID := chunkedBegan["backup"].(string)
	chunkedProxy := chunkedBegan["proxy_upload"].(map[string]any)
	chunkedPath := chunkedProxy["path"].(string)
	if chunkedProxy["chunk_bytes"].(float64) <= 0 {
		t.Fatalf("expected positive chunk_bytes in proxy_upload: %v", chunkedProxy)
	}
	sendChunk := func(path string, start, end, total int, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut, "https://"+droptest.Domain+path, bytes.NewReader(body))
		r.TLS, r.Host = nil, droptest.Domain
		r.RemoteAddr = "198.51.100.77:40000"
		r.Header.Set("Content-Type", "application/octet-stream")
		r.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w := httptest.NewRecorder()
		h.Server.Public().ServeHTTP(w, r)
		return w
	}
	total := len(zipBytes)
	chunkCount := 10 // exceeds the per-IP burst of 6 to ensure continuation chunks are not rate-limited
	step := max(total/chunkCount, 1)
	// Out-of-order first chunk is rejected with 409 upload_offset_mismatch.
	if w := sendChunk(chunkedPath, step, min(2*step, total)-1, total, zipBytes[step:min(2*step, total)]); w.Code != http.StatusConflict {
		t.Fatalf("out-of-order chunk status = %d %s, want 409", w.Code, w.Body.String())
	}
	// Sequential chunks: intermediate chunks return 202, final chunk returns 200 and cleans up spool file.
	for start, idx := 0, 0; start < total; idx++ {
		end := min(start+step, total)
		if idx == chunkCount-1 {
			end = total
		}
		w := sendChunk(chunkedPath, start, end-1, total, zipBytes[start:end])
		want := http.StatusAccepted
		if end == total {
			want = http.StatusOK
		}
		if w.Code != want {
			t.Fatalf("chunk %d (%d-%d/%d) status = %d %s, want %d", idx, start, end-1, total, w.Code, w.Body.String(), want)
		}
		start = end
	}
	// Token is spent after final chunk and temporary part file is removed.
	if w := sendChunk(chunkedPath, 0, total-1, total, zipBytes); w.Code != http.StatusNotFound {
		t.Fatalf("reused chunked token status = %d, want 404", w.Code)
	}
	if _, err := os.Stat(filepath.Join(h.App.DataDir(), ".backup-imports", chunkedID+".part")); !os.IsNotExist(err) {
		t.Fatalf("expected part file to be removed after completion, err=%v", err)
	}
	chunkedApplied := h.MustOp(plainUser, "backup.import_apply", map[string]any{"backup": chunkedID, "new_name": "Chunked Crew"})
	if chunkedApplied["job"] == "" || chunkedApplied["hostname"] == "" {
		t.Fatalf("expected restore job and hostname after chunked import, got %v", chunkedApplied)
	}
	// While the restore job is pending, status and app.get both report restoring=true.
	restoredAppID := chunkedApplied["app"].(string)
	if st := h.MustOp(plainUser, "app.status", map[string]any{"app": restoredAppID}); st["restoring"] != true {
		t.Fatalf("expected status.restoring=true while restore is pending, got %v", st)
	}
	if appResp := h.MustOp(plainUser, "app.get", map[string]any{"app": restoredAppID}); appResp["app"].(map[string]any)["restoring"] != true {
		t.Fatalf("expected app.get restoring=true while restore is pending, got %v", appResp)
	}
	// Mutations that restart or alter the app (upgrade, delete, unplace) must be refused during restore.
	restoredSlugBeforeCancel := h.MustOp(plainUser, "app.get", map[string]any{"app": restoredAppID})["app"].(map[string]any)["slug"].(string)
	wantError(t, h.Op(plainUser, "app.upgrade", map[string]any{"app": restoredAppID}), 409, "restore_in_progress")
	wantError(t, h.Op(plainUser, "app.delete", map[string]any{"app": restoredAppID, "confirm_slug": restoredSlugBeforeCancel}), 409, "restore_in_progress")
	wantError(t, h.Op(h.Token(h.Owner()), "placement.clear", map[string]any{"app": restoredAppID}), 409, "restore_in_progress")
	// Cancel the pending restore job and verify restoring clears to false.
	cancelled := h.MustOp(plainUser, "backup.job_cancel", map[string]any{"job": chunkedApplied["job"]})
	if cancelled["state"] != "failed" {
		t.Fatalf("expected cancelled state=failed, got %v", cancelled)
	}
	if st := h.MustOp(plainUser, "app.status", map[string]any{"app": restoredAppID}); st["restoring"] == true {
		t.Fatalf("expected status.restoring=false after cancel, got %v", st)
	}
	// Disk-size pre-check: an existing app with less than 2x backup size headroom is refused early.
	if _, err := h.App.DB().NewQuery("UPDATE apps SET disk_mib=1 WHERE id={:a}").Bind(dbx.Params{"a": restoredAppID}).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.App.DB().NewQuery("UPDATE drop_backups SET bytes={:b} WHERE id={:id}").Bind(dbx.Params{"b": int64(2 << 20), "id": chunkedID}).Execute(); err != nil {
		t.Fatal(err)
	}
	restoredSlug := h.MustOp(plainUser, "app.get", map[string]any{"app": restoredAppID})["app"].(map[string]any)["slug"].(string)
	wantError(t, h.Op(plainUser, "backup.restore", map[string]any{"backup": chunkedID, "same_app": restoredSlug, "target_app": restoredAppID}), 409, "backup_disk_too_small")

	// Generic non-SQLite drop-backup/v1 archive (manifest.json + dump.sql, no local/data.db)
	// must also be accepted by the control plane so any app format works on Drop.
	var genericBuf bytes.Buffer
	gzw := zip.NewWriter(&genericBuf)
	if w, err := gzw.Create("manifest.json"); err != nil {
		t.Fatal(err)
	} else {
		_, _ = w.Write([]byte(`{"format":"drop-backup/v1","app":"crew","version":"1.0.0"}`))
	}
	if w, err := gzw.Create("dump.sql"); err != nil {
		t.Fatal(err)
	} else {
		_, _ = w.Write([]byte("-- generic postgres dump\n"))
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	genericZip := genericBuf.Bytes()
	genBegan := h.MustOp(plainUser, "backup.import_begin", map[string]any{"product": "crew", "bytes": len(genericZip)})
	genPath := genBegan["proxy_upload"].(map[string]any)["path"].(string)
	mid := len(genericZip) / 2
	if w := sendChunk(genPath, 0, mid-1, len(genericZip), genericZip[:mid]); w.Code != http.StatusAccepted {
		t.Fatalf("generic chunk 1 status = %d %s, want 202", w.Code, w.Body.String())
	}
	if w := sendChunk(genPath, mid, len(genericZip)-1, len(genericZip), genericZip[mid:]); w.Code != http.StatusOK {
		t.Fatalf("generic chunk 2 status = %d %s, want 200", w.Code, w.Body.String())
	}

	// Unknown tokens carrying Content-Range still hit the per-address rate limit.
	fakeLimited := 0
	for range 10 {
		w := sendChunk(dropapi.UploadRoutePrefix+strings.Repeat("c", 32), 0, 0, 10, []byte("x"))
		if w.Code == http.StatusTooManyRequests {
			fakeLimited++
		}
	}
	if fakeLimited == 0 {
		t.Fatalf("expected fake Content-Range upload probes to be rate-limited")
	}
}
