package dropserver

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/releasebundle"
)

const (
	releaseMinS3PartBytes = 5 << 20 // AWS S3 minimum multipart upload part size (except last part)
)

func init() {
	register("developer.upload_complete", developerUploadComplete)
	register("developer.build_complete", developerBuildComplete)
}

var (
	releaseCompleteMu       sync.Mutex
	releaseCompleteInFlight = map[string]bool{}
)

func claimReleaseComplete(uploadID string) bool {
	releaseCompleteMu.Lock()
	defer releaseCompleteMu.Unlock()
	if releaseCompleteInFlight[uploadID] {
		return false
	}
	releaseCompleteInFlight[uploadID] = true
	return true
}

func releaseReleaseComplete(uploadID string) {
	releaseCompleteMu.Lock()
	defer releaseCompleteMu.Unlock()
	delete(releaseCompleteInFlight, uploadID)
}

type releaseStagingRow struct {
	TokenHash      string `db:"token_hash"`
	Kind           string `db:"kind"`
	UploadID       string `db:"upload_id"`
	Owner          string `db:"owner"`
	AccountKey     string `db:"account_key"`
	App            string `db:"app"`
	StagingKey     string `db:"staging_key"`
	ExpectedBytes  int64  `db:"expected_bytes"`
	ExpectedSHA256 string `db:"expected_sha256"`
	MaxBytes       int64  `db:"max_bytes"`
	ExpiresAt      int64  `db:"expires_at"`
	MultipartID    string `db:"multipart_id"`
	ReceivedBytes  int64  `db:"received_bytes"`
	NextPart       int    `db:"next_part"`
	PartsJSON      string `db:"parts_json"`
	UsedAt         int64  `db:"used_at"`
}

func singleUploadCap(maxBytes int64) int64 {
	if maxBytes <= 0 || maxBytes > dropapi.MaxSingleUploadBytes {
		return dropapi.MaxSingleUploadBytes
	}
	return maxBytes
}

func releaseTooLargeSingle(singleCap, maxBytes int64) *dropapi.Error {
	return &dropapi.Error{
		Status:  http.StatusRequestEntityTooLarge,
		Code:    dropapi.CodeReleaseTooLarge,
		Message: fmt.Sprintf("Single-request uploads are limited to %d MiB; send chunked Content-Range PUT requests or use the direct S3 upload URL (up to %d MiB).", singleCap>>20, maxBytes>>20),
		Data:    map[string]any{"max_bytes": maxBytes, "single_max_bytes": singleCap},
	}
}

func createReleaseStaging(
	c *Ctx,
	kind, hash, appID string,
	expectedBytes int64,
	expectedSHA256 string,
	maxBytes int64,
	expires time.Time,
) (string, *dropapi.PresignedUpload, error) {
	if expectedBytes < 0 || expectedBytes > maxBytes {
		return "", nil, Invalid("bytes", fmt.Sprintf("File size must be between 1 byte and %d MiB.", maxBytes>>20))
	}
	expectedSHA256 = strings.TrimSpace(expectedSHA256)
	if expectedSHA256 != "" && !awsx.ValidSHA256(expectedSHA256) {
		return "", nil, Invalid("sha256", "Provide a 64-character lowercase SHA-256 hex digest.")
	}
	uploadID := core.GenerateDefaultRandomId()
	stagingKey, err := awsx.ReleaseStagingKey(uploadID)
	if err != nil {
		return "", nil, err
	}
	if kind == "private_build" {
		if err := waitExec(c.App, "DELETE FROM drop_release_upload_staging WHERE owner={:o} AND kind='private_build' AND used_at=0",
			dbx.Params{"o": c.Auth.Id}); err != nil {
			return "", nil, err
		}
	}
	if err := waitExec(c.App, `INSERT INTO drop_release_upload_staging(
			token_hash,kind,upload_id,owner,account_key,app,staging_key,expected_bytes,expected_sha256,max_bytes,expires_at
		) VALUES({:h},{:k},{:u},{:o},{:ak},{:a},{:sk},{:eb},{:es},{:m},{:e})`,
		dbx.Params{
			"h":  hash,
			"k":  kind,
			"u":  uploadID,
			"o":  c.Auth.Id,
			"ak": tokenHash(c.Auth.TokenKey()),
			"a":  appID,
			"sk": stagingKey,
			"eb": expectedBytes,
			"es": expectedSHA256,
			"m":  maxBytes,
			"e":  expires.Unix(),
		}); err != nil {
		return "", nil, err
	}

	var direct *dropapi.PresignedUpload
	services := servicesOf(c.App)
	if presigner, ok := services.Releases.(awsx.ReleasePresigner); ok && presigner != nil {
		signed, err := presigner.PresignReleasePut(c.Request.Context(), stagingKey, expectedBytes, expectedSHA256, dropapi.UploadLinkTTL)
		if err == nil {
			direct = &dropapi.PresignedUpload{
				URL:     signed.URL,
				Method:  signed.Method,
				Headers: signed.Headers,
			}
		} else if !errors.Is(err, awsx.ErrPresignUnsupported) {
			return "", nil, err
		}
	}
	return uploadID, direct, nil
}

func purgeStagingObject(app core.App, key string) {
	if !awsx.ValidReleaseStagingKey(key) {
		return
	}
	purger, ok := servicesOf(app).Releases.(awsx.StagingPurger)
	if !ok || purger == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = purger.PurgeStaging(ctx, key)
}

func abortAndPruneReleaseStaging(ctx context.Context, app core.App, now time.Time) {
	services := servicesOf(app)
	var rows []struct {
		TokenHash   string `db:"token_hash"`
		StagingKey  string `db:"staging_key"`
		MultipartID string `db:"multipart_id"`
	}
	if err := app.DB().NewQuery(`SELECT token_hash,staging_key,multipart_id FROM drop_release_upload_staging
		WHERE used_at = 0 AND expires_at < {:now} LIMIT 64`).
		Bind(dbx.Params{"now": now.Unix()}).All(&rows); err != nil {
		return
	}
	mp, _ := services.Releases.(awsx.MultipartReleaseStore)
	purger, _ := services.Releases.(awsx.StagingPurger)
	for _, r := range rows {
		if r.MultipartID != "" && mp != nil {
			_ = mp.AbortMultipart(ctx, r.StagingKey, r.MultipartID)
		}
		if purger != nil && awsx.ValidReleaseStagingKey(r.StagingKey) {
			_ = purger.PurgeStaging(ctx, r.StagingKey)
		}
	}
	cutoff := now.Add(-24 * time.Hour).Unix()
	_, _ = app.DB().NewQuery("DELETE FROM drop_release_upload_staging WHERE used_at = 0 AND expires_at < {:c}").
		Bind(dbx.Params{"c": cutoff}).Execute()
}

// finalizeReleaseFromFile validates provenance and --drop-manifest, stores the
// release object at releases/<sha256>, commits the release row (and optional
// activation) in one transaction, awaits replica durability, and nudges DNS.
func finalizeReleaseFromFile(
	ctx context.Context,
	app core.App,
	link, appRec, creator *core.Record,
	file *os.File,
	size int64,
	sha string,
	now time.Time,
) (dropapi.UploadResult, error) {
	services := servicesOf(app)
	if services.Releases == nil {
		return dropapi.UploadResult{}, releasesUnavailable()
	}
	// Imported release metadata is informational. Authorization and storage use
	// the server-computed ELF digest irrespective of any embedded declarations.
	var provenance *releasebundle.Manifest
	if payload, err := releasebundle.Payload(file); err == nil {
		info, err := releasebundle.ReadManifest(payload)
		_ = payload.Close()
		if err == nil {
			provenance = &info
		}
	}
	var manifest *dropapi.AppManifest
	blob, storedSize, storedHash := file, size, sha
	if appRec.GetBool("developer_private") {
		outcome, raw, err := probeFile(ctx, app, file, size, sha)
		if err != nil {
			return dropapi.UploadResult{}, probePending(err, "The private release checker is unavailable. Retry this upload.")
		}
		if appRec.GetBool("private_tiered") && outcome != "success" {
			return dropapi.UploadResult{}, Invalid("manifest", "The executable must implement --drop-manifest.")
		}
		if outcome == "success" {
			parsed, err := parseAppManifest(raw)
			if err != nil {
				return dropapi.UploadResult{}, err
			}
			manifest = &parsed
		}
	}
	key, err := awsx.ReleaseKey(storedHash)
	if err != nil {
		return dropapi.UploadResult{}, err
	}
	putCtx, cancel := context.WithTimeout(ctx, uploadStoreTimeout)
	defer cancel()
	releaseBlobMu.Lock()
	defer releaseBlobMu.Unlock()
	put := func() error {
		if _, err := blob.Seek(0, io.SeekStart); err != nil {
			return err
		}
		_, err := services.Releases.PutIfAbsent(putCtx, key, blob, storedSize, storedHash)
		if err != nil {
			app.Logger().Error("Drop release store failed", "key", key, "error", err.Error())
			return &dropapi.Error{Status: http.StatusBadGateway, Code: dropapi.CodeReleaseStoreFailed,
				Message: "The release store did not answer. Nothing changed; the link still works until it expires."}
		}
		return nil
	}
	if !appRec.GetBool("developer_private") {
		if err := put(); err != nil {
			return dropapi.UploadResult{}, err
		}
	}

	var result dropapi.UploadResult
	placedPrivate := false
	err = app.RunInTransaction(func(tx core.App) error {
		freshLink, err := tx.FindRecordById("upload_links", link.Id)
		if errors.Is(err, sql.ErrNoRows) {
			return uploadLinkInvalid()
		}
		if err != nil {
			return err
		}
		// Valid when the upload started; only a completed upload uses it.
		if !freshLink.GetDateTime("used_at").IsZero() {
			return uploadLinkInvalid()
		}
		freshApp, err := tx.FindRecordById("apps", appRec.Id)
		if err != nil {
			return err
		}
		freshCreator, err := tx.FindRecordById("users", freshLink.GetString("created_by"))
		if err != nil || !canUploadRelease(tx, freshApp, freshCreator) || freshCreator.GetBool("suspended") || freshCreator.Id != freshApp.GetString("owner") || freshCreator.TokenKey() != creator.TokenKey() {
			return uploadLinkInvalid()
		}
		if freshApp.GetBool("archived") {
			return Conflict(dropapi.CodeAppArchived, "This app is archived. Restore it first.")
		}
		if freshApp.GetBool("admin_suspended") {
			return appSuspendedError(freshApp)
		}
		release, created, err := findOrCreateRelease(tx, freshApp, sha, key, size, freshLink.GetString("note"), creator.Id)
		if err != nil {
			return err
		}
		if created && manifest != nil {
			raw, err := json.Marshal(manifest)
			if err != nil {
				return err
			}
			release.Set("private_manifest", raw)
			if err := tx.Save(release); err != nil {
				return err
			}
		}
		if created && provenance != nil {
			release.Set("archive_sha256", provenance.ArchiveSHA256)
			release.Set("executable_sha256", provenance.ExecutableSHA256)
			release.Set("executable_path", provenance.Executable)
			if err := tx.Save(release); err != nil {
				return err
			}
		}
		deployed := false
		if freshLink.GetBool("activate") {
			activeManifest := manifest
			if freshApp.GetBool("developer_private") {
				owner := isOwner(tx, freshCreator)
				txCtx := &Ctx{
					App:   tx,
					Auth:  freshCreator,
					Admin: owner || freshCreator.GetString("role") == string(dropapi.RoleAdmin),
					Owner: owner,
				}
				if err := placeApp(txCtx, freshApp); err != nil {
					return err
				}
				placedPrivate = true
				freshApp, err = tx.FindRecordById("apps", freshApp.Id)
				if err != nil {
					return err
				}
				if err := checkPrivateManifest(tx, freshApp, release); err != nil {
					return err
				}
				if activeManifest == nil {
					if raw := release.GetString("private_manifest"); raw != "" && raw != "null" {
						if m, err := parseAppManifest([]byte(raw)); err == nil && m.Schema != "" {
							activeManifest = &m
						}
					}
				}
			}
			if err := allowCreditDeployment(tx, freshApp.GetString("owner")); err != nil {
				return err
			}
			identityChanged, err := applyGuestIdentityForManifest(tx, freshApp, activeManifest)
			if err != nil {
				return err
			}
			if deployed, err = setCurrentRelease(tx, freshApp, release); err != nil {
				return err
			}
			if !deployed && identityChanged {
				if err := bumpDeployment(tx, freshApp); err != nil {
					return err
				}
				deployed = true
			}
			if deployed || identityChanged {
				if err := tx.Save(freshApp); err != nil {
					return err
				}
			}
		}
		if deployed || placedPrivate {
			if err := syncDesiredSeqs(tx); err != nil {
				return err
			}
		}
		usedAt, err := types.ParseDateTime(now.UTC())
		if err != nil {
			return err
		}
		freshLink.Set("used_at", usedAt)
		freshLink.Set("release", release.Id)
		if err := tx.Save(freshLink); err != nil {
			return err
		}
		if err := waitExec(tx, "UPDATE drop_release_upload_staging SET used_at=unixepoch(), multipart_id='', parts_json='[]' WHERE token_hash={:h} AND used_at=0",
			dbx.Params{"h": freshLink.GetString("token_hash")}); err != nil {
			return err
		}
		if err := WriteEvent(tx, EventRecord{Actor: creator.Id, App: freshApp.Id, Action: "release.upload", Detail: map[string]any{
			"release": release.Id, "sha256": sha, "size_bytes": size, "link": freshLink.Id,
			"created": created, "activate": freshLink.GetBool("activate"), "deployed": deployed,
			"deployment_seq": freshApp.GetInt("deployment_seq"),
		}}); err != nil {
			return err
		}
		if freshApp.GetBool("developer_private") {
			if err := put(); err != nil {
				return err
			}
		}
		result = dropapi.UploadResult{
			Release:      releaseOut(release, freshApp.GetString("current_release")),
			Created:      created,
			Deployed:     deployed,
			DeploymentID: deploymentID(freshApp),
		}
		return nil
	})
	if err != nil {
		return dropapi.UploadResult{}, err
	}
	if err := awaitReplica(ctx, app, "release upload"); err != nil {
		return dropapi.UploadResult{}, err
	}
	if placedPrivate {
		nudgeDNS(app)
	}
	return result, nil
}

// finalizeStagedRelease verifies a staged object in releases/staging/<id>,
// promotes the validated executable to releases/<sha256>, and cleans up the
// staging object regardless of outcome.
func finalizeStagedRelease(
	ctx context.Context,
	app core.App,
	row releaseStagingRow,
	now time.Time,
) (any, error) {
	services := servicesOf(app)
	reader, ok := services.Releases.(awsx.BlobReader)
	if !ok || reader == nil {
		return nil, releasesUnavailable()
	}
	info, err := reader.Head(ctx, row.StagingKey)
	if errors.Is(err, awsx.ErrNotFound) {
		return nil, Conflict("upload_missing", "Upload the file to the presigned URL first.")
	}
	if err != nil {
		return nil, err
	}
	// Once an object exists in staging, always remove it when finalization exits.
	defer purgeStagingObject(app, row.StagingKey)

	if info.Size < 1 || info.Size > row.MaxBytes {
		return nil, releaseTooLarge(row.MaxBytes)
	}
	if row.ExpectedBytes > 0 && info.Size != row.ExpectedBytes {
		return nil, Invalid("bytes", "Uploaded file size does not match the registered upload.")
	}
	rc, _, err := awsx.OpenBlob(ctx, reader, row.StagingKey)
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	if row.Kind == "release" {
		link, err := usableLink(app, row.TokenHash, now)
		if err != nil {
			return nil, err
		}
		if link == nil {
			return nil, uploadLinkInvalid()
		}
		appRec, err := app.FindRecordById("apps", link.GetString("app"))
		if err != nil {
			return nil, uploadLinkInvalid()
		}
		creator, err := app.FindRecordById("users", link.GetString("created_by"))
		if err != nil || !canUploadRelease(app, appRec, creator) || creator.GetBool("suspended") || appRec.GetString("owner") != creator.Id || tokenHash(creator.TokenKey()) != row.AccountKey {
			return nil, uploadLinkInvalid()
		}
		if appRec.GetBool("archived") {
			return nil, Conflict(dropapi.CodeAppArchived, "This app is archived. Restore it first.")
		}
		if appRec.GetBool("admin_suspended") {
			return nil, appSuspendedError(appRec)
		}
		file, size, sha, err := spool(rc, row.MaxBytes)
		if file != nil {
			defer func() {
				_ = file.Close()
				_ = os.Remove(file.Name())
			}()
		}
		if err != nil {
			return nil, err
		}
		if row.ExpectedSHA256 != "" && sha != row.ExpectedSHA256 {
			return nil, Invalid("sha256", "Uploaded file checksum does not match.")
		}
		return finalizeReleaseFromFile(ctx, app, link, appRec, creator, file, size, sha, now)
	}

	// kind == "private_build"
	var rawHasher io.Reader = rc
	var hSum = sha256.New()
	if row.ExpectedSHA256 != "" {
		rawHasher = io.TeeReader(rc, hSum)
	}
	result, err := inspectPrivateBuildWithLimit(ctx, app, buildLink{Owner: row.Owner, AccountKey: row.AccountKey}, row.TokenHash, rawHasher, row.MaxBytes, func() error {
		if row.ExpectedSHA256 == "" {
			return nil
		}
		if hex.EncodeToString(hSum.Sum(nil)) != row.ExpectedSHA256 {
			return Invalid("sha256", "Uploaded file checksum does not match.")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	_ = waitExec(app, "UPDATE drop_release_upload_staging SET used_at=unixepoch(), multipart_id='', parts_json='[]' WHERE token_hash={:h} AND used_at=0",
		dbx.Params{"h": row.TokenHash})
	return result, nil
}

func (u *uploader) releaseStagingChunkUpload(
	re *core.RequestEvent,
	hash string,
	expectedKind string,
	rawRange string,
) error {
	var row releaseStagingRow
	err := re.App.DB().NewQuery(`SELECT token_hash,kind,upload_id,owner,account_key,app,staging_key,expected_bytes,expected_sha256,max_bytes,expires_at,multipart_id,received_bytes,next_part,parts_json,used_at
		FROM drop_release_upload_staging
		WHERE token_hash={:h} AND kind={:k} AND used_at=0 AND expires_at>unixepoch()`).
		Bind(dbx.Params{"h": hash, "k": expectedKind}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return writeError(re, uploadLinkInvalid())
	}
	if err != nil {
		return writeError(re, err)
	}
	start, end, total, ok := parseContentRange(rawRange)
	if !ok {
		return writeError(re, Invalid("content_range", "Provide a valid Content-Range header (bytes start-end/total)."))
	}
	if total > row.MaxBytes {
		return writeError(re, releaseTooLarge(row.MaxBytes))
	}
	if row.ExpectedBytes > 0 && total != row.ExpectedBytes {
		return writeError(re, Invalid("bytes", "Uploaded file size does not match the registered upload."))
	}
	chunkLen := end - start + 1
	if chunkLen > dropapi.MaxSingleUploadBytes {
		return writeError(re, &dropapi.Error{
			Status:  http.StatusRequestEntityTooLarge,
			Code:    "chunk_too_large",
			Message: "Upload chunk exceeds the 90 MiB per-request limit.",
		})
	}
	if re.Request.ContentLength >= 0 && re.Request.ContentLength != chunkLen {
		return writeError(re, Invalid("content_range", "Chunk length does not match Content-Range."))
	}

	// Single-chunk Content-Range covering the entire file (<= 90 MiB): handle
	// directly without multipart overhead.
	if start == 0 && end+1 == total && row.ReceivedBytes == 0 && row.MultipartID == "" {
		if expectedKind == "release" {
			return u.serveSingleRelease(re, hash, singleUploadCap(row.MaxBytes))
		}
		return u.serveSinglePrivateBuild(re, hash, buildLink{Owner: row.Owner, AccountKey: row.AccountKey}, singleUploadCap(row.MaxBytes))
	}

	mpStore, ok := servicesOf(re.App).Releases.(awsx.MultipartReleaseStore)
	if !ok || mpStore == nil {
		return writeError(re, releasesUnavailable())
	}
	if start != row.ReceivedBytes {
		return writeError(re, &dropapi.Error{
			Status:  http.StatusConflict,
			Code:    "upload_offset_mismatch",
			Message: fmt.Sprintf("Expected next chunk starting at byte %d.", row.ReceivedBytes),
			Data:    map[string]any{"received_bytes": row.ReceivedBytes},
		})
	}
	isFinal := end+1 == total
	if !isFinal {
		if _, isS3 := servicesOf(re.App).Releases.(*awsx.S3BlobStore); isS3 && chunkLen < releaseMinS3PartBytes {
			return writeError(re, Invalid("content_range", "Non-final upload chunks must be at least 5 MiB."))
		}
	}

	chunkFile, err := os.CreateTemp("", "drop-release-chunk-*")
	if err != nil {
		return writeError(re, err)
	}
	defer chunkFile.Close()
	if err := os.Remove(chunkFile.Name()); err != nil {
		return writeError(re, err)
	}
	n, err := io.Copy(chunkFile, io.LimitReader(re.Request.Body, chunkLen+1))
	if err != nil || n != chunkLen {
		return writeError(re, invalidRelease("Upload chunk was interrupted. Retry this chunk."))
	}

	ctx := re.Request.Context()
	uploadID := row.MultipartID
	if uploadID == "" {
		uploadID, err = mpStore.StartMultipart(ctx, row.StagingKey, "application/octet-stream")
		if err != nil {
			return writeError(re, err)
		}
	}
	partNum := row.NextPart
	if partNum < 1 {
		partNum = 1
	}
	var parts []awsx.CompletedPart
	if row.PartsJSON != "" {
		if err := json.Unmarshal([]byte(row.PartsJSON), &parts); err != nil {
			return writeError(re, err)
		}
	}
	etag, err := mpStore.UploadPart(ctx, row.StagingKey, uploadID, int32(partNum), chunkFile, chunkLen)
	if err != nil {
		if row.MultipartID == "" {
			_ = mpStore.AbortMultipart(ctx, row.StagingKey, uploadID)
		}
		return writeError(re, err)
	}
	parts = append(parts, awsx.CompletedPart{PartNumber: int32(partNum), ETag: etag})
	newSize := row.ReceivedBytes + chunkLen

	if !isFinal {
		encodedParts, err := json.Marshal(parts)
		if err != nil {
			return writeError(re, err)
		}
		if err := waitExec(re.App, `UPDATE drop_release_upload_staging
			SET multipart_id={:u}, received_bytes={:r}, next_part={:p}, parts_json={:j}
			WHERE token_hash={:h} AND used_at=0`, dbx.Params{
			"u": uploadID,
			"r": newSize,
			"p": partNum + 1,
			"j": string(encodedParts),
			"h": hash,
		}); err != nil {
			return writeError(re, err)
		}
		u.markChunked(hash, time.Unix(row.ExpiresAt, 0))
		return re.JSON(http.StatusAccepted, map[string]any{
			"upload_id":      row.UploadID,
			"received_bytes": newSize,
			"total_bytes":    total,
			"state":          "uploading",
		})
	}

	defer u.clearChunked(hash)
	if _, err := mpStore.CompleteMultipart(ctx, row.StagingKey, uploadID, parts); err != nil {
		_ = mpStore.AbortMultipart(ctx, row.StagingKey, uploadID)
		return writeError(re, err)
	}
	result, err := finalizeStagedRelease(ctx, re.App, row, u.now())
	if err != nil {
		// Reset chunk progress so a rejected body leaves the link usable until it expires.
		_, _ = re.App.DB().NewQuery(`UPDATE drop_release_upload_staging SET multipart_id='', received_bytes=0, next_part=1, parts_json='[]' WHERE token_hash={:h} AND used_at=0`).
			Bind(dbx.Params{"h": hash}).Execute()
		return writeError(re, err)
	}
	return re.JSON(http.StatusOK, result)
}

func developerUploadComplete(c *Ctx, in *dropapi.ReleaseUploadCompleteInput) (any, error) {
	uploadID := strings.TrimSpace(in.UploadID)
	if !recordID.MatchString(uploadID) {
		return nil, Invalid("upload_id", "Provide the upload_id returned by developer.upload_link.")
	}
	var row releaseStagingRow
	err := c.App.DB().NewQuery(`SELECT token_hash,kind,upload_id,owner,account_key,app,staging_key,expected_bytes,expected_sha256,max_bytes,expires_at,multipart_id,received_bytes,next_part,parts_json,used_at
		FROM drop_release_upload_staging
		WHERE upload_id={:u} AND kind='release' AND owner={:o} AND account_key={:ak} AND used_at=0 AND expires_at>unixepoch()`).
		Bind(dbx.Params{"u": uploadID, "o": c.Auth.Id, "ak": tokenHash(c.Auth.TokenKey())}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Upload")
	}
	if err != nil {
		return nil, err
	}
	if !claimReleaseComplete(row.UploadID) {
		return nil, Conflict(dropapi.CodeUploadInProgress, "This upload is already being verified.")
	}
	defer releaseReleaseComplete(row.UploadID)
	return finalizeStagedRelease(c.Request.Context(), c.App, row, time.Now().UTC())
}

func developerBuildComplete(c *Ctx, in *dropapi.PrivateBuildCompleteInput) (any, error) {
	uploadID := strings.TrimSpace(in.UploadID)
	if uploadID != "" && !recordID.MatchString(uploadID) {
		return nil, Invalid("upload_id", "Invalid upload_id.")
	}
	var row releaseStagingRow
	var err error
	accountKey := tokenHash(c.Auth.TokenKey())
	if uploadID != "" {
		err = c.App.DB().NewQuery(`SELECT token_hash,kind,upload_id,owner,account_key,app,staging_key,expected_bytes,expected_sha256,max_bytes,expires_at,multipart_id,received_bytes,next_part,parts_json,used_at
			FROM drop_release_upload_staging
			WHERE upload_id={:u} AND kind='private_build' AND owner={:o} AND account_key={:ak} AND used_at=0 AND expires_at>unixepoch()`).
			Bind(dbx.Params{"u": uploadID, "o": c.Auth.Id, "ak": accountKey}).One(&row)
	} else {
		err = c.App.DB().NewQuery(`SELECT token_hash,kind,upload_id,owner,account_key,app,staging_key,expected_bytes,expected_sha256,max_bytes,expires_at,multipart_id,received_bytes,next_part,parts_json,used_at
			FROM drop_release_upload_staging
			WHERE kind='private_build' AND owner={:o} AND account_key={:ak} AND used_at=0 AND expires_at>unixepoch()
			ORDER BY expires_at DESC LIMIT 1`).
			Bind(dbx.Params{"o": c.Auth.Id, "ak": accountKey}).One(&row)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, NotFound("Upload")
	}
	if err != nil {
		return nil, err
	}
	if !claimReleaseComplete(row.UploadID) {
		return nil, Conflict(dropapi.CodeUploadInProgress, "This build upload is already being verified.")
	}
	defer releaseReleaseComplete(row.UploadID)
	return finalizeStagedRelease(c.Request.Context(), c.App, row, time.Now().UTC())
}
