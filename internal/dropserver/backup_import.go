package dropserver

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const (
	importLinkTTL          = time.Hour
	importChunkBytes       = 16 << 20 // 16 MiB per chunk: smooth progress, >= S3 5 MiB part min, well below Cloudflare's 100 MiB cap
	importMinS3PartBytes   = 5 << 20  // AWS S3 minimum multipart upload part size (except last part)
	importMaxChunkBytes    = dropapi.MaxLegacyBackupProxyBytes
	maxActiveImportUploads = 4       // per-owner cap on concurrent unfinished external backup uploads
	maxRangeReadBytes      = 4 << 20 // max single S3 Range GET during ZIP manifest verification
	maxZipVerifyBytes      = 8 << 20 // max cumulative bytes read from S3 during ZIP manifest verification
)

var (
	contentRangePattern = regexp.MustCompile(`^bytes (\d+)-(\d+)/(\d+)$`)
)

func init() {
	register("backup.import_begin", backupImportBegin)
	register("backup.import_apply", backupImportApply)
	registerPre("backup.import_apply", backupImportApplyPre)
}

type importLinkRow struct {
	BackupID      string `db:"backup_id"`
	Owner         string `db:"owner"`
	AccountKey    string `db:"account_key"`
	MaxBytes      int64  `db:"max_bytes"`
	ExpiresAt     int64  `db:"expires_at"`
	UploadID      string `db:"upload_id"`
	ReceivedBytes int64  `db:"received_bytes"`
	NextPart      int    `db:"next_part"`
	PartsJSON     string `db:"parts_json"`
	SHA256State   string `db:"sha256_state"`
}

func abortStaleMultipartImports(ctx context.Context, app core.App, now time.Time) {
	mp, ok := servicesOf(app).Backups.(awsx.MultipartBackupStore)
	if !ok || mp == nil {
		return
	}
	var rows []struct {
		Owner    string `db:"owner"`
		BackupID string `db:"backup_id"`
		UploadID string `db:"upload_id"`
	}
	if err := app.DB().NewQuery(`SELECT owner,backup_id,upload_id FROM drop_backup_import_links
		WHERE upload_id != '' AND used_at = 0 AND expires_at < {:now} LIMIT 64`).
		Bind(dbx.Params{"now": now.Unix()}).All(&rows); err != nil {
		return
	}
	for _, r := range rows {
		_ = mp.AbortMultipart(ctx, backupKey(r.Owner, r.BackupID), r.UploadID)
	}
}

func parseContentRange(raw string) (start, end, total int64, ok bool) {
	m := contentRangePattern.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 4 {
		return 0, 0, 0, false
	}
	s, err1 := strconv.ParseInt(m[1], 10, 64)
	e, err2 := strconv.ParseInt(m[2], 10, 64)
	t, err3 := strconv.ParseInt(m[3], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || s < 0 || e < s || t < 1 || e >= t {
		return 0, 0, 0, false
	}
	return s, e, t, true
}

func backupImportBegin(c *Ctx, in *dropapi.BackupImportBeginInput) (any, error) {
	store := servicesOf(c.App).Backups
	if store == nil {
		return nil, ServiceUnavailable("backups_unavailable", "Backup storage is unavailable.")
	}
	if hostedAdmin(c.App, c.Auth) {
		return nil, Forbidden("Sign in with a customer account to import backups.")
	}
	if in.TargetApp == "" && strings.TrimSpace(in.Product) == "" {
		return nil, Invalid("product", "Choose a target app or catalog product for this import.")
	}
	if in.TargetApp != "" && strings.TrimSpace(in.Product) != "" {
		return nil, Invalid("product", "Provide either target_app or product, not both.")
	}

	var targetAppID, product, releaseSHA, displayName string
	var multiplier int
	var maxBytes int64 = dropapi.MaxBackupBytes

	if in.TargetApp != "" {
		a, err := c.LoadOwned("apps", in.TargetApp, "owner", "App")
		if err != nil {
			return nil, err
		}
		if a.GetBool("developer_private") && !isDeveloper(c.Auth) {
			return nil, Forbidden("Only developer accounts can manage custom apps.")
		}
		if err := backupSupported(c.App, a); err != nil {
			return nil, err
		}
		m, digest, err := appRuntimeManifest(c.App, a)
		if err != nil {
			return nil, Conflict("backups_unsupported", "Target app manifest is unavailable.")
		}
		targetAppID = a.Id
		product = a.GetString("official_product")
		if product == "" {
			product = m.App
		}
		releaseSHA = digest
		displayName = a.GetString("name")
		multiplier = max(1, a.GetInt("memory_mib")/256)
		maxBytes = appMaxBackupBytes(a)
	} else {
		if err := allowAppCreation(c.App, c.Auth.Id); err != nil {
			return nil, err
		}
		prod := strings.TrimSpace(in.Product)
		r, err := selectedCatalogRelease(c.App, &dropapi.CatalogInstall{Product: prod})
		if err != nil {
			return nil, err
		}
		m, err := approvedManifest(c.App, r.Digest)
		if err != nil || !slices.Contains(m.Optional, "platform_backup_v1") {
			return nil, Conflict("backups_unsupported", "Choose a catalog product with platform backup support.")
		}
		product = r.Product
		releaseSHA = r.Digest
		if in.Multiplier != nil {
			if !isDeveloper(c.Auth) {
				return nil, Forbidden("Only developer accounts can choose an explicit app size.")
			}
			if !slices.Contains(resourceMultipliers, *in.Multiplier) {
				return nil, Invalid("multiplier", "Choose a resource multiplier from 1 to 8.")
			}
			multiplier = *in.Multiplier
		} else {
			multiplier = autoBackupMultiplier(r.Minimum, in.Bytes)
		}
		diskBytes := int64(multiplier) * 2048 * appspec.MiB
		if diskBytes > 0 && diskBytes < maxBytes {
			maxBytes = diskBytes
		}
		displayName = strings.TrimSpace(in.Name)
		if displayName == "" {
			displayName = product + " import"
		}
		if len(displayName) > 80 {
			displayName = displayName[:80]
		}
	}

	if in.Name != "" && targetAppID == "" {
		name, err := cleanName(in.Name)
		if err != nil {
			return nil, err
		}
		displayName = name
	}

	if in.Bytes < 1 || in.Bytes > maxBytes {
		return nil, Invalid("bytes", "Archive size exceeds the destination app limit.")
	}
	if in.SHA256 != "" && !appspec.SHA256Pattern.MatchString(in.SHA256) {
		return nil, Invalid("sha256", "Provide a 64-character lowercase SHA-256 hex digest.")
	}
	if err := requireBackupFunds(c.App, c.Auth.Id); err != nil {
		return nil, err
	}
	var activeUploads int
	if err := c.App.DB().NewQuery(`SELECT COUNT(*) FROM drop_backups
		WHERE owner={:o} AND origin='external' AND state='uploading' AND created > unixepoch()-3600`).
		Bind(dbx.Params{"o": c.Auth.Id}).Row(&activeUploads); err != nil {
		return nil, err
	}
	if activeUploads >= maxActiveImportUploads {
		return nil, Conflict("import_limit", "Too many unfinished backup uploads in progress. Finish or wait for existing uploads to expire.")
	}

	backupID := core.GenerateDefaultRandomId()
	now := agentStateOf(c.App).clock()
	err := waitExec(c.App, `INSERT INTO drop_backups(id,owner,app,source_app,name,release_sha,multiplier,state,created,sha256,bytes,product,origin)
		VALUES({:b},{:o},{:a},{:s},{:n},{:r},{:m},'uploading',{:now},{:d},{:sz},{:p},'external')`,
		dbx.Params{
			"b":   backupID,
			"o":   c.Auth.Id,
			"a":   targetAppID,
			"s":   dropapi.ExternalSourceAppID,
			"n":   displayName,
			"r":   releaseSHA,
			"m":   multiplier,
			"now": now.Unix(),
			"d":   in.SHA256,
			"sz":  in.Bytes,
			"p":   product,
		})
	if err != nil {
		return nil, err
	}

	result := map[string]any{
		"backup":     backupID,
		"product":    product,
		"max_bytes":  maxBytes,
		"expires_at": now.Add(importLinkTTL).UTC().Format(time.RFC3339),
	}

	if in.SHA256 != "" && !servicesOf(c.App).LocalBackupPresignOnly {
		if presigner, ok := store.(awsx.BackupPresigner); ok {
			signed, err := presigner.PresignBackupPut(c.Request.Context(), backupKey(c.Auth.Id, backupID), in.Bytes, in.SHA256, importLinkTTL)
			if err == nil {
				result["upload"] = signed
			} else if !errors.Is(err, awsx.ErrPresignUnsupported) {
				return nil, err
			}
		}
	}

	token := security.RandomString(dropapi.UploadTokenLength)
	err = waitExec(c.App, `INSERT INTO drop_backup_import_links(token_hash,backup_id,owner,account_key,max_bytes,expires_at,used_at)
		VALUES({:h},{:b},{:o},{:k},{:m},{:e},0)`,
		dbx.Params{
			"h": tokenHash(token),
			"b": backupID,
			"o": c.Auth.Id,
			"k": tokenHash(c.Auth.TokenKey()),
			"m": maxBytes,
			"e": now.Add(importLinkTTL).Unix(),
		})
	if err != nil {
		return nil, err
	}
	result["proxy_upload"] = map[string]any{
		"path":        dropapi.UploadRoutePrefix + token,
		"method":      http.MethodPut,
		"max_bytes":   maxBytes,
		"chunk_bytes": int64(importChunkBytes),
	}

	c.Event(Event{App: targetAppID, Detail: map[string]any{"backup": backupID, "product": product, "bytes": in.Bytes}})
	c.AnswerAfterReplica()
	return result, nil
}

type preparedBackupImport struct {
	backupID string
	size     int64
	digest   string
}

// backupImportApplyPre performs S3 HeadObject and bounded ZIP manifest
// verification outside SQLite's write lock, closing the presigned-upload
// manifest-validation bypass.
func backupImportApplyPre(c *Ctx, in *dropapi.BackupImportApplyInput) (any, error) {
	if in.Backup == "" {
		return nil, Invalid("backup", "Choose an uploaded backup to import.")
	}
	if (in.SameApp == "") == (in.NewName == "") {
		return nil, Invalid("backup", "Provide the target app slug for replacement or a name for a new app.")
	}
	var b backupRow
	err := c.App.DB().NewQuery(`SELECT id,app,name,release_sha,multiplier,state,sha256,bytes,product,origin
		FROM drop_backups WHERE id={:b} AND owner={:o} AND origin='external' AND state IN ('uploading','ready') AND created > unixepoch()-604800`).
		Bind(dbx.Params{"b": in.Backup, "o": c.Auth.Id}).One(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Backup")
	}
	if err != nil {
		return nil, err
	}
	if b.State != "uploading" {
		return nil, nil
	}
	store := servicesOf(c.App).Backups
	if store == nil {
		return nil, &dropapi.Error{Status: http.StatusServiceUnavailable, Code: "backups_unavailable", Message: "Backup storage is unavailable."}
	}
	ctx := c.Request.Context()
	key := backupKey(c.Auth.Id, b.ID)
	info, err := store.Head(ctx, key)
	if err != nil {
		return nil, Conflict("backup_missing", "Upload the archive first before starting the import.")
	}
	if info.Size < 1 || info.Size > dropapi.MaxBackupBytes || (b.Bytes > 0 && info.Size != b.Bytes) {
		return nil, Conflict("backup_corrupt", "Uploaded archive size does not match the registered import.")
	}
	digest := b.SHA256
	if info.SHA256 != "" {
		if digest != "" && info.SHA256 != digest {
			return nil, Conflict("backup_corrupt", "Uploaded archive checksum does not match.")
		}
		digest = info.SHA256
	}
	if !appspec.SHA256Pattern.MatchString(digest) {
		return nil, Conflict("backup_corrupt", "Uploaded archive checksum could not be verified.")
	}
	mpStore, ok := store.(awsx.MultipartBackupStore)
	if !ok {
		return nil, &dropapi.Error{Status: http.StatusServiceUnavailable, Code: "backups_unavailable", Message: "Backup storage cannot verify direct uploads."}
	}
	readerAt := &s3RangeReaderAt{ctx: ctx, store: mpStore, key: key, size: info.Size}
	if err := verifyPortableZipManifest(readerAt, info.Size, b.Product); err != nil {
		_ = store.PurgeBackup(ctx, key)
		return nil, Invalid("archive", err.Error())
	}
	return &preparedBackupImport{backupID: b.ID, size: info.Size, digest: digest}, nil
}

func backupImportApply(c *Ctx, in *dropapi.BackupImportApplyInput) (any, error) {
	if in.Backup == "" {
		return nil, Invalid("backup", "Choose an uploaded backup to import.")
	}
	if (in.SameApp == "") == (in.NewName == "") {
		return nil, Invalid("backup", "Provide the target app slug for replacement or a name for a new app.")
	}
	var b backupRow
	err := c.App.DB().NewQuery(`SELECT id,app,name,release_sha,multiplier,state,sha256,bytes,product,origin
		FROM drop_backups WHERE id={:b} AND owner={:o} AND origin='external' AND state IN ('uploading','ready') AND created > unixepoch()-604800`).
		Bind(dbx.Params{"b": in.Backup, "o": c.Auth.Id}).One(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Backup")
	}
	if err != nil {
		return nil, err
	}
	if b.State == "uploading" {
		prep, _ := c.pre.(*preparedBackupImport)
		if prep == nil || prep.backupID != b.ID {
			return nil, Conflict("backup_missing", "Upload the archive first before starting the import.")
		}
		if err := waitExec(c.App, "UPDATE drop_backups SET state='ready',created=unixepoch(),bytes={:n},sha256={:d} WHERE id={:b}",
			dbx.Params{"n": prep.size, "d": prep.digest, "b": b.ID}); err != nil {
			return nil, err
		}
		b.State = "ready"
		b.Bytes = prep.size
		b.SHA256 = prep.digest
	}
	return applyBackupRestore(c, b, in.SameApp, in.TargetApp, in.NewName, in.Multiplier)
}

func (u *uploader) backupImportUpload(re *core.RequestEvent, hash string) error {
	var link importLinkRow
	err := re.App.DB().NewQuery(`SELECT backup_id,owner,account_key,max_bytes,expires_at,upload_id,received_bytes,next_part,parts_json,sha256_state
		FROM drop_backup_import_links
		WHERE token_hash={:h} AND used_at=0 AND expires_at>unixepoch()`).Bind(dbx.Params{"h": hash}).One(&link)
	if errors.Is(err, sql.ErrNoRows) {
		return writeError(re, uploadLinkInvalid())
	}
	if err != nil {
		return writeError(re, err)
	}
	owner, err := re.App.FindRecordById("users", link.Owner)
	if err != nil || owner.GetBool("suspended") || tokenHash(owner.TokenKey()) != link.AccountKey {
		return writeError(re, uploadLinkInvalid())
	}
	store := servicesOf(re.App).Backups
	if store == nil {
		return writeError(re, ServiceUnavailable("backups_unavailable", "Backup storage is unavailable."))
	}
	if !u.claim(hash) {
		return writeError(re, Conflict(dropapi.CodeUploadInProgress, "This backup is already uploading."))
	}
	defer u.release(hash)
	select {
	case u.slots <- struct{}{}:
		defer func() { <-u.slots }()
	default:
		return rateLimited(re, "The server is busy with other uploads. Try again shortly.")
	}
	var expected struct {
		Bytes   int64  `db:"bytes"`
		SHA256  string `db:"sha256"`
		Product string `db:"product"`
		State   string `db:"state"`
	}
	if err := re.App.DB().NewQuery("SELECT bytes,sha256,product,state FROM drop_backups WHERE id={:b} AND owner={:o}").
		Bind(dbx.Params{"b": link.BackupID, "o": link.Owner}).One(&expected); err != nil || expected.State != "uploading" {
		return writeError(re, uploadLinkInvalid())
	}
	maxBytes := link.MaxBytes
	if maxBytes <= 0 || maxBytes > dropapi.MaxBackupBytes {
		maxBytes = dropapi.MaxBackupBytes
	}

	if cr := strings.TrimSpace(re.Request.Header.Get("Content-Range")); cr != "" {
		return u.backupImportUploadChunk(re, hash, link, store, expected.Bytes, expected.SHA256, expected.Product, maxBytes, cr)
	}

	singleCap := min(maxBytes, importMaxChunkBytes)
	if re.Request.ContentLength > singleCap || (expected.Bytes > singleCap) {
		return writeError(re, &dropapi.Error{Status: http.StatusRequestEntityTooLarge, Code: "archive_too_large", Message: "Single-request uploads are limited to 90 MiB; send chunked Content-Range PUT requests."})
	}

	return finalizeSingleBackupImport(re, hash, link, store, singleCap, expected.Bytes, expected.SHA256, expected.Product)
}

func finalizeSingleBackupImport(
	re *core.RequestEvent,
	hash string,
	link importLinkRow,
	store awsx.BackupStore,
	singleCap int64,
	expectedBytes int64,
	expectedSHA256 string,
	expectedProduct string,
) error {
	f, err := os.CreateTemp("", "drop-backup-import-*")
	if err != nil {
		return writeError(re, err)
	}
	defer f.Close()
	if err := os.Remove(f.Name()); err != nil {
		return writeError(re, err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(re.Request.Body, singleCap+1))
	if err != nil {
		return writeError(re, Invalid("archive", "Backup upload was interrupted. Try again."))
	}
	if n == 0 {
		return writeError(re, Invalid("archive", "Backup archive is empty."))
	}
	if n > singleCap {
		return writeError(re, &dropapi.Error{Status: http.StatusRequestEntityTooLarge, Code: "archive_too_large", Message: "Backup archive exceeds the upload size limit."})
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if expectedBytes > 0 && n != expectedBytes {
		return writeError(re, Invalid("archive", "Uploaded archive size does not match the registered import."))
	}
	if expectedSHA256 != "" && digest != expectedSHA256 {
		return writeError(re, Invalid("archive", "Uploaded archive checksum does not match."))
	}
	if err := verifyPortableZipManifest(f, n, expectedProduct); err != nil {
		return writeError(re, Invalid("archive", err.Error()))
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return writeError(re, err)
	}
	ctx := re.Request.Context()
	key := backupKey(link.Owner, link.BackupID)
	if _, err := store.PutIfAbsent(ctx, key, f, n, digest); err != nil {
		return writeError(re, err)
	}
	return markBackupImportReady(re, hash, link, n, digest)
}

func (u *uploader) backupImportUploadChunk(
	re *core.RequestEvent,
	hash string,
	link importLinkRow,
	store awsx.BackupStore,
	expectedBytes int64,
	expectedSHA256 string,
	expectedProduct string,
	maxBytes int64,
	rawRange string,
) error {
	start, end, total, ok := parseContentRange(rawRange)
	if !ok {
		return writeError(re, Invalid("content_range", "Provide a valid Content-Range header (bytes start-end/total)."))
	}
	if total > maxBytes {
		return writeError(re, &dropapi.Error{Status: http.StatusRequestEntityTooLarge, Code: "archive_too_large", Message: "Backup archive exceeds the destination size limit."})
	}
	if expectedBytes > 0 && total != expectedBytes {
		return writeError(re, Invalid("archive", "Uploaded archive size does not match the registered import."))
	}
	chunkLen := end - start + 1
	if chunkLen > importMaxChunkBytes {
		return writeError(re, &dropapi.Error{Status: http.StatusRequestEntityTooLarge, Code: "chunk_too_large", Message: "Upload chunk exceeds the 90 MiB per-request limit."})
	}
	if re.Request.ContentLength >= 0 && re.Request.ContentLength != chunkLen {
		return writeError(re, Invalid("content_range", "Chunk length does not match Content-Range."))
	}

	// Single-chunk Content-Range covering the entire archive: store directly with PutIfAbsent.
	if start == 0 && end+1 == total && link.ReceivedBytes == 0 && link.UploadID == "" {
		return finalizeSingleBackupImport(re, hash, link, store, min(maxBytes, importMaxChunkBytes), expectedBytes, expectedSHA256, expectedProduct)
	}

	mpStore, ok := store.(awsx.MultipartBackupStore)
	if !ok {
		return writeError(re, ServiceUnavailable("backups_unavailable", "Chunked backup upload is unavailable on this storage backend."))
	}
	if start != link.ReceivedBytes {
		return writeError(re, &dropapi.Error{
			Status:  http.StatusConflict,
			Code:    "upload_offset_mismatch",
			Message: fmt.Sprintf("Expected next chunk starting at byte %d.", link.ReceivedBytes),
			Data:    map[string]any{"received_bytes": link.ReceivedBytes},
		})
	}
	isFinal := end+1 == total
	if !isFinal {
		if _, isS3 := store.(*awsx.S3BlobStore); isS3 && chunkLen < importMinS3PartBytes {
			return writeError(re, Invalid("content_range", "Non-final upload chunks must be at least 5 MiB."))
		}
	}

	// Restore incremental SHA-256 state across chunks so the whole-file digest
	// is computed without spooling the full archive on control-plane disk.
	h := sha256.New()
	if link.SHA256State != "" {
		rawState, err := hex.DecodeString(link.SHA256State)
		if err != nil {
			return writeError(re, err)
		}
		if err := h.(encoding.BinaryUnmarshaler).UnmarshalBinary(rawState); err != nil {
			return writeError(re, err)
		}
	}

	// Buffer only this single chunk (<= 90 MiB, normally 16 MiB) in an unlinked temp file.
	chunkFile, err := os.CreateTemp("", "drop-backup-chunk-*")
	if err != nil {
		return writeError(re, err)
	}
	defer chunkFile.Close()
	if err := os.Remove(chunkFile.Name()); err != nil {
		return writeError(re, err)
	}
	n, err := io.Copy(io.MultiWriter(chunkFile, h), io.LimitReader(re.Request.Body, chunkLen+1))
	if err != nil || n != chunkLen {
		return writeError(re, Invalid("archive", "Backup chunk upload was interrupted. Retry this chunk."))
	}

	ctx := re.Request.Context()
	key := backupKey(link.Owner, link.BackupID)
	uploadID := link.UploadID
	if uploadID == "" {
		uploadID, err = mpStore.StartMultipart(ctx, key, "application/zip")
		if err != nil {
			return writeError(re, err)
		}
	}
	partNum := link.NextPart
	if partNum < 1 {
		partNum = 1
	}
	var parts []awsx.CompletedPart
	if link.PartsJSON != "" {
		if err := json.Unmarshal([]byte(link.PartsJSON), &parts); err != nil {
			return writeError(re, err)
		}
	}

	etag, err := mpStore.UploadPart(ctx, key, uploadID, int32(partNum), chunkFile, chunkLen)
	if err != nil {
		if link.UploadID == "" {
			_ = mpStore.AbortMultipart(ctx, key, uploadID)
		}
		return writeError(re, err)
	}
	parts = append(parts, awsx.CompletedPart{PartNumber: int32(partNum), ETag: etag})
	newSize := link.ReceivedBytes + chunkLen

	if !isFinal {
		rawState, err := h.(encoding.BinaryMarshaler).MarshalBinary()
		if err != nil {
			return writeError(re, err)
		}
		encodedParts, err := json.Marshal(parts)
		if err != nil {
			return writeError(re, err)
		}
		if err := waitExec(re.App, `UPDATE drop_backup_import_links
			SET upload_id={:u}, received_bytes={:r}, next_part={:p}, parts_json={:j}, sha256_state={:s}
			WHERE token_hash={:h} AND used_at=0`, dbx.Params{
			"u": uploadID,
			"r": newSize,
			"p": partNum + 1,
			"j": string(encodedParts),
			"s": hex.EncodeToString(rawState),
			"h": hash,
		}); err != nil {
			return writeError(re, err)
		}
		u.markChunked(hash, time.Unix(link.ExpiresAt, 0))
		return re.JSON(http.StatusAccepted, map[string]any{
			"backup":         link.BackupID,
			"received_bytes": newSize,
			"total_bytes":    total,
			"state":          "uploading",
		})
	}

	// Final chunk: complete multipart upload synchronously (<1s even for 5 GiB)
	// and validate only the generic drop-backup/v1 manifest.json envelope via S3 Range GET.
	defer u.clearChunked(hash)
	digest := hex.EncodeToString(h.Sum(nil))
	if expectedBytes > 0 && total != expectedBytes {
		_ = mpStore.AbortMultipart(ctx, key, uploadID)
		return writeError(re, Invalid("archive", "Uploaded archive size does not match the registered import."))
	}
	if expectedSHA256 != "" && digest != expectedSHA256 {
		_ = mpStore.AbortMultipart(ctx, key, uploadID)
		return writeError(re, Invalid("archive", "Uploaded archive checksum does not match."))
	}
	if _, err := mpStore.CompleteMultipart(ctx, key, uploadID, parts); err != nil {
		_ = mpStore.AbortMultipart(ctx, key, uploadID)
		return writeError(re, err)
	}
	readerAt := &s3RangeReaderAt{ctx: ctx, store: mpStore, key: key, size: total}
	if err := verifyPortableZipManifest(readerAt, total, expectedProduct); err != nil {
		_ = store.PurgeBackup(ctx, key)
		_, _ = re.App.DB().NewQuery(`UPDATE drop_backup_import_links SET upload_id='', received_bytes=0, parts_json='[]', sha256_state='' WHERE token_hash={:h} AND used_at=0`).
			Bind(dbx.Params{"h": hash}).Execute()
		return writeError(re, Invalid("archive", err.Error()))
	}
	return markBackupImportReady(re, hash, link, total, digest)
}

func markBackupImportReady(re *core.RequestEvent, hash string, link importLinkRow, n int64, digest string) error {
	if err := re.App.RunInTransaction(func(tx core.App) error {
		owner, err := tx.FindRecordById("users", link.Owner)
		if err != nil || owner.GetBool("suspended") || tokenHash(owner.TokenKey()) != link.AccountKey {
			return uploadLinkInvalid()
		}
		r, err := tx.DB().NewQuery(`UPDATE drop_backup_import_links SET used_at=unixepoch(), upload_id='', parts_json='[]', sha256_state=''
			WHERE token_hash={:h} AND used_at=0 AND expires_at>unixepoch()`).Bind(dbx.Params{"h": hash}).Execute()
		if err != nil {
			return err
		}
		if rows, _ := r.RowsAffected(); rows == 0 {
			return uploadLinkInvalid()
		}
		return waitExec(tx, "UPDATE drop_backups SET state='ready',created=unixepoch(),bytes={:n},sha256={:d} WHERE id={:b} AND owner={:o}",
			dbx.Params{"n": n, "d": digest, "b": link.BackupID, "o": link.Owner})
	}); err != nil {
		if store := servicesOf(re.App).Backups; store != nil {
			_ = store.PurgeBackup(re.Request.Context(), backupKey(link.Owner, link.BackupID))
		}
		return writeError(re, err)
	}
	if err := awaitReplica(re.Request.Context(), re.App, "backup import upload"); err != nil {
		return writeError(re, err)
	}
	return re.JSON(http.StatusOK, map[string]any{
		"backup": link.BackupID,
		"bytes":  n,
		"sha256": digest,
		"state":  "ready",
	})
}

type s3RangeReaderAt struct {
	ctx       context.Context
	store     awsx.MultipartBackupStore
	key       string
	size      int64
	tailStart int64
	tailBuf   []byte
	totalRead int64
}

func (r *s3RangeReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	if off >= r.size {
		return 0, io.EOF
	}
	want := min(int64(len(p)), r.size-off)
	// Cache the last 128 KiB on the first tail read so zip.NewReader's EOCD
	// and Central Directory reads complete in a single S3 Range GET.
	const tailWindow int64 = 128 << 10
	tailStart := max(int64(0), r.size-tailWindow)
	if off >= tailStart {
		if r.tailBuf == nil {
			tailLen := r.size - tailStart
			if r.totalRead+tailLen > maxZipVerifyBytes {
				return 0, errors.New("backup ZIP metadata exceeds verification limit")
			}
			buf, err := r.store.GetRange(r.ctx, r.key, tailStart, tailLen)
			if err != nil {
				return 0, err
			}
			r.totalRead += int64(len(buf))
			r.tailStart = tailStart
			r.tailBuf = buf
		}
		rel := off - r.tailStart
		n := copy(p, r.tailBuf[rel:])
		if int64(n) < int64(len(p)) && off+int64(n) >= r.size {
			return n, io.EOF
		}
		return n, nil
	}
	if want > maxRangeReadBytes || r.totalRead+want > maxZipVerifyBytes {
		return 0, errors.New("backup ZIP metadata exceeds verification limit")
	}
	buf, err := r.store.GetRange(r.ctx, r.key, off, want)
	if err != nil {
		return 0, err
	}
	r.totalRead += int64(len(buf))
	n := copy(p, buf)
	if n < len(p) && off+int64(n) >= r.size {
		return n, io.EOF
	}
	return n, nil
}

// verifyPortableZipManifest validates only the generic drop-backup/v1 envelope
// (manifest.json format + app product). App-specific internal files (SQLite DB,
// Postgres dump, repositories, blobs) are validated by the guest app itself.
func verifyPortableZipManifest(r io.ReaderAt, size int64, expectedProduct string) error {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return errors.New("upload must be a valid portable backup ZIP archive")
	}
	var manifestFile *zip.File
	for _, item := range zr.File {
		if item.Name == "manifest.json" {
			manifestFile = item
			break
		}
	}
	if manifestFile == nil {
		return errors.New("ZIP archive must contain manifest.json (drop-backup/v1)")
	}
	rc, err := manifestFile.Open()
	if err != nil {
		return errors.New("could not read manifest.json from backup archive")
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, 1<<20+1))
	if err != nil || len(raw) > 1<<20 {
		return errors.New("manifest.json is unreadable or too large")
	}
	var m struct {
		Format string `json:"format"`
		App    string `json:"app"`
	}
	if json.Unmarshal(raw, &m) != nil || m.Format != "drop-backup/v1" || strings.TrimSpace(m.App) == "" {
		return errors.New("archive manifest must use format drop-backup/v1 and declare an app")
	}
	if expectedProduct != "" && m.App != expectedProduct {
		return errors.New("archive belongs to product " + m.App + ", not " + expectedProduct)
	}
	return nil
}
