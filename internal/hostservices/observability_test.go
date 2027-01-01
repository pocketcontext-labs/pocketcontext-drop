package hostservices

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type failingCreds struct{ err error }

func (f failingCreds) Credentials(context.Context, string) (aws.Credentials, error) {
	return aws.Credentials{}, f.err
}

func TestProxyTracksAnomalousUpstreamErrorsAndIgnoresExpected404And412(t *testing.T) {
	var logMu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		logs = append(logs, format)
	}

	var gotUA string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		switch {
		case strings.HasSuffix(r.URL.Path, "/missing"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchKey</Code><Message>not found</Message></Error>`))
		case strings.HasSuffix(r.URL.Path, "/exists"):
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = w.Write([]byte(`<Error><Code>PreconditionFailed</Code><Message>exists</Message></Error>`))
		case strings.HasSuffix(r.URL.Path, "/baddigest"):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`<Error><Code>BadDigest</Code><Message>secret-key-should-not-be-stored</Message></Error>`))
		case strings.HasSuffix(r.URL.Path, "/slowdown"):
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`<Error><Code>SlowDown</Code><Message>retry</Message></Error>`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer upstream.Close()

	usagePath := filepath.Join(t.TempDir(), "usage.json")
	usage, err := OpenUsage(usagePath)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &Proxy{
		Upstream: Upstream{Endpoint: upstream.URL},
		Creds:    testCreds{},
		Usage:    usage,
		Logf:     logf,
	}
	app := App{
		AppID:        testApp,
		DeploymentID: testDep,
		Bucket:       testBucket,
		Region:       "eu-north-1",
		GrantID:      "0123456789abcdef0123456789abcdef",
	}

	do := func(method, target string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1"+target, nil)
		rec := httptest.NewRecorder()
		proxy.ServeApp(rec, r, app)
		return rec
	}

	// Expected 404 and 412 must NOT increment anomalous upstream error counters.
	if rec := do("GET", "/"+testBucket+"/"+testApp+"/missing"); rec.Code != 404 || !strings.Contains(rec.Body.String(), "NoSuchKey") {
		t.Fatalf("expected raw 404 forwarded, got %d %q", rec.Code, rec.Body.String())
	}
	if gotUA != "drop-grant-s3/0123456789abcdef0123456789abcdef" {
		t.Fatalf("expected grant user-agent, got %q", gotUA)
	}
	if rec := do("PUT", "/"+testBucket+"/"+testApp+"/exists"); rec.Code != 412 {
		t.Fatalf("expected 412 forwarded, got %d", rec.Code)
	}
	snap, _ := usage.Snapshot(testDep)
	if snap.Counters.Upstream4xx != 0 || snap.Counters.Upstream5xx != 0 {
		t.Fatalf("expected 0 anomalous errors for 404/412, got %+v", snap.Counters)
	}

	// Anomalous 400 BadDigest must be counted AND raw XML still forwarded intact.
	rec := do("PUT", "/"+testBucket+"/"+testApp+"/baddigest")
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "BadDigest") {
		t.Fatalf("expected 400 BadDigest forwarded, got %d %q", rec.Code, rec.Body.String())
	}
	snap, _ = usage.Snapshot(testDep)
	if snap.Counters.Upstream4xx != 1 || snap.Counters.LastUpstreamError != "PutObject:400:BadDigest" {
		t.Fatalf("unexpected 4xx counters: %+v", snap.Counters)
	}
	if strings.Contains(snap.Counters.LastUpstreamError, "secret-key") {
		t.Fatalf("error message leaked into LastUpstreamError: %q", snap.Counters.LastUpstreamError)
	}

	// Anomalous 503 SlowDown.
	rec = do("GET", "/"+testBucket+"/"+testApp+"/slowdown")
	if rec.Code != 503 {
		t.Fatalf("expected 503, got %d", rec.Code)
	}
	snap, _ = usage.Snapshot(testDep)
	if snap.Counters.Upstream5xx != 1 || snap.Counters.LastUpstreamError != "GetObject:503:SlowDown" {
		t.Fatalf("unexpected 5xx counters: %+v", snap.Counters)
	}

	// STS credential failure.
	proxy.Creds = failingCreds{err: errors.New("STS refused the app's web identity: AccessDenied")}
	rec = do("GET", "/"+testBucket+"/"+testApp+"/ok")
	if rec.Code != 503 {
		t.Fatalf("expected 503 on STS error, got %d", rec.Code)
	}
	snap, _ = usage.Snapshot(testDep)
	if snap.Counters.STSErrors != 1 || snap.Counters.LastUpstreamError != "STS:AccessDenied" {
		t.Fatalf("unexpected STS counters: %+v", snap.Counters)
	}

	// Node-level SMTP + wake counters flush & reload cleanly.
	usage.RecordMail("accepted", "")
	usage.RecordMail("temporarily_unavailable", "auth")
	usage.RecordMail("throttled", "rate_limit")
	usage.RecordWakeRingFailure()
	if err := usage.Flush(time.Now()); err != nil {
		t.Fatal(err)
	}
	reloaded, err := ReadUsageFile(usagePath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.NodeSeq != 1 || reloaded.Node == nil || reloaded.Node.MailAccepted != 1 || reloaded.Node.MailFailed != 1 ||
		reloaded.Node.MailThrottled != 1 || reloaded.Node.LastMailError != "auth" || reloaded.Node.WakeRingFailed != 1 {
		t.Fatalf("unexpected reloaded node counters: seq=%d node=%+v", reloaded.NodeSeq, reloaded.Node)
	}
}

func TestStrictS3ContractAllAllowedOperationsAWSSDKv2(t *testing.T) {
	var mu sync.Mutex
	objects := map[string][]byte{}
	uploads := map[string]map[int][]byte{}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if bucket != testBucket {
			writeError(w, refuse(http.StatusNotFound, "NoSuchBucket", "bad bucket"))
			return
		}
		q := r.URL.Query()
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			// Verify strict S3 checksum headers on every write/delete-batch request.
			requireIntegrity := r.Method == http.MethodPost && q.Has("delete")
			if e := verifyStrictS3Digests(r, body, requireIntegrity); e != nil {
				writeError(w, e)
				return
			}
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && key == "" && q.Get("list-type") == "2":
			type item struct {
				Key  string `xml:"Key"`
				Size int    `xml:"Size"`
			}
			res := struct {
				XMLName  xml.Name `xml:"ListBucketResult"`
				Contents []item   `xml:"Contents"`
			}{}
			for k, v := range objects {
				if strings.HasPrefix(k, q.Get("prefix")) {
					res.Contents = append(res.Contents, item{Key: k, Size: len(v)})
				}
			}
			w.Header().Set("Content-Type", "application/xml")
			_ = xml.NewEncoder(w).Encode(res)
		case r.Method == http.MethodPost && key == "" && q.Has("delete"):
			var d struct {
				Objects []struct {
					Key string `xml:"Key"`
				} `xml:"Object"`
			}
			if err := xml.Unmarshal(body, &d); err != nil {
				writeError(w, refuse(http.StatusBadRequest, "MalformedXML", "bad xml"))
				return
			}
			for _, o := range d.Objects {
				delete(objects, o.Key)
			}
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></DeleteResult>`))
		case r.Method == http.MethodPost && q.Has("uploads"):
			uid := "upload-1"
			uploads[uid] = map[int][]byte{}
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<InitiateMultipartUploadResult><UploadId>` + uid + `</UploadId></InitiateMultipartUploadResult>`))
		case r.Method == http.MethodPut && q.Get("uploadId") != "":
			uid := q.Get("uploadId")
			if uploads[uid] == nil {
				writeError(w, refuse(http.StatusNotFound, "NoSuchUpload", "missing"))
				return
			}
			uploads[uid][1] = body
			w.Header().Set("ETag", `"part-etag-1"`)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && q.Get("uploadId") != "":
			uid := q.Get("uploadId")
			objects[key] = uploads[uid][1]
			delete(uploads, uid)
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<CompleteMultipartUploadResult><ETag>"final-etag"</ETag></CompleteMultipartUploadResult>`))
		case r.Method == http.MethodDelete && q.Get("uploadId") != "":
			delete(uploads, q.Get("uploadId"))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPut:
			objects[key] = body
			w.Header().Set("ETag", `"etag-1"`)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet || r.Method == http.MethodHead:
			b, ok := objects[key]
			if !ok {
				writeError(w, refuse(http.StatusNotFound, "NoSuchKey", "missing"))
				return
			}
			w.Header().Set("Content-Length", "5")
			if r.Method == http.MethodGet {
				_, _ = w.Write(b)
			}
		case r.Method == http.MethodDelete:
			delete(objects, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotImplemented)
		}
	}))
	defer upstream.Close()

	usage, err := OpenUsage("")
	if err != nil {
		t.Fatal(err)
	}
	proxy := &Proxy{Upstream: Upstream{Endpoint: upstream.URL}, Creds: testCreds{}, Usage: usage}
	app := App{AppID: testApp, DeploymentID: testDep, Bucket: testBucket, Region: "eu-north-1"}
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeApp(w, r, app)
	}))
	defer proxySrv.Close()

	for _, mode := range []string{"default", "when_required"} {
		t.Run(mode, func(t *testing.T) {
			client := s3.NewFromConfig(aws.Config{
				Region:           "eu-north-1",
				Credentials:      credentials.NewStaticCredentialsProvider("dummy", "dummy", ""),
				RetryMaxAttempts: 1,
			}, func(o *s3.Options) {
				o.BaseEndpoint = aws.String(proxySrv.URL)
				o.UsePathStyle = true
				if mode == "when_required" {
					o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
					o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
				}
			})
			ctx := context.Background()
			k1 := testApp + "/k1-" + mode
			k2 := testApp + "/k2-" + mode
			kmp := testApp + "/mp-" + mode
			if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(testBucket), Key: &k1, Body: bytes.NewReader([]byte("hello"))}); err != nil {
				t.Fatalf("PutObject k1: %v", err)
			}
			if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(testBucket), Key: &k2, Body: bytes.NewReader([]byte("world"))}); err != nil {
				t.Fatalf("PutObject k2: %v", err)
			}
			if _, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(testBucket), Key: &k1}); err != nil {
				t.Fatalf("HeadObject: %v", err)
			}
			got, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(testBucket), Key: &k1})
			if err != nil {
				t.Fatalf("GetObject: %v", err)
			}
			b, _ := io.ReadAll(got.Body)
			got.Body.Close()
			if string(b) != "hello" {
				t.Fatalf("GetObject body=%q", b)
			}
			if _, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(testBucket), Prefix: aws.String(testApp + "/")}); err != nil {
				t.Fatalf("ListObjectsV2: %v", err)
			}
			if _, err := client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
				Bucket: aws.String(testBucket),
				Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: &k1}, {Key: &k2}}},
			}); err != nil {
				t.Fatalf("DeleteObjects: %v", err)
			}
			if _, err := client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(testBucket), Key: &k1}); err != nil {
				t.Fatalf("DeleteObject: %v", err)
			}
			// Multipart create -> part -> complete
			cm, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(testBucket), Key: &kmp})
			if err != nil {
				t.Fatalf("CreateMultipartUpload: %v", err)
			}
			up, err := client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String(testBucket), Key: &kmp, UploadId: cm.UploadId, PartNumber: aws.Int32(1), Body: bytes.NewReader([]byte("parts"))})
			if err != nil {
				t.Fatalf("UploadPart: %v", err)
			}
			if _, err := client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
				Bucket: aws.String(testBucket), Key: &kmp, UploadId: cm.UploadId,
				MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{{ETag: up.ETag, PartNumber: aws.Int32(1)}}},
			}); err != nil {
				t.Fatalf("CompleteMultipartUpload: %v", err)
			}
			// Multipart abort
			cm2, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(testBucket), Key: &kmp})
			if err != nil {
				t.Fatalf("CreateMultipartUpload 2: %v", err)
			}
			if _, err := client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: aws.String(testBucket), Key: &kmp, UploadId: cm2.UploadId}); err != nil {
				t.Fatalf("AbortMultipartUpload: %v", err)
			}
		})
	}
	snap, _ := usage.Snapshot(testDep)
	if snap.Counters.Upstream4xx != 0 || snap.Counters.Upstream5xx != 0 || snap.Counters.UpstreamTransport != 0 {
		t.Fatalf("expected zero upstream errors across full contract matrix, got %+v", snap.Counters)
	}
}

func TestServerConnectionLimitReturns503AndLogs(t *testing.T) {
	if DefaultMaxPerApp != 256 || DefaultMaxConns != 2048 {
		t.Fatalf("unexpected default connection caps: perApp=%d total=%d", DefaultMaxPerApp, DefaultMaxConns)
	}
	sock := filepath.Join(t.TempDir(), "hs.sock")
	var logMu sync.Mutex
	var logs []string
	srv := &Server{
		Socket:     sock,
		MaxPerApp:  2,
		MaxConns:   8,
		peerFilter: func(*net.UnixConn) error { return nil },
		Lookup: func(appID, depID string) (App, bool) {
			return App{AppID: appID, DeploymentID: depID, Bucket: testBucket, Region: "eu-north-1"}, true
		},
		Proxy: &Proxy{Upstream: Upstream{Endpoint: "http://127.0.0.1:1"}, Creds: testCreds{}},
		Logf: func(format string, args ...any) {
			logMu.Lock()
			defer logMu.Unlock()
			logs = append(logs, fmt.Sprintf(format, args...))
		},
	}
	ln, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	defer func() {
		cancel()
		<-done
	}()

	connect := func() net.Conn {
		c, err := net.Dial("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(c, "CONNECT %s %s\n", testApp, testDep); err != nil {
			t.Fatal(err)
		}
		return c
	}
	c1 := connect()
	defer c1.Close()
	c2 := connect()
	defer c2.Close()

	// Wait until both handshakes acquire slots.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		n := srv.active[testApp]
		srv.mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	overflow := connect()
	defer overflow.Close()
	_ = overflow.SetReadDeadline(time.Now().Add(2 * time.Second))
	reply, err := io.ReadAll(overflow)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(reply), "HTTP/1.1 503 Service Unavailable\r\n") {
		t.Fatalf("expected 503 refusal, got %q", string(reply))
	}

	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joined, "connection limit reached") {
		t.Fatalf("expected connection limit log, got %q", joined)
	}
}

func TestProxyListInventoryFailuresIncrementObservabilityCounters(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`<Error><Code>SlowDown</Code><Message>busy</Message></Error>`))
	}))
	defer upstream.Close()

	usage, err := OpenUsage(filepath.Join(t.TempDir(), "usage.json"))
	if err != nil {
		t.Fatal(err)
	}
	proxy := &Proxy{
		Upstream: Upstream{Endpoint: upstream.URL},
		Creds:    testCreds{},
		Usage:    usage,
	}
	app := App{
		AppID:        testApp,
		DeploymentID: testDep,
		Bucket:       testBucket,
		Region:       "eu-north-1",
		Limits:       Limits{StoredBytesQuota: 10 << 20},
	}

	put := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("PUT", "http://127.0.0.1/"+testBucket+"/"+testApp+"/a.ltx", bytes.NewReader([]byte("x")))
		r.ContentLength = 1
		rec := httptest.NewRecorder()
		proxy.ServeApp(rec, r, app)
		return rec
	}

	if rec := put(); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on list failure, got %d", rec.Code)
	}
	snap, _ := usage.Snapshot(testDep)
	if snap.Counters.Upstream5xx != 1 || snap.Counters.LastUpstreamError != "ListObjectsV2:503:SlowDown" {
		t.Fatalf("expected list 503 tracked, got %+v", snap.Counters)
	}

	proxy.Creds = failingCreds{err: errors.New("STS failed: ExpiredToken")}
	if rec := put(); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on list STS failure, got %d", rec.Code)
	}
	snap, _ = usage.Snapshot(testDep)
	if snap.Counters.STSErrors != 1 || snap.Counters.LastUpstreamError != "STS:ExpiredToken" {
		t.Fatalf("expected list STS error tracked, got %+v", snap.Counters)
	}
}

func TestProxyRetriesSmallPutObjectOnStaleConnectionEOF(t *testing.T) {
	payload := []byte("litestream-ltx-frame-payload-0123456789")

	t.Run("recovers_after_eof_with_zero_transport_errors", func(t *testing.T) {
		var mu sync.Mutex
		attempts := 0
		var gotBody []byte

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			attempts++
			n := attempts
			mu.Unlock()
			if n == 1 {
				// Simulate AWS S3 abruptly closing an idle keep-alive socket after
				// receiving PUT headers, returning a raw EOF to Go's http.Client.
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
						return
					}
				}
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read upstream body: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			mu.Lock()
			gotBody = body
			mu.Unlock()
			w.Header().Set("ETag", `"retried-etag"`)
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		usage, err := OpenUsage("")
		if err != nil {
			t.Fatal(err)
		}
		proxy := &Proxy{Upstream: Upstream{Endpoint: upstream.URL}, Creds: testCreds{}, Usage: usage}
		app := App{AppID: testApp, DeploymentID: testDep, Bucket: testBucket, Region: "eu-north-1"}

		req := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/"+testBucket+"/"+testApp+"/00000041.ltx", bytes.NewReader(payload))
		req.ContentLength = int64(len(payload))
		rec := httptest.NewRecorder()
		proxy.ServeApp(rec, req, app)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 after transparent retry, got %d body=%s", rec.Code, rec.Body.String())
		}
		mu.Lock()
		gotAttempts := attempts
		bodyCopy := append([]byte(nil), gotBody...)
		mu.Unlock()
		if gotAttempts != 2 {
			t.Fatalf("expected 2 upstream attempts, got %d", gotAttempts)
		}
		if !bytes.Equal(bodyCopy, payload) {
			t.Fatalf("upstream payload mismatch: got %q want %q", bodyCopy, payload)
		}
		snap, _ := usage.Snapshot(testDep)
		if snap.Counters.UpstreamTransport != 0 {
			t.Fatalf("expected 0 UpstreamTransport after successful retry, got %+v", snap.Counters)
		}
		if snap.Counters.WriteRequests != 1 || snap.Counters.BytesIn != int64(len(payload)) {
			t.Fatalf("expected exactly 1 write and %d bytesIn (no double counting), got %+v", len(payload), snap.Counters)
		}
	})

	t.Run("conditional_put_is_not_retried", func(t *testing.T) {
		var mu sync.Mutex
		attempts := 0
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			attempts++
			mu.Unlock()
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		usage, err := OpenUsage("")
		if err != nil {
			t.Fatal(err)
		}
		proxy := &Proxy{Upstream: Upstream{Endpoint: upstream.URL}, Creds: testCreds{}, Usage: usage}
		app := App{AppID: testApp, DeploymentID: testDep, Bucket: testBucket, Region: "eu-north-1"}

		req := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/"+testBucket+"/"+testApp+"/lock", bytes.NewReader(payload))
		req.ContentLength = int64(len(payload))
		req.Header.Set("If-None-Match", "*")
		rec := httptest.NewRecorder()
		proxy.ServeApp(rec, req, app)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 for conditional PutObject EOF, got %d", rec.Code)
		}
		mu.Lock()
		gotAttempts := attempts
		mu.Unlock()
		if gotAttempts != 1 {
			t.Fatalf("conditional PutObject must not be retried by proxy, got %d attempts", gotAttempts)
		}
		snap, _ := usage.Snapshot(testDep)
		if snap.Counters.UpstreamTransport != 1 || snap.Counters.LastUpstreamError != "PutObject:transport" {
			t.Fatalf("expected 1 PutObject:transport error, got %+v", snap.Counters)
		}
	})

	t.Run("exhausted_retries_record_single_transport_error", func(t *testing.T) {
		var mu sync.Mutex
		attempts := 0
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			attempts++
			mu.Unlock()
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
		}))
		defer upstream.Close()

		usage, err := OpenUsage("")
		if err != nil {
			t.Fatal(err)
		}
		proxy := &Proxy{Upstream: Upstream{Endpoint: upstream.URL}, Creds: testCreds{}, Usage: usage}
		app := App{AppID: testApp, DeploymentID: testDep, Bucket: testBucket, Region: "eu-north-1"}

		req := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/"+testBucket+"/"+testApp+"/00000042.ltx", bytes.NewReader(payload))
		req.ContentLength = int64(len(payload))
		rec := httptest.NewRecorder()
		proxy.ServeApp(rec, req, app)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 when all retries fail, got %d", rec.Code)
		}
		mu.Lock()
		gotAttempts := attempts
		mu.Unlock()
		if gotAttempts != 1+maxTransportRetries {
			t.Fatalf("expected %d attempts, got %d", 1+maxTransportRetries, gotAttempts)
		}
		snap, _ := usage.Snapshot(testDep)
		if snap.Counters.UpstreamTransport != 1 || snap.Counters.LastUpstreamError != "PutObject:transport" {
			t.Fatalf("expected 1 PutObject:transport after exhausted retries, got %+v", snap.Counters)
		}
	})

	t.Run("truncated_guest_body_returns_400_without_upstream_error", func(t *testing.T) {
		upstreamCalled := false
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upstreamCalled = true
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		usage, err := OpenUsage("")
		if err != nil {
			t.Fatal(err)
		}
		proxy := &Proxy{Upstream: Upstream{Endpoint: upstream.URL}, Creds: testCreds{}, Usage: usage}
		app := App{AppID: testApp, DeploymentID: testDep, Bucket: testBucket, Region: "eu-north-1"}

		req := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/"+testBucket+"/"+testApp+"/short.ltx", bytes.NewReader([]byte("short")))
		req.ContentLength = 64
		rec := httptest.NewRecorder()
		proxy.ServeApp(rec, req, app)

		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "<Code>IncompleteBody</Code>") {
			t.Fatalf("expected 400 IncompleteBody, got %d body=%s", rec.Code, rec.Body.String())
		}
		if upstreamCalled {
			t.Fatal("truncated guest PUT should not reach upstream")
		}
		snap, _ := usage.Snapshot(testDep)
		if snap.Counters.UpstreamTransport != 0 {
			t.Fatalf("expected 0 UpstreamTransport for truncated guest body, got %+v", snap.Counters)
		}
	})
}
