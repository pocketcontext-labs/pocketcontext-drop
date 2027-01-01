package hostservices

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"golang.org/x/time/rate"
)

// App is one app the proxy serves: its current deployment, replica bucket
// and limits, as the node agent last applied them.
type App struct {
	GrantID      string
	AppID        string
	DeploymentID string
	Bucket       string
	Region       string
	SignInEmail  string
	ActionInbox  bool
	WakeStream   bool
	Limits       Limits
}

// Limits bound one app. Zero quota and budget mean no limit.
type Limits struct {
	RPS              float64
	Burst            int
	MaxObjectBytes   int64
	StoredBytesQuota int64
	MonthlyBytesOut  int64
}

// Default limits when the desired document names none.
const (
	DefaultRPS            = 20
	DefaultBurst          = 200
	DefaultMaxObjectBytes = 100 << 20
)

// WithDefaults fills unset rate, burst and object size.
func (l Limits) WithDefaults() Limits {
	if l.RPS <= 0 {
		l.RPS = DefaultRPS
	}
	if l.Burst <= 0 {
		l.Burst = DefaultBurst
	}
	if l.MaxObjectBytes <= 0 {
		l.MaxObjectBytes = DefaultMaxObjectBytes
	}
	return l
}

// Credentials returns the app's own AWS session.
type Credentials interface {
	Credentials(ctx context.Context, appID string) (aws.Credentials, error)
}

// Proxy is the S3 proxy shared by every app on the node.
type Proxy struct {
	Upstream Upstream
	Creds    Credentials
	Usage    *Usage
	Now      func() time.Time
	Logf     func(string, ...any)

	upstreamOnce sync.Once
	upstreamHTTP *http.Client

	mu            sync.Mutex
	limiters      map[string]*limiter
	stored        map[string]*inventory
	listing       map[string]chan struct{} // appId → in-flight ListObjectsV2 singleflight
	inFlight      map[string]int64         // appId → reserved bytes of in-flight writes
	inFlightOut   map[string]int64         // appId → reserved bytes of in-flight downloads
	uploads       map[string]map[int]int64 // uploadId → part → bytes
	uploadKey     map[string]string        // uploadId → appId
	uploadUpdated map[string]time.Time     // uploadId → last activity
}

const (
	maxTrackedUploadsPerApp = 64
	trackedUploadTTL        = 24 * time.Hour
	// Buffer small PUT/UploadPart payloads (e.g. Litestream .ltx frames) in memory
	// so the proxy can set GetBody and transparently retry stale keep-alive EOFs
	// against AWS S3 without surfacing spurious PutObject:transport errors.
	maxBufferedPutBytes = 4 << 20
	maxTransportRetries = 2
)

func (p *Proxy) upstreamClient() *http.Client {
	p.upstreamOnce.Do(func() {
		base := p.Upstream.Client
		var transport http.RoundTripper
		var timeout time.Duration
		if base != nil {
			transport = base.Transport
			timeout = base.Timeout
		}
		if transport == nil {
			transport = &http.Transport{
				DialContext: (&net.Dialer{
					Timeout:   15 * time.Second,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				TLSHandshakeTimeout:   15 * time.Second,
				ResponseHeaderTimeout: 60 * time.Second,
				// Shorter than AWS S3's idle keep-alive close window (~20s) to avoid
				// stale-connection EOFs on non-rewindable streaming PutObject calls.
				IdleConnTimeout:       15 * time.Second,
				ExpectContinueTimeout: 2 * time.Second,
				MaxIdleConns:          100,
				MaxIdleConnsPerHost:   32,
			}
		}
		p.upstreamHTTP = &http.Client{
			Transport:     transport,
			Timeout:       timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	})
	return p.upstreamHTTP
}

// PruneApps removes cached per-app state for apps no longer registered on this node.
func (p *Proxy) PruneApps(active map[string]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id := range p.limiters {
		if !active[id] {
			delete(p.limiters, id)
		}
	}
	for id := range p.stored {
		if !active[id] {
			delete(p.stored, id)
		}
	}
	for uid, owner := range p.uploadKey {
		if !active[owner] {
			delete(p.uploads, uid)
			delete(p.uploadKey, uid)
			delete(p.uploadUpdated, uid)
		}
	}
}

type limiter struct {
	rps   float64
	burst int
	l     *rate.Limiter
}

func (p *Proxy) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Proxy) logf(format string, args ...any) {
	if p.Logf != nil {
		p.Logf(format, args...)
	}
}

// allow takes one token from the app's bucket.
func (p *Proxy) allow(app App) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.limiters == nil {
		p.limiters = map[string]*limiter{}
	}
	l := p.limiters[app.AppID]
	if l == nil || l.rps != app.Limits.RPS || l.burst != app.Limits.Burst {
		l = &limiter{rps: app.Limits.RPS, burst: app.Limits.Burst, l: rate.NewLimiter(rate.Limit(app.Limits.RPS), app.Limits.Burst)}
		p.limiters[app.AppID] = l
	}
	return l.l.AllowN(p.now(), 1)
}

// ServeApp serves one guest request for app.
func (p *Proxy) ServeApp(w http.ResponseWriter, r *http.Request, app App) {
	app.Limits = app.Limits.WithDefaults()
	prefix := app.AppID + "/"
	usage := p.Usage.deployment(app.AppID, app.DeploymentID)
	fail := func(e *s3Error) {
		if e.code == "QuotaExceeded" || e.code == "DownloadBudgetExceeded" {
			usage.budgetRefusal()
		} else {
			usage.reject()
		}
		writeError(w, e)
	}
	if !p.allow(app) {
		fail(refuse(http.StatusServiceUnavailable, "SlowDown", "Please reduce your request rate."))
		return
	}
	req, e := parseRequest(r, app.Bucket, prefix)
	if e != nil {
		fail(e)
		return
	}
	req.grantID = app.GrantID
	pl, e := preparePayload(r, app.Limits.MaxObjectBytes)
	if e != nil {
		fail(e)
		return
	}
	in := &countingReader{r: pl.body}
	pl.body = in
	var deleted []string
	var reserved int64
	var bufferedBody []byte
	defer func() {
		if reserved > 0 {
			p.releaseInFlight(app.AppID, reserved)
		}
	}()
	switch req.op {
	case OpPutObject, OpUploadPart:
		req.size = pl.decoded
		var e *s3Error
		reserved, e = p.admitWrite(r.Context(), app, req)
		if e != nil {
			fail(e)
			return
		}
		if pl.length > 0 && pl.length <= maxBufferedPutBytes {
			raw, err := io.ReadAll(io.LimitReader(pl.body, pl.length+1))
			if err != nil {
				if r.Context().Err() != nil {
					fail(refuse(http.StatusServiceUnavailable, "ServiceUnavailable", "Request cancelled."))
					return
				}
				fail(refuse(http.StatusBadRequest, "IncompleteBody", "The request body could not be read completely."))
				return
			}
			if int64(len(raw)) != pl.length {
				fail(refuse(http.StatusBadRequest, "IncompleteBody", "You did not provide the number of bytes specified by the Content-Length HTTP header."))
				return
			}
			bufferedBody = raw
			pl.body = bytes.NewReader(bufferedBody)
		}
	case OpDeleteObjects:
		xmlBody := pl.body
		if pl.chunked {
			if pl.decoded > maxXMLBody {
				fail(refuse(http.StatusBadRequest, "MalformedXML", "the delete list is too large"))
				return
			}
			xmlBody = &exactReader{r: newChunkDecoder(io.LimitReader(pl.body, pl.length)), n: pl.decoded}
		}
		clean, keys, md5B64, shaHex, e := readDeleteKeys(xmlBody, prefix)
		if e != nil {
			fail(e)
			return
		}
		deleted = keys
		bufferedBody = clean
		pl.body = bytes.NewReader(clean)
		pl.length = int64(len(clean))
		pl.decoded = int64(len(clean))
		pl.hash = shaHex
		pl.contentMD5 = md5B64
		pl.chunked = false
		pl.rewritten = true
	case OpCompleteUpload:
		raw, err := io.ReadAll(io.LimitReader(pl.body, maxXMLBody+1))
		if err != nil || len(raw) > maxXMLBody {
			fail(refuse(http.StatusBadRequest, "MalformedXML", "the part list is too large"))
			return
		}
		if e := p.admitCompleteUpload(r.Context(), app, req); e != nil {
			fail(e)
			return
		}
		pl.body = bytes.NewReader(raw)
		pl.length = int64(len(raw))
	case OpCreateUpload:
		if e := p.admitCreateUpload(app); e != nil {
			fail(e)
			return
		}
	case OpGetObject:
		if app.Limits.MonthlyBytesOut > 0 && p.Usage.monthOut(app.AppID, p.now())+p.reservedOut(app.AppID) >= app.Limits.MonthlyBytesOut {
			fail(refuse(http.StatusForbidden, "DownloadBudgetExceeded", "The app's monthly download budget is used up."))
			return
		}
	}
	creds, err := p.Creds.Credentials(r.Context(), app.AppID)
	if err != nil {
		p.logf("host services: %s: credentials: %v", app.AppID, err)
		usage.stsError(stsErrorCode(err))
		fail(refuse(http.StatusServiceUnavailable, "ServiceUnavailable", "Credentials are temporarily unavailable."))
		return
	}
	attempts := 1
	if canRetryUpstreamTransport(req.op, r, pl.length, bufferedBody != nil) {
		attempts += maxTransportRetries
	}
	var resp *http.Response
	for attempt := 0; attempt < attempts; attempt++ {
		if bufferedBody != nil {
			pl.body = bytes.NewReader(bufferedBody)
		}
		out, buildErr := p.Upstream.build(r.Context(), r, req, pl, app.Bucket, app.Region, creds, p.now())
		if buildErr != nil {
			fail(refuse(http.StatusInternalServerError, "InternalError", "The request could not be signed."))
			return
		}
		resp, err = p.upstreamClient().Do(out)
		if err == nil {
			break
		}
		if r.Context().Err() != nil || attempt+1 >= attempts || !isRetryableTransportErr(err) {
			break
		}
	}
	if err == nil {
		usage.request(req.op.Class(), in.n)
	}
	if err != nil {
		if r.Context().Err() == nil {
			p.logf("host services: %s: %s: %v", app.AppID, req.op, err)
			usage.upstreamTransport(req.op)
		}
		fail(refuse(http.StatusServiceUnavailable, "ServiceUnavailable", "Storage is temporarily unavailable."))
		return
	}
	defer resp.Body.Close()
	var respBody io.Reader = resp.Body
	if resp.StatusCode >= http.StatusBadRequest {
		peek, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		errCode := parseS3ErrorCode(peek)
		if isAnomalousUpstreamStatus(resp.StatusCode, errCode) {
			p.logf("host services: %s: %s upstream %d %s", app.AppID, req.op, resp.StatusCode, errCode)
			usage.upstreamError(resp.StatusCode, req.op, errCode)
		}
		respBody = io.MultiReader(bytes.NewReader(peek), resp.Body)
	}
	var reservedOut int64
	var remainingOut int64 = -1
	if req.op == OpGetObject && resp.StatusCode/100 == 2 && app.Limits.MonthlyBytesOut > 0 {
		used := p.Usage.monthOut(app.AppID, p.now())
		p.mu.Lock()
		inFlight := p.inFlightOut[app.AppID]
		rem := app.Limits.MonthlyBytesOut - used - inFlight
		if rem <= 0 || (resp.ContentLength > 0 && resp.ContentLength > rem) {
			p.mu.Unlock()
			usage.budgetRefusal()
			writeError(w, refuse(http.StatusForbidden, "DownloadBudgetExceeded", "The app's monthly download budget does not cover this object."))
			return
		}
		if resp.ContentLength > 0 {
			reservedOut = resp.ContentLength
			if p.inFlightOut == nil {
				p.inFlightOut = map[string]int64{}
			}
			p.inFlightOut[app.AppID] += reservedOut
		}
		remainingOut = rem
		p.mu.Unlock()
		if reservedOut > 0 {
			defer p.releaseInFlightOut(app.AppID, reservedOut)
		}
	}
	for name, values := range resp.Header {
		switch name {
		case "Connection", "Keep-Alive", "Transfer-Encoding", "Proxy-Authenticate", "Upgrade":
			continue
		}
		w.Header()[name] = values
	}
	if req.op == OpCreateUpload && resp.StatusCode/100 == 2 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		var created createResult
		if xml.Unmarshal(raw, &created) == nil && created.UploadID != "" {
			p.registerUpload(app.AppID, created.UploadID)
		}
		w.WriteHeader(resp.StatusCode)
		n, _ := w.Write(raw)
		p.Usage.bytesOut(app.AppID, app.DeploymentID, int64(n), p.now())
		p.afterResponse(app, req, resp.StatusCode, deleted)
		return
	}
	w.WriteHeader(resp.StatusCode)
	var body io.Reader = respBody
	if remainingOut >= 0 {
		body = io.LimitReader(respBody, remainingOut)
	}
	n, _ := io.Copy(w, body)
	p.Usage.bytesOut(app.AppID, app.DeploymentID, n, p.now())
	p.afterResponse(app, req, resp.StatusCode, deleted)
}

func (p *Proxy) reservedOut(appID string) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inFlightOut[appID]
}

// canRetryUpstreamTransport reports whether op is an idempotent S3 request
// whose payload can be replayed safely if an upstream connection drops mid-flight
// (for example, an AWS S3 stale keep-alive EOF on a small Litestream PutObject).
func canRetryUpstreamTransport(op Op, r *http.Request, wireLen int64, buffered bool) bool {
	if wireLen > 0 && !buffered {
		return false
	}
	switch op {
	case OpPutObject:
		// Never blindly replay conditional writes (e.g. If-None-Match: * lock/enrollment).
		if r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Match") != "" {
			return false
		}
		return true
	case OpUploadPart, OpDeleteObject, OpDeleteObjects, OpGetObject, OpHeadObject, OpListObjectsV2:
		return true
	default:
		return false
	}
}

// isRetryableTransportErr matches fast connection-drop errors (stale keep-alive
// EOF, TCP reset, broken pipe, HTTP/2 GOAWAY) while leaving timeouts, context
// cancellations, DNS, and TLS errors untouched.
func isRetryableTransportErr(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNABORTED) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "EOF") ||
		strings.Contains(msg, "connection reset by peer") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "use of closed network connection") ||
		strings.Contains(msg, "server sent GOAWAY") ||
		strings.Contains(msg, "client connection lost")
}

func (p *Proxy) releaseInFlightOut(appID string, n int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inFlightOut != nil {
		p.inFlightOut[appID] -= n
		if p.inFlightOut[appID] <= 0 {
			delete(p.inFlightOut, appID)
		}
	}
}

func (p *Proxy) admitCreateUpload(app App) *s3Error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneExpiredUploadsLocked(p.now())
	_, _, count := p.appUploadStatsLocked(app.AppID, "", -1)
	if count >= maxTrackedUploadsPerApp {
		return refuse(http.StatusTooManyRequests, "TooManyUploads", "Too many concurrent multipart uploads for this app.")
	}
	return nil
}

func (p *Proxy) registerUpload(appID, uploadID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.uploads == nil {
		p.uploads = map[string]map[int]int64{}
		p.uploadKey = map[string]string{}
		p.uploadUpdated = map[string]time.Time{}
	}
	if p.uploads[uploadID] == nil {
		p.uploads[uploadID] = map[int]int64{}
	}
	p.uploadKey[uploadID] = appID
	p.uploadUpdated[uploadID] = p.now()
}

func (p *Proxy) releaseInFlight(appID string, n int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inFlight != nil {
		p.inFlight[appID] -= n
		if p.inFlight[appID] <= 0 {
			delete(p.inFlight, appID)
		}
	}
}

// pruneExpiredUploadsLocked sweeps stale abandoned multipart bookkeeping entries.
func (p *Proxy) pruneExpiredUploadsLocked(now time.Time) {
	for uid, ts := range p.uploadUpdated {
		if now.Sub(ts) > trackedUploadTTL {
			delete(p.uploads, uid)
			delete(p.uploadKey, uid)
			delete(p.uploadUpdated, uid)
		}
	}
}

// appUploadStatsLocked returns the total uncommitted bytes across all tracked
// multipart uploads for appID, the bytes of excludeUpload (excluding replacePart),
// and the number of active uploads for appID.
func (p *Proxy) appUploadStatsLocked(appID, excludeUpload string, replacePart int) (allUploads, thisUpload int64, count int) {
	for uid, owner := range p.uploadKey {
		if owner != appID {
			continue
		}
		count++
		for part, n := range p.uploads[uid] {
			if uid == excludeUpload && part == replacePart {
				continue
			}
			allUploads += n
			if uid == excludeUpload {
				thisUpload += n
			}
		}
	}
	return allUploads, thisUpload, count
}

// admitWrite checks the object size cap and the stored-bytes quota before
// any byte is sent, and reserves req.size in p.inFlight to prevent concurrent TOCTOU overshoot.
func (p *Proxy) admitWrite(ctx context.Context, app App, req *s3Request) (int64, *s3Error) {
	if req.size > app.Limits.MaxObjectBytes {
		return 0, refuse(http.StatusBadRequest, "EntityTooLarge", "The object exceeds the app's maximum object size.")
	}
	var stored, existing int64
	if app.Limits.StoredBytesQuota > 0 {
		var err error
		stored, existing, err = p.storedBytes(ctx, app, req.key)
		if err != nil {
			p.logf("host services: %s: inventory: %v", app.AppID, err)
			return 0, refuse(http.StatusServiceUnavailable, "ServiceUnavailable", "Stored bytes are temporarily unknown.")
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneExpiredUploadsLocked(p.now())
	var allUploads, thisUpload int64
	if req.op == OpUploadPart {
		if owner, ok := p.uploadKey[req.upload]; ok && owner != app.AppID {
			return 0, accessDenied("unknown upload")
		}
		var activeCount int
		allUploads, thisUpload, activeCount = p.appUploadStatsLocked(app.AppID, req.upload, req.part)
		if _, exists := p.uploadKey[req.upload]; !exists && activeCount >= maxTrackedUploadsPerApp {
			return 0, refuse(http.StatusTooManyRequests, "TooManyUploads", "Too many concurrent multipart uploads for this app.")
		}
		if thisUpload+req.size > app.Limits.MaxObjectBytes {
			return 0, refuse(http.StatusBadRequest, "EntityTooLarge", "The object exceeds the app's maximum object size.")
		}
		existing = 0
	} else {
		allUploads, _, _ = p.appUploadStatsLocked(app.AppID, "", 0)
	}
	if app.Limits.StoredBytesQuota > 0 {
		if p.inFlight == nil {
			p.inFlight = map[string]int64{}
		}
		projected := stored - existing + allUploads + p.inFlight[app.AppID] + req.size
		if projected > app.Limits.StoredBytesQuota {
			return 0, refuse(http.StatusForbidden, "QuotaExceeded", "The app's stored-bytes quota is used up.")
		}
		p.inFlight[app.AppID] += req.size
		return req.size, nil
	}
	return 0, nil
}

// admitCompleteUpload enforces ownership, object size, and stored-bytes quota
// when finalizing a multipart upload.
func (p *Proxy) admitCompleteUpload(ctx context.Context, app App, req *s3Request) *s3Error {
	var stored, existing int64
	if app.Limits.StoredBytesQuota > 0 {
		var err error
		stored, existing, err = p.storedBytes(ctx, app, req.key)
		if err != nil {
			p.logf("host services: %s: inventory: %v", app.AppID, err)
			return refuse(http.StatusServiceUnavailable, "ServiceUnavailable", "Stored bytes are temporarily unknown.")
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneExpiredUploadsLocked(p.now())
	owner, ok := p.uploadKey[req.upload]
	if !ok {
		return refuse(http.StatusNotFound, "NoSuchUpload", "The multipart upload is unknown or expired.")
	}
	if owner != app.AppID {
		return accessDenied("unknown upload")
	}
	allUploads, thisUpload, _ := p.appUploadStatsLocked(app.AppID, req.upload, -1)
	if thisUpload > app.Limits.MaxObjectBytes {
		return refuse(http.StatusBadRequest, "EntityTooLarge", "The object exceeds the app's maximum object size.")
	}
	if app.Limits.StoredBytesQuota > 0 {
		projected := stored - existing + allUploads + p.inFlight[app.AppID]
		if projected > app.Limits.StoredBytesQuota {
			return refuse(http.StatusForbidden, "QuotaExceeded", "The app's stored-bytes quota is used up.")
		}
	}
	return nil
}

// createResult is the part of CreateMultipartUpload's answer the proxy reads.
type createResult struct {
	UploadID string `xml:"UploadId"`
}

// afterResponse keeps the inventory and multipart bookkeeping current.
func (p *Proxy) afterResponse(app App, req *s3Request, status int, deleted []string) {
	if status/100 != 2 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	inv := p.stored[app.AppID]
	switch req.op {
	case OpPutObject:
		if inv != nil {
			inv.put(req.key, req.size)
		}
	case OpUploadPart:
		if p.uploads == nil {
			p.uploads = map[string]map[int]int64{}
			p.uploadKey = map[string]string{}
			p.uploadUpdated = map[string]time.Time{}
		}
		if p.uploads[req.upload] == nil {
			p.uploads[req.upload] = map[int]int64{}
		}
		p.uploads[req.upload][req.part] = req.size
		p.uploadKey[req.upload] = app.AppID
		p.uploadUpdated[req.upload] = p.now()
	case OpCompleteUpload, OpAbortUpload:
		var total int64
		for _, n := range p.uploads[req.upload] {
			total += n
		}
		delete(p.uploads, req.upload)
		delete(p.uploadKey, req.upload)
		delete(p.uploadUpdated, req.upload)
		if inv != nil {
			if req.op == OpCompleteUpload {
				inv.put(req.key, total)
			}
			inv.dirty = true
		}
	case OpDeleteObject:
		if inv != nil {
			inv.remove(req.key)
		}
	case OpDeleteObjects:
		if inv != nil {
			for _, k := range deleted {
				inv.remove(k)
			}
			inv.dirty = true
		}
	}
}

// inventory is the app's stored objects, listed from S3 and kept current by
// the proxy's own writes. It is listed again every 15 minutes, and a minute
// after an operation whose effect the proxy cannot know exactly.
type inventory struct {
	objects  map[string]int64
	total    int64
	listedAt time.Time
	dirty    bool
}

const (
	inventoryTTL      = 15 * time.Minute
	inventoryDirtyTTL = time.Minute
)

func (i *inventory) put(key string, size int64) {
	i.total += size - i.objects[key]
	i.objects[key] = size
}

func (i *inventory) remove(key string) {
	i.total -= i.objects[key]
	delete(i.objects, key)
}

func (p *Proxy) inventoryLocked(appID string) *inventory {
	if p.stored == nil {
		p.stored = map[string]*inventory{}
	}
	return p.stored[appID]
}

// storedBytes returns the app's stored total and the current size of key,
// listing the prefix first when the inventory is missing or due. Concurrent
// callers for the same app coalesce onto a single ListObjectsV2 scan.
func (p *Proxy) storedBytes(ctx context.Context, app App, key string) (total, existing int64, err error) {
	for {
		p.mu.Lock()
		inv := p.inventoryLocked(app.AppID)
		now := p.now()
		due := inv == nil || now.Sub(inv.listedAt) >= inventoryTTL || (inv.dirty && now.Sub(inv.listedAt) >= inventoryDirtyTTL)
		if !due {
			total, existing = inv.total, inv.objects[key]
			p.mu.Unlock()
			return total, existing, nil
		}
		if wait, busy := p.listing[app.AppID]; busy {
			p.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return 0, 0, ctx.Err()
			}
		}
		if p.listing == nil {
			p.listing = map[string]chan struct{}{}
		}
		done := make(chan struct{})
		p.listing[app.AppID] = done
		p.mu.Unlock()

		listed, listErr := p.list(ctx, app)
		p.mu.Lock()
		delete(p.listing, app.AppID)
		close(done)
		switch {
		case listErr == nil:
			listed.listedAt = now
			p.stored[app.AppID] = listed
		case p.stored[app.AppID] == nil:
			p.mu.Unlock()
			return 0, 0, listErr
		}
		inv = p.stored[app.AppID]
		total, existing = inv.total, inv.objects[key]
		p.mu.Unlock()
		return total, existing, nil
	}
}

type listResult struct {
	Contents []struct {
		Key  string `xml:"Key"`
		Size int64  `xml:"Size"`
	} `xml:"Contents"`
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
}

func stsErrorCode(err error) string {
	code := "CredentialsFailed"
	if err == nil {
		return code
	}
	if msg := err.Error(); strings.Contains(msg, ": ") {
		parts := strings.Split(msg, ": ")
		if tok := sanitizeErrorToken(parts[len(parts)-1], 48); tok != "" {
			code = tok
		}
	}
	return code
}

// list reads every object under the app's prefix with the app's own session.
func (p *Proxy) list(ctx context.Context, app App) (*inventory, error) {
	usage := p.Usage.deployment(app.AppID, app.DeploymentID)
	inv := &inventory{objects: map[string]int64{}}
	token := ""
	for page := 0; page < 10000; page++ {
		creds, err := p.Creds.Credentials(ctx, app.AppID)
		if err != nil {
			usage.stsError(stsErrorCode(err))
			return nil, err
		}
		q := [][2]string{{"list-type", "2"}, {"prefix", app.AppID + "/"}}
		if token != "" {
			q = append(q, [2]string{"continuation-token", token})
		}
		in, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://local/", nil)
		out, err := p.Upstream.build(ctx, in, &s3Request{op: OpListObjectsV2, query: q}, &payload{hash: emptySHA256, length: 0}, app.Bucket, app.Region, creds, p.now())
		if err != nil {
			return nil, err
		}
		resp, err := p.upstreamClient().Do(out)
		if err != nil {
			if ctx.Err() == nil {
				usage.upstreamTransport(OpListObjectsV2)
			}
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			errCode := parseS3ErrorCode(body)
			if isAnomalousUpstreamStatus(resp.StatusCode, errCode) {
				usage.upstreamError(resp.StatusCode, OpListObjectsV2, errCode)
			}
			return nil, errors.New("list answered " + strconv.Itoa(resp.StatusCode))
		}
		var res listResult
		if err := xml.Unmarshal(body, &res); err != nil {
			return nil, err
		}
		for _, c := range res.Contents {
			inv.put(c.Key, c.Size)
		}
		if !res.IsTruncated || res.NextContinuationToken == "" {
			return inv, nil
		}
		token = res.NextContinuationToken
	}
	return nil, errors.New("listing too long")
}
