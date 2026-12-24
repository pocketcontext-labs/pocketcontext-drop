package dropserver

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/awsx"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"golang.org/x/sys/unix"
)

const buildCacheKey = "dropInspectedPrivateBuilds"

func init() {
	register("developer.build_upload", privateBuildUpload)
	register("developer.build_status", privateBuildStatus)
	register("developer.build_import", privateBuildImport)
	register("developer.build_create", privateBuildCreate)
	registerPre("developer.build_create", privateBuildCreatePre)
}

// Keep only the latest inspected executable for each developer. Linux unlinks
// the file immediately, so a restart releases all temporary storage.
type inspectedBuild struct {
	file               *os.File
	digest, accountKey string
	size               int64
	manifest           dropapi.AppManifest
	raw                []byte
	minimum            int
	inspectedAt        time.Time
	deadline           time.Time
	timer              *time.Timer
}

type privateBuildCache struct {
	mu      sync.Mutex
	entries map[string]*inspectedBuild
}

func (cache *privateBuildCache) put(owner string, build *inspectedBuild) error {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if old := cache.entries[owner]; old != nil {
		old.timer.Stop()
		old.file.Close()
	} else if len(cache.entries) >= 16 {
		return Conflict("inspection_busy", "Private build storage is busy. Retry shortly.")
	}
	cache.entries[owner] = build
	build.deadline = time.Now().Add(dropapi.UploadLinkTTL)
	build.timer = time.AfterFunc(time.Until(build.deadline), func() {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		if cache.entries[owner] == build {
			delete(cache.entries, owner)
			build.file.Close()
		}
	})
	return nil
}

func (cache *privateBuildCache) get(owner, accountKey, digest string) (inspectedBuild, error) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	build := cache.entries[owner]
	if build == nil || build.digest != digest || build.accountKey != accountKey || !time.Now().Before(build.deadline) {
		return inspectedBuild{}, Conflict("inspection_expired", "Inspect this executable again before creating the app.")
	}
	fd, err := unix.FcntlInt(build.file.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return inspectedBuild{}, err
	}
	copy := *build
	copy.file = os.NewFile(uintptr(fd), "inspected-private-build")
	return copy, nil
}

func (cache *privateBuildCache) peek(owner, accountKey string) *dropapi.InspectedBuild {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	build := cache.entries[owner]
	if build == nil || build.accountKey != accountKey || !time.Now().Before(build.deadline) {
		return nil
	}
	return &dropapi.InspectedBuild{
		Product:           build.manifest.App,
		Version:           build.manifest.Version,
		SHA256:            build.digest,
		SizeBytes:         build.size,
		MinimumMultiplier: build.minimum,
		InspectedAt:       build.inspectedAt.UTC().Format(time.RFC3339Nano),
		ExpiresAt:         build.deadline.UTC().Format(time.RFC3339),
	}
}

func privateBuildUpload(c *Ctx, in *dropapi.PrivateBuildUploadInput) (any, error) {
	services := servicesOf(c.App)
	if services.Releases == nil {
		return nil, releasesUnavailable()
	}
	token := security.RandomString(dropapi.UploadTokenLength)
	hash := tokenHash(token)
	path := dropapi.UploadRoutePrefix + token
	expires := time.Now().Add(dropapi.UploadLinkTTL)
	if err := waitExec(c.App, `INSERT INTO drop_private_build_links(owner,token_hash,account_key,expires_at)
		VALUES({:o},{:t},{:k},{:e}) ON CONFLICT(owner) DO UPDATE SET token_hash=excluded.token_hash,
		account_key=excluded.account_key,expires_at=excluded.expires_at`, dbx.Params{"o": c.Auth.Id, "t": hash, "k": tokenHash(c.Auth.TokenKey()), "e": expires.Unix()}); err != nil {
		return nil, err
	}
	uploadID, direct, err := createReleaseStaging(c, "private_build", hash, "", in.Bytes, in.SHA256, services.ReleaseMaxBytes, expires)
	if err != nil {
		return nil, err
	}
	return dropapi.UploadLink{
		Path:           path,
		URL:            c.publicURL() + path,
		Method:         http.MethodPut,
		ExpiresAt:      expires.UTC().Format(time.RFC3339),
		MaxBytes:       services.ReleaseMaxBytes,
		SingleMaxBytes: singleUploadCap(services.ReleaseMaxBytes),
		ChunkBytes:     dropapi.ReleaseChunkBytes,
		UploadID:       uploadID,
		DirectUpload:   direct,
	}, nil
}

func privateBuildStatus(c *Ctx, _ *dropapi.MeInput) (any, error) {
	accountKey := tokenHash(c.Auth.TokenKey())
	var pending int
	if err := c.App.DB().NewQuery(
		"SELECT COUNT(*) FROM drop_private_build_links WHERE owner={:o} AND account_key={:k} AND expires_at>unixepoch()",
	).Bind(dbx.Params{"o": c.Auth.Id, "k": accountKey}).Row(&pending); err != nil {
		return nil, err
	}
	var build *dropapi.InspectedBuild
	if cache, ok := c.App.Store().Get(buildCacheKey).(*privateBuildCache); ok && cache != nil {
		build = cache.peek(c.Auth.Id, accountKey)
	}
	return dropapi.PrivateBuildStatus{
		PendingUpload: pending > 0,
		Build:         build,
	}, nil
}

type buildLink struct {
	Owner      string `db:"owner"`
	AccountKey string `db:"account_key"`
}

func checkBuildOwner(app core.App, link buildLink) error {
	account, err := app.FindRecordById("users", link.Owner)
	if errors.Is(err, sql.ErrNoRows) {
		return uploadLinkInvalid()
	}
	if err != nil {
		return err
	}
	if account.GetBool("suspended") || !isDeveloper(account) || tokenHash(account.TokenKey()) != link.AccountKey {
		return uploadLinkInvalid()
	}
	return nil
}

func (u *uploader) privateBuildOrCandidate(re *core.RequestEvent, hash string) error {
	var link buildLink
	err := re.App.DB().NewQuery("SELECT owner,account_key FROM drop_private_build_links WHERE token_hash={:h} AND expires_at>unixepoch()").Bind(dbx.Params{"h": hash}).One(&link)
	if errors.Is(err, sql.ErrNoRows) {
		return u.candidateOrProbe(re, hash)
	}
	if err != nil {
		return writeError(re, err)
	}
	if err := checkBuildOwner(re.App, link); err != nil {
		return writeError(re, err)
	}
	if !u.claim(hash) {
		return writeError(re, Conflict("upload_in_progress", "This executable is already uploading."))
	}
	defer u.release(hash)
	select {
	case u.slots <- struct{}{}:
		defer func() { <-u.slots }()
	default:
		return rateLimited(re, "The release checker is busy.")
	}
	if cr := strings.TrimSpace(re.Request.Header.Get("Content-Range")); cr != "" {
		return u.releaseStagingChunkUpload(re, hash, "private_build", cr)
	}
	services := servicesOf(re.App)
	singleCap := singleUploadCap(services.ReleaseMaxBytes)
	if re.Request.ContentLength > singleCap {
		if services.ReleaseMaxBytes > singleCap {
			return writeError(re, releaseTooLargeSingle(singleCap, services.ReleaseMaxBytes))
		}
		return writeError(re, releaseTooLarge(services.ReleaseMaxBytes))
	}
	return u.serveSinglePrivateBuild(re, hash, link, singleCap)
}

func (u *uploader) serveSinglePrivateBuild(re *core.RequestEvent, hash string, link buildLink, maxBytes int64) error {
	result, err := inspectPrivateBuildWithLimit(re.Request.Context(), re.App, link, hash, re.Request.Body, maxBytes, nil)
	if err != nil {
		return writeError(re, err)
	}
	_ = waitExec(re.App, "UPDATE drop_release_upload_staging SET used_at=unixepoch(), multipart_id='', parts_json='[]' WHERE token_hash={:h} AND used_at=0",
		dbx.Params{"h": hash})
	return re.JSON(http.StatusOK, result)
}

func privateBuildImport(c *Ctx, in *dropapi.ImportURLInput) (any, error) {
	link := buildLink{Owner: c.Auth.Id, AccountKey: tokenHash(c.Auth.TokenKey())}
	return downloadReleaseURL(c, in, func(r io.Reader, _ string) (any, error) {
		return inspectPrivateBuild(c.Request.Context(), c.App, link, "", r)
	})
}

func inspectPrivateBuild(ctx context.Context, app core.App, link buildLink, hash string, body io.Reader) (any, error) {
	return inspectPrivateBuildWithLimit(ctx, app, link, hash, body, servicesOf(app).ReleaseMaxBytes, nil)
}

func inspectPrivateBuildWithLimit(ctx context.Context, app core.App, link buildLink, hash string, body io.Reader, maxBytes int64, verifyRaw func() error) (any, error) {
	services := servicesOf(app)
	if services.Releases == nil {
		return nil, releasesUnavailable()
	}
	if maxBytes <= 0 || maxBytes > services.ReleaseMaxBytes {
		maxBytes = services.ReleaseMaxBytes
	}
	file, size, digest, err := spoolBuild(body, maxBytes)
	if file != nil {
		defer func() {
			if file != nil {
				file.Close()
			}
		}()
		if unlinkErr := os.Remove(file.Name()); unlinkErr != nil {
			return nil, unlinkErr
		}
	}
	if err != nil {
		return nil, err
	}
	if verifyRaw != nil {
		if err := verifyRaw(); err != nil {
			return nil, err
		}
	}
	outcome, raw, err := probeFile(ctx, app, file, size, digest)
	if err != nil {
		return nil, probePending(err, "The private release checker is unavailable. Retry the inspection.")
	}
	if outcome != "success" {
		return nil, Invalid("manifest", "The executable must implement --drop-manifest.")
	}
	m, minimum, err := workspaceManifest(raw)
	if err != nil {
		return nil, err
	}
	build := &inspectedBuild{file: file, size: size, digest: digest, accountKey: link.AccountKey, manifest: m, raw: raw, minimum: minimum, inspectedAt: time.Now().UTC()}
	err = app.RunInTransaction(func(tx core.App) error {
		if err := checkBuildOwner(tx, link); err != nil {
			return err
		}
		if hash != "" {
			res, err := tx.DB().NewQuery("DELETE FROM drop_private_build_links WHERE token_hash={:h} AND expires_at>unixepoch()").Bind(dbx.Params{"h": hash}).Execute()
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return uploadLinkInvalid()
			}
		}
		if err := WriteEvent(tx, EventRecord{Actor: link.Owner, Action: "developer.build_checked"}); err != nil {
			return err
		}
		cache := app.Store().Get(buildCacheKey).(*privateBuildCache)
		if err := cache.put(link.Owner, build); err != nil {
			return err
		}
		file = nil // cache now owns the descriptor
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"sha256": digest, "product": m.App, "version": m.Version, "minimum_multiplier": minimum}, nil
}

type preparedPrivateBuild struct {
	build inspectedBuild
	key   string
}

func (p *preparedPrivateBuild) Close() {
	if p != nil && p.build.file != nil {
		_ = p.build.file.Close()
	}
}

// privateBuildCreatePre seals and uploads the private release to S3 outside
// SQLite's write lock so a slow upload never stalls control-plane writes.
func privateBuildCreatePre(c *Ctx, in *dropapi.PrivateBuildCreate) (any, error) {
	if !awsx.ValidSHA256(in.SHA256) {
		return nil, Invalid("sha256", "Choose an inspected executable.")
	}
	if in.Multiplier < 1 || in.Multiplier > 8 {
		return nil, Invalid("multiplier", "Choose a multiplier between 1 and 8.")
	}
	if _, err := cleanName(in.Name); err != nil {
		return nil, err
	}
	cache := c.App.Store().Get(buildCacheKey).(*privateBuildCache)
	build, err := cache.get(c.Auth.Id, tokenHash(c.Auth.TokenKey()), in.SHA256)
	if err != nil {
		return nil, err
	}
	services := servicesOf(c.App)
	if services.Releases == nil {
		_ = build.file.Close()
		return nil, releasesUnavailable()
	}
	key, err := awsx.ReleaseKey(build.digest)
	if err != nil {
		_ = build.file.Close()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), uploadStoreTimeout)
	defer cancel()
	if _, err := services.Releases.PutIfAbsent(ctx, key, io.NewSectionReader(build.file, 0, build.size), build.size, build.digest); err != nil {
		_ = build.file.Close()
		return nil, &dropapi.Error{Status: http.StatusServiceUnavailable, Code: "store_unavailable", Message: "The release store is unavailable. Retry creating the app."}
	}
	return &preparedPrivateBuild{build: build, key: key}, nil
}

func privateBuildCreate(c *Ctx, in *dropapi.PrivateBuildCreate) (any, error) {
	prep, _ := c.pre.(*preparedPrivateBuild)
	if prep == nil {
		return nil, Invalid("sha256", "Choose an inspected executable.")
	}
	build := prep.build
	m := build.manifest
	features := manifestWorkspaceRuntime(m)
	tier := appspec.TierSpec(in.Multiplier)
	raw, err := createApp(c, &dropapi.AppCreateInput{
		Name: in.Name, Slug: "dev-" + core.GenerateDefaultRandomId(),
		ExecutableName: m.App, HTTPPort: &m.HTTPPort, HookPort: &m.HookPort,
		HealthKind: m.Health, Env: map[string]string{"PORT": strconv.Itoa(m.HTTPPort)},
		VCPU: &tier.VCPU, MemoryMiB: &tier.MemoryMiB, DiskMiB: &tier.DiskMiB,
	}, features)
	if err != nil {
		return nil, err
	}
	a, err := c.App.FindRecordById("apps", raw.(dropapi.AppResult).App.ID)
	if err != nil {
		return nil, err
	}
	a.Set("private_tiered", true)
	if err := c.App.Save(a); err != nil {
		return nil, err
	}
	if err := placeApp(c, a); err != nil {
		return nil, err
	}
	a, err = c.App.FindRecordById("apps", a.Id)
	if err != nil {
		return nil, err
	}
	r, _, err := findOrCreateRelease(c.App, a, build.digest, prep.key, build.size, m.Version, c.Auth.Id)
	if err != nil {
		return nil, err
	}
	r.Set("private_manifest", build.raw)
	if err := c.App.Save(r); err != nil {
		return nil, err
	}
	if err := checkPrivateManifest(c.App, a, r); err != nil {
		return nil, err
	}
	if _, err := applyGuestIdentityForManifest(c.App, a, &m); err != nil {
		return nil, err
	}
	if _, err := setCurrentRelease(c.App, a, r); err != nil {
		return nil, err
	}
	if err := c.App.Save(a); err != nil {
		return nil, err
	}
	c.Event(Event{App: a.Id, Detail: map[string]any{"release": r.Id, "sha256": build.digest}})
	return dropapi.AppResult{App: c.appOut(a, nil)}, nil
}
