package dropserver

import (
	"archive/zip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const importLinkTTL = 15 * time.Minute

func init() {
	register("backup.import_begin", backupImportBegin)
	register("backup.import_apply", backupImportApply)
}

type importLinkRow struct {
	BackupID   string `db:"backup_id"`
	Owner      string `db:"owner"`
	AccountKey string `db:"account_key"`
	MaxBytes   int64  `db:"max_bytes"`
}

func backupImportBegin(c *Ctx, in *dropapi.BackupImportBeginInput) (any, error) {
	store := servicesOf(c.App).Backups
	if store == nil {
		return nil, Conflict("backups_unavailable", "Backup storage is unavailable.")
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
	if in.Bytes > dropapi.MaxLegacyBackupProxyBytes && in.SHA256 == "" {
		return nil, Invalid("sha256", "Archives larger than 90 MiB require sha256 for direct object-storage upload.")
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

	if in.SHA256 != "" {
		if presigner, ok := store.(awsx.BackupPresigner); ok {
			signed, err := presigner.PresignBackupPut(c.Request.Context(), backupKey(c.Auth.Id, backupID), in.Bytes, in.SHA256, importLinkTTL)
			if err == nil {
				result["upload"] = signed
			} else if !errors.Is(err, awsx.ErrPresignUnsupported) {
				return nil, err
			}
		}
	}

	if in.Bytes <= dropapi.MaxLegacyBackupProxyBytes {
		token := security.RandomString(dropapi.UploadTokenLength)
		err = waitExec(c.App, `INSERT INTO drop_backup_import_links(token_hash,backup_id,owner,account_key,max_bytes,expires_at,used_at)
			VALUES({:h},{:b},{:o},{:k},{:m},{:e},0)`,
			dbx.Params{
				"h": tokenHash(token),
				"b": backupID,
				"o": c.Auth.Id,
				"k": tokenHash(c.Auth.TokenKey()),
				"m": min(maxBytes, dropapi.MaxLegacyBackupProxyBytes),
				"e": now.Add(importLinkTTL).Unix(),
			})
		if err != nil {
			return nil, err
		}
		result["proxy_upload"] = map[string]any{
			"path":      dropapi.UploadRoutePrefix + token,
			"method":    http.MethodPut,
			"max_bytes": min(maxBytes, dropapi.MaxLegacyBackupProxyBytes),
		}
	}

	if result["upload"] == nil && result["proxy_upload"] == nil {
		return nil, Conflict("presign_unavailable", "Direct backup upload is unavailable for archives larger than 90 MiB.")
	}

	c.Event(Event{App: targetAppID, Detail: map[string]any{"backup": backupID, "product": product, "bytes": in.Bytes}})
	c.AnswerAfterReplica()
	return result, nil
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
		store := servicesOf(c.App).Backups
		if store == nil {
			return nil, Conflict("backups_unavailable", "Backup storage is unavailable.")
		}
		info, err := store.Head(c.Request.Context(), backupKey(c.Auth.Id, b.ID))
		if err != nil {
			return nil, Conflict("backup_missing", "Upload the archive first before starting the import.")
		}
		if info.Size < 1 || (b.Bytes > 0 && info.Size != b.Bytes) {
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
		if err := waitExec(c.App, "UPDATE drop_backups SET state='ready',created=unixepoch(),bytes={:n},sha256={:d} WHERE id={:b}",
			dbx.Params{"n": info.Size, "d": digest, "b": b.ID}); err != nil {
			return nil, err
		}
		b.State = "ready"
		b.Bytes = info.Size
		b.SHA256 = digest
	}
	return applyBackupRestore(c, b, in.SameApp, in.TargetApp, in.NewName, in.Multiplier)
}

func (u *uploader) backupImportUpload(re *core.RequestEvent, hash string) error {
	var link importLinkRow
	err := re.App.DB().NewQuery(`SELECT backup_id,owner,account_key,max_bytes FROM drop_backup_import_links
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
		return writeError(re, Conflict("backups_unavailable", "Backup storage is unavailable."))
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
	if maxBytes <= 0 || maxBytes > dropapi.MaxLegacyBackupProxyBytes {
		maxBytes = dropapi.MaxLegacyBackupProxyBytes
	}
	if re.Request.ContentLength > maxBytes {
		return writeError(re, &dropapi.Error{Status: http.StatusRequestEntityTooLarge, Code: "archive_too_large", Message: "Backup archive exceeds the upload size limit."})
	}

	f, err := os.CreateTemp("", "drop-backup-import-*")
	if err != nil {
		return writeError(re, err)
	}
	defer f.Close()
	if err := os.Remove(f.Name()); err != nil {
		return writeError(re, err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(re.Request.Body, maxBytes+1))
	if err != nil {
		return writeError(re, Invalid("archive", "Backup upload was interrupted. Try again."))
	}
	if n == 0 {
		return writeError(re, Invalid("archive", "Backup archive is empty."))
	}
	if n > maxBytes {
		return writeError(re, &dropapi.Error{Status: http.StatusRequestEntityTooLarge, Code: "archive_too_large", Message: "Backup archive exceeds the upload size limit."})
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if expected.Bytes > 0 && n != expected.Bytes {
		return writeError(re, Invalid("archive", "Uploaded archive size does not match the registered import."))
	}
	if expected.SHA256 != "" && digest != expected.SHA256 {
		return writeError(re, Invalid("archive", "Uploaded archive checksum does not match."))
	}
	if err := verifyPortableZipManifest(f, n, expected.Product); err != nil {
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
	if err := re.App.RunInTransaction(func(tx core.App) error {
		r, err := tx.DB().NewQuery(`UPDATE drop_backup_import_links SET used_at=unixepoch()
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
		return writeError(re, err)
	}
	if err := awaitReplica(ctx, re.App, "backup import upload"); err != nil {
		return writeError(re, err)
	}
	return re.JSON(http.StatusOK, map[string]any{
		"backup": link.BackupID,
		"bytes":  n,
		"sha256": digest,
		"state":  "ready",
	})
}

func verifyPortableZipManifest(f *os.File, size int64, expectedProduct string) error {
	zr, err := zip.NewReader(f, size)
	if err != nil {
		return errors.New("upload must be a valid portable backup ZIP archive")
	}
	var manifestFile *zip.File
	hasDB := false
	for _, item := range zr.File {
		switch item.Name {
		case "manifest.json":
			manifestFile = item
		case "local/data.db":
			hasDB = true
		}
	}
	if manifestFile == nil || !hasDB {
		return errors.New("ZIP archive must contain manifest.json and local/data.db (drop-backup/v1)")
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
