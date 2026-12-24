package awsx

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// PresignedFakeBackupStore wraps a local BackupStore with a loopback HTTP
// server that issues and verifies HMAC-signed presigned PUT and GET URLs.
// Used in unit tests and `--fake-aws` end-to-end runs.
type PresignedFakeBackupStore struct {
	BackupStore
	server *http.Server
	base   string
	secret []byte
}

// StartPresignedFakeBackupStore starts a loopback presign HTTP server wrapping store.
func StartPresignedFakeBackupStore(store BackupStore) (*PresignedFakeBackupStore, error) {
	if store == nil {
		return nil, ErrInvalid
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	f := &PresignedFakeBackupStore{
		BackupStore: store,
		base:        "http://" + ln.Addr().String(),
		secret:      secret,
	}
	f.server = &http.Server{Handler: http.HandlerFunc(f.serveHTTP), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = f.server.Serve(ln) }()
	return f, nil
}

// Close shuts down the loopback presign server.
func (f *PresignedFakeBackupStore) Close() error {
	if f == nil || f.server == nil {
		return nil
	}
	return f.server.Close()
}

func (f *PresignedFakeBackupStore) sign(method, key string, exp, size int64, sha, filename string) string {
	m := hmac.New(sha256.New, f.secret)
	fmt.Fprintf(m, "%s\n%s\n%d\n%d\n%s\n%s", method, key, exp, size, sha, filename)
	return hex.EncodeToString(m.Sum(nil))
}

func (f *PresignedFakeBackupStore) PresignBackupPut(_ context.Context, key string, size int64, sha256hex string, ttl time.Duration) (PresignedRequest, error) {
	if !backupKeyPattern.MatchString(key) || size < 1 || !ValidSHA256(sha256hex) || ttl <= 0 || ttl > time.Hour {
		return PresignedRequest{}, ErrInvalid
	}
	exp := time.Now().Add(ttl).Unix()
	raw, _ := hex.DecodeString(sha256hex)
	b64 := base64.StdEncoding.EncodeToString(raw)
	q := url.Values{}
	q.Set("exp", strconv.FormatInt(exp, 10))
	q.Set("size", strconv.FormatInt(size, 10))
	q.Set("sha256", sha256hex)
	q.Set("sig", f.sign(http.MethodPut, key, exp, size, sha256hex, ""))
	return PresignedRequest{
		URL:    f.base + "/" + key + "?" + q.Encode(),
		Method: http.MethodPut,
		Headers: map[string]string{
			"Content-Type":          "application/zip",
			"If-None-Match":         "*",
			"x-amz-checksum-sha256": b64,
		},
	}, nil
}

func (f *PresignedFakeBackupStore) PresignBackupGet(_ context.Context, key string, filename string, ttl time.Duration) (PresignedRequest, error) {
	if !backupKeyPattern.MatchString(key) || ttl <= 0 || ttl > time.Hour {
		return PresignedRequest{}, ErrInvalid
	}
	exp := time.Now().Add(ttl).Unix()
	if filename != "" {
		filename = sanitizeFilename(filename)
	}
	q := url.Values{}
	q.Set("exp", strconv.FormatInt(exp, 10))
	if filename != "" {
		q.Set("filename", filename)
	}
	q.Set("sig", f.sign(http.MethodGet, key, exp, 0, "", filename))
	return PresignedRequest{
		URL:    f.base + "/" + key + "?" + q.Encode(),
		Method: http.MethodGet,
	}, nil
}

func (f *PresignedFakeBackupStore) serveHTTP(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/")
	if !backupKeyPattern.MatchString(key) {
		http.Error(w, "invalid key", http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	exp, err := strconv.ParseInt(q.Get("exp"), 10, 64)
	if err != nil || time.Now().Unix() > exp {
		http.Error(w, "expired", http.StatusForbidden)
		return
	}
	sig := q.Get("sig")
	switch r.Method {
	case http.MethodPut:
		size, err := strconv.ParseInt(q.Get("size"), 10, 64)
		sha := q.Get("sha256")
		if err != nil || size < 1 || !ValidSHA256(sha) || !hmac.Equal([]byte(sig), []byte(f.sign(http.MethodPut, key, exp, size, sha, ""))) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Header.Get("If-None-Match") != "*" {
			http.Error(w, "missing precondition", http.StatusBadRequest)
			return
		}
		raw, _ := hex.DecodeString(sha)
		if r.Header.Get("x-amz-checksum-sha256") != base64.StdEncoding.EncodeToString(raw) {
			http.Error(w, "checksum header mismatch", http.StatusBadRequest)
			return
		}
		tmp, err := os.CreateTemp("", "fake-presign-*")
		if err != nil {
			http.Error(w, "temp failed", http.StatusInternalServerError)
			return
		}
		defer tmp.Close()
		_ = os.Remove(tmp.Name())
		n, err := io.Copy(tmp, io.LimitReader(r.Body, size+1))
		if err != nil || n != size {
			http.Error(w, "size mismatch", http.StatusBadRequest)
			return
		}
		created, err := f.BackupStore.PutIfAbsent(r.Context(), key, tmp, size, sha)
		if errors.Is(err, ErrDigestMismatch) {
			http.Error(w, "digest mismatch", http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "store failed", http.StatusInternalServerError)
			return
		}
		if !created {
			http.Error(w, "already exists", http.StatusPreconditionFailed)
			return
		}
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		filename := q.Get("filename")
		if !hmac.Equal([]byte(sig), []byte(f.sign(http.MethodGet, key, exp, 0, "", filename))) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		rc, info, err := f.BackupStore.Get(r.Context(), key)
		if errors.Is(err, ErrNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, "read failed", http.StatusInternalServerError)
			return
		}
		defer rc.Close()
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size, 10))
		if filename != "" {
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, sanitizeFilename(filename)))
		}
		_, _ = io.Copy(w, rc)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// PresignedFakeReleaseStore wraps a BlobStore with a loopback HTTP server that
// issues and verifies HMAC-signed presigned PUT URLs for releases/staging/<id>.
// Used in unit tests to verify direct S3 release uploads end-to-end.
type PresignedFakeReleaseStore struct {
	MultipartReleaseStore
	StagingPurger
	server *http.Server
	base   string
	secret []byte
}

// StartPresignedFakeReleaseStore starts a loopback presign server for release staging uploads.
func StartPresignedFakeReleaseStore(store MultipartReleaseStore) (*PresignedFakeReleaseStore, error) {
	if store == nil {
		return nil, ErrInvalid
	}
	purger, ok := store.(StagingPurger)
	if !ok {
		return nil, ErrInvalid
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	f := &PresignedFakeReleaseStore{
		MultipartReleaseStore: store,
		StagingPurger:         purger,
		base:                  "http://" + ln.Addr().String(),
		secret:                secret,
	}
	f.server = &http.Server{Handler: http.HandlerFunc(f.serveHTTP), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = f.server.Serve(ln) }()
	return f, nil
}

// Close shuts down the loopback presign server.
func (f *PresignedFakeReleaseStore) Close() error {
	if f == nil || f.server == nil {
		return nil
	}
	return f.server.Close()
}

func (f *PresignedFakeReleaseStore) sign(key string, exp, size int64, sha string) string {
	m := hmac.New(sha256.New, f.secret)
	fmt.Fprintf(m, "PUT\n%s\n%d\n%d\n%s", key, exp, size, sha)
	return hex.EncodeToString(m.Sum(nil))
}

func (f *PresignedFakeReleaseStore) PresignReleasePut(_ context.Context, key string, size int64, sha256hex string, ttl time.Duration) (PresignedRequest, error) {
	if !releaseStagingKeyPattern.MatchString(key) || size < 0 || ttl <= 0 || ttl > time.Hour {
		return PresignedRequest{}, ErrInvalid
	}
	if sha256hex != "" && !ValidSHA256(sha256hex) {
		return PresignedRequest{}, ErrInvalid
	}
	exp := time.Now().Add(ttl).Unix()
	q := url.Values{}
	q.Set("exp", strconv.FormatInt(exp, 10))
	if size > 0 {
		q.Set("size", strconv.FormatInt(size, 10))
	}
	if sha256hex != "" {
		q.Set("sha256", sha256hex)
	}
	q.Set("sig", f.sign(key, exp, size, sha256hex))
	headers := map[string]string{
		"Content-Type":  "application/octet-stream",
		"If-None-Match": "*",
	}
	if sha256hex != "" {
		raw, _ := hex.DecodeString(sha256hex)
		headers["X-Amz-Checksum-Sha256"] = base64.StdEncoding.EncodeToString(raw)
	}
	return PresignedRequest{
		URL:     f.base + "/" + key + "?" + q.Encode(),
		Method:  http.MethodPut,
		Headers: headers,
	}, nil
}

func (f *PresignedFakeReleaseStore) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/")
	if !releaseStagingKeyPattern.MatchString(key) {
		http.Error(w, "invalid key", http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	exp, err := strconv.ParseInt(q.Get("exp"), 10, 64)
	if err != nil || time.Now().Unix() > exp {
		http.Error(w, "expired", http.StatusForbidden)
		return
	}
	var size int64
	if rawSize := q.Get("size"); rawSize != "" {
		size, err = strconv.ParseInt(rawSize, 10, 64)
		if err != nil || size < 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	}
	sha := q.Get("sha256")
	if sha != "" && !ValidSHA256(sha) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	sig := q.Get("sig")
	if !hmac.Equal([]byte(sig), []byte(f.sign(key, exp, size, sha))) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if r.Header.Get("If-None-Match") != "*" {
		http.Error(w, "missing precondition", http.StatusBadRequest)
		return
	}
	if sha != "" {
		raw, _ := hex.DecodeString(sha)
		if r.Header.Get("X-Amz-Checksum-Sha256") != base64.StdEncoding.EncodeToString(raw) {
			http.Error(w, "checksum header mismatch", http.StatusBadRequest)
			return
		}
	}
	tmp, err := os.CreateTemp("", "fake-release-presign-*")
	if err != nil {
		http.Error(w, "temp failed", http.StatusInternalServerError)
		return
	}
	defer tmp.Close()
	_ = os.Remove(tmp.Name())
	h := sha256.New()
	var n int64
	if size > 0 {
		n, err = io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r.Body, size+1))
		if err != nil || n != size {
			http.Error(w, "size mismatch", http.StatusBadRequest)
			return
		}
	} else {
		n, err = io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r.Body, (512<<20)+1))
		if err != nil || n < 1 || n > (512<<20) {
			http.Error(w, "invalid size", http.StatusBadRequest)
			return
		}
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if sha != "" && digest != sha {
		http.Error(w, "digest mismatch", http.StatusBadRequest)
		return
	}
	created, err := f.MultipartReleaseStore.PutIfAbsent(r.Context(), key, tmp, n, digest)
	if err != nil {
		http.Error(w, "store failed", http.StatusInternalServerError)
		return
	}
	if !created {
		http.Error(w, "already exists", http.StatusPreconditionFailed)
		return
	}
	w.WriteHeader(http.StatusOK)
}
