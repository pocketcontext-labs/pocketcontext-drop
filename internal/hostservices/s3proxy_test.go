package hostservices

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type testCreds struct{}

func (testCreds) Credentials(context.Context, string) (aws.Credentials, error) {
	return aws.Credentials{
		AccessKeyID:     "AKIAIOSFODNN7EXAMPLE",
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		SessionToken:    "test-session-token",
		Source:          "test",
	}, nil
}

type capturedRequest struct {
	method        string
	path          string
	rawQuery      string
	header        http.Header
	contentLength int64
	body          []byte
}

// verifyStrictS3Digests mimics AWS S3's integrity header checks. If any
// forwarded checksum header disagrees with the received body, it returns a
// 400 BadDigest error just like S3 does in production.
func verifyStrictS3Digests(r *http.Request, body []byte, requireIntegrity bool) *s3Error {
	if want := r.Header.Get("X-Amz-Content-Sha256"); want != "" && want != unsignedPayload && want != streamingUnsignedTrailer {
		sum := sha256.Sum256(body)
		if got := hex.EncodeToString(sum[:]); got != want {
			return refuse(http.StatusBadRequest, "XAmzContentSHA256Mismatch", "sha256 mismatch")
		}
	}
	hasIntegrity := false
	if want := r.Header.Get("Content-Md5"); want != "" {
		hasIntegrity = true
		sum := md5.Sum(body)
		if got := base64.StdEncoding.EncodeToString(sum[:]); got != want {
			return refuse(http.StatusBadRequest, "BadDigest", "The Content-MD5 you specified did not match what we received.")
		}
	}
	if want := r.Header.Get("X-Amz-Checksum-Crc32"); want != "" {
		hasIntegrity = true
		var buf [4]byte
		binary.BigEndian.PutUint32(buf[:], crc32.ChecksumIEEE(body))
		if got := base64.StdEncoding.EncodeToString(buf[:]); got != want {
			return refuse(http.StatusBadRequest, "BadDigest", "The CRC32 you specified did not match what we received.")
		}
	}
	if want := r.Header.Get("X-Amz-Checksum-Sha256"); want != "" {
		hasIntegrity = true
		sum := sha256.Sum256(body)
		if got := base64.StdEncoding.EncodeToString(sum[:]); got != want {
			return refuse(http.StatusBadRequest, "BadDigest", "The SHA256 you specified did not match what we received.")
		}
	}
	if requireIntegrity && !hasIntegrity {
		return refuse(http.StatusBadRequest, "InvalidRequest", "Missing required header for this request: Content-MD5 or x-amz-checksum-*")
	}
	return nil
}

func assertNoGuestChecksumHeaders(t *testing.T, h http.Header) {
	t.Helper()
	forbidden := []string{
		"X-Amz-Sdk-Checksum-Algorithm",
		"X-Amz-Checksum-Type",
		"X-Amz-Checksum-Mode",
		"X-Amz-Trailer",
		"X-Amz-Decoded-Content-Length",
		"Content-Encoding",
	}
	for _, name := range forbidden {
		if v := h.Get(name); v != "" {
			t.Errorf("unexpected header %s=%q forwarded upstream on rewritten body", name, v)
		}
	}
	for name, vals := range h {
		if strings.HasPrefix(strings.ToLower(name), "x-amz-checksum-") {
			t.Errorf("unexpected checksum header %s=%v forwarded upstream on rewritten body", name, vals)
		}
	}
}

func TestDeleteObjectsStripsGuestChecksumsAndRecomputesDigests(t *testing.T) {
	var mu sync.Mutex
	var got capturedRequest
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream body: %v", err)
		}
		mu.Lock()
		got = capturedRequest{
			method:        r.Method,
			path:          r.URL.Path,
			rawQuery:      r.URL.RawQuery,
			header:        r.Header.Clone(),
			contentLength: r.ContentLength,
			body:          body,
		}
		mu.Unlock()
		if e := verifyStrictS3Digests(r, body, true); e != nil {
			writeError(w, e)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Deleted><Key>`+testApp+`/ltx/0001.ltx</Key></Deleted><Deleted><Key>`+testApp+`/ltx/0002.ltx</Key></Deleted></DeleteResult>`)
	}))
	defer upstream.Close()

	proxy := &Proxy{
		Upstream: Upstream{Endpoint: upstream.URL},
		Creds:    testCreds{},
		Now:      func() time.Time { return time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC) },
	}
	app := App{AppID: testApp, DeploymentID: testDep, Bucket: testBucket, Region: "eu-north-1"}

	// Original XML mimics AWS SDK v2 output (XML declaration, xmlns, whitespace),
	// which differs byte-for-byte from the re-marshaled clean XML.
	origXML := `<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
		`<Delete xmlns="http://s3.amazonaws.com/doc/2006-03-01/">` +
		`  <Object><Key>` + testApp + `/ltx/0001.ltx</Key></Object>` +
		`  <Object><Key>` + testApp + `/ltx/0002.ltx</Key></Object>` +
		`</Delete>`
	origBytes := []byte(origXML)
	origMD5 := md5.Sum(origBytes)
	origSHA := sha256.Sum256(origBytes)
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc32.ChecksumIEEE(origBytes))

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9000/"+testBucket+"?delete=&x-id=DeleteObjects", bytes.NewReader(origBytes))
	req.Header.Set("Content-Type", "application/xml")
	req.Header.Set("Content-Md5", base64.StdEncoding.EncodeToString(origMD5[:]))
	req.Header.Set("X-Amz-Content-Sha256", hex.EncodeToString(origSHA[:]))
	req.Header.Set("X-Amz-Sdk-Checksum-Algorithm", "CRC32")
	req.Header.Set("X-Amz-Checksum-Crc32", base64.StdEncoding.EncodeToString(crcBuf[:]))
	req.Header.Set("X-Amz-Checksum-Sha256", base64.StdEncoding.EncodeToString(origSHA[:]))
	req.Header.Set("X-Amz-Checksum-Crc64nvme", "AAAAAAAAAAA=")
	req.Header.Set("X-Amz-Checksum-Type", "FULL_OBJECT")

	rec := httptest.NewRecorder()
	proxy.ServeApp(rec, req, app)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if bytes.Equal(got.body, origBytes) {
		t.Fatalf("expected proxy to rewrite DeleteObjects XML, got identical bytes %q", got.body)
	}
	assertNoGuestChecksumHeaders(t, got.header)

	wantMD5Sum := md5.Sum(got.body)
	wantMD5 := base64.StdEncoding.EncodeToString(wantMD5Sum[:])
	if gotMD5 := got.header.Get("Content-Md5"); gotMD5 != wantMD5 {
		t.Fatalf("Content-Md5=%q, want %q", gotMD5, wantMD5)
	}
	if got.header.Get("Content-Md5") == base64.StdEncoding.EncodeToString(origMD5[:]) {
		t.Fatal("Content-Md5 still reflects original guest XML instead of rewritten XML")
	}

	wantSHASum := sha256.Sum256(got.body)
	wantSHA := hex.EncodeToString(wantSHASum[:])
	if gotSHA := got.header.Get("X-Amz-Content-Sha256"); gotSHA != wantSHA {
		t.Fatalf("X-Amz-Content-Sha256=%q, want %q", gotSHA, wantSHA)
	}
	if got.contentLength != int64(len(got.body)) {
		t.Fatalf("Content-Length=%d, want %d", got.contentLength, len(got.body))
	}
	if got.header.Get("Content-Type") != "application/xml" {
		t.Fatalf("Content-Type=%q, want application/xml", got.header.Get("Content-Type"))
	}
}

func TestDeleteObjectsAWSSDKv2(t *testing.T) {
	modes := []struct {
		name      string
		opts      []func(*s3.Options)
		algorithm types.ChecksumAlgorithm
		quiet     bool
	}{
		{
			name: "default_when_supported",
		},
		{
			name: "when_required",
			opts: []func(*s3.Options){func(o *s3.Options) {
				o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
				o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
			}},
		},
		{
			name:      "explicit_sha256_quiet",
			algorithm: types.ChecksumAlgorithmSha256,
			quiet:     true,
		},
	}

	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var guestHeader http.Header
			var upstreamCaptured capturedRequest

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				upstreamCaptured = capturedRequest{
					method:        r.Method,
					path:          r.URL.Path,
					rawQuery:      r.URL.RawQuery,
					header:        r.Header.Clone(),
					contentLength: r.ContentLength,
					body:          body,
				}
				mu.Unlock()
				if e := verifyStrictS3Digests(r, body, true); e != nil {
					writeError(w, e)
					return
				}
				var reqXML deleteList
				if err := xml.Unmarshal(body, &reqXML); err != nil {
					writeError(w, refuse(http.StatusBadRequest, "MalformedXML", err.Error()))
					return
				}
				w.Header().Set("Content-Type", "application/xml")
				var resp bytes.Buffer
				resp.WriteString(`<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
				if !reqXML.Quiet {
					for _, obj := range reqXML.Objects {
						resp.WriteString(`<Deleted><Key>`)
						_ = xml.EscapeText(&resp, []byte(obj.Key))
						resp.WriteString(`</Key></Deleted>`)
					}
				}
				resp.WriteString(`</DeleteResult>`)
				_, _ = w.Write(resp.Bytes())
			}))
			defer upstream.Close()

			proxy := &Proxy{
				Upstream: Upstream{Endpoint: upstream.URL},
				Creds:    testCreds{},
			}
			app := App{AppID: testApp, DeploymentID: testDep, Bucket: testBucket, Region: "eu-north-1"}

			proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				guestHeader = r.Header.Clone()
				mu.Unlock()
				proxy.ServeApp(w, r, app)
			}))
			defer proxySrv.Close()

			cfg := aws.Config{
				Region:           "eu-north-1",
				Credentials:      credentials.NewStaticCredentialsProvider("nibrunner-host-services", "signed-again-by-the-host", ""),
				RetryMaxAttempts: 1,
			}
			opts := append([]func(*s3.Options){func(o *s3.Options) {
				o.BaseEndpoint = aws.String(proxySrv.URL)
				o.UsePathStyle = true
			}}, tc.opts...)
			client := s3.NewFromConfig(cfg, opts...)

			key1 := testApp + "/replica/00000001-00000001.ltx"
			key2 := testApp + "/replica/00000002-00000002.ltx"
			input := &s3.DeleteObjectsInput{
				Bucket: aws.String(testBucket),
				Delete: &types.Delete{
					Objects: []types.ObjectIdentifier{
						{Key: aws.String(key1)},
						{Key: aws.String(key2)},
					},
					Quiet: aws.Bool(tc.quiet),
				},
			}
			if tc.algorithm != "" {
				input.ChecksumAlgorithm = tc.algorithm
			}

			out, err := client.DeleteObjects(context.Background(), input)
			if err != nil {
				t.Fatalf("DeleteObjects failed: %v", err)
			}
			if !tc.quiet && len(out.Deleted) != 2 {
				t.Fatalf("deleted=%d, want 2", len(out.Deleted))
			}

			mu.Lock()
			defer mu.Unlock()
			// Confirm the SDK actually sent a flexible checksum header on the guest side
			// so this test genuinely exercises the production BadDigest scenario.
			if tc.name == "default_when_supported" || tc.name == "when_required" {
				if guestHeader.Get("X-Amz-Checksum-Crc32") == "" {
					t.Fatalf("expected AWS SDK v2 to send X-Amz-Checksum-Crc32, got %v", guestHeader)
				}
			}
			if tc.name == "explicit_sha256_quiet" {
				if guestHeader.Get("X-Amz-Checksum-Sha256") == "" || guestHeader.Get("X-Amz-Sdk-Checksum-Algorithm") != "SHA256" {
					t.Fatalf("expected AWS SDK v2 to send SHA256 checksum headers, got %v", guestHeader)
				}
			}

			assertNoGuestChecksumHeaders(t, upstreamCaptured.header)
			wantMD5Sum := md5.Sum(upstreamCaptured.body)
			wantSHA := sha256.Sum256(upstreamCaptured.body)
			if upstreamCaptured.header.Get("Content-Md5") != base64.StdEncoding.EncodeToString(wantMD5Sum[:]) {
				t.Fatalf("Content-Md5 mismatch: got %q", upstreamCaptured.header.Get("Content-Md5"))
			}
			if upstreamCaptured.header.Get("X-Amz-Content-Sha256") != hex.EncodeToString(wantSHA[:]) {
				t.Fatalf("X-Amz-Content-Sha256 mismatch: got %q", upstreamCaptured.header.Get("X-Amz-Content-Sha256"))
			}
			if upstreamCaptured.contentLength != int64(len(upstreamCaptured.body)) {
				t.Fatalf("Content-Length=%d, want %d", upstreamCaptured.contentLength, len(upstreamCaptured.body))
			}
		})
	}
}

func TestDeleteObjectsAWSChunked(t *testing.T) {
	origXML := `<Delete xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Object><Key>` + testApp + `/chunked/a.ltx</Key></Object></Delete>`

	cases := []struct {
		name    string
		mode    string
		framed  string
		trailer string
	}{
		{
			name:    "unsigned_trailer",
			mode:    streamingUnsignedTrailer,
			framed:  fmt.Sprintf("%x\r\n%s\r\n0\r\nx-amz-checksum-crc32:AAAAAA==\r\n\r\n", len(origXML), origXML),
			trailer: "x-amz-checksum-crc32",
		},
		{
			name:   "signed_streaming",
			mode:   streamingSigned,
			framed: fmt.Sprintf("%x;chunk-signature=aaaa\r\n%s\r\n0;chunk-signature=bbbb\r\n\r\n", len(origXML), origXML),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got capturedRequest
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				got = capturedRequest{
					header:        r.Header.Clone(),
					contentLength: r.ContentLength,
					body:          body,
				}
				if e := verifyStrictS3Digests(r, body, true); e != nil {
					writeError(w, e)
					return
				}
				w.Header().Set("Content-Type", "application/xml")
				_, _ = io.WriteString(w, `<DeleteResult><Deleted><Key>`+testApp+`/chunked/a.ltx</Key></Deleted></DeleteResult>`)
			}))
			defer upstream.Close()

			proxy := &Proxy{Upstream: Upstream{Endpoint: upstream.URL}, Creds: testCreds{}}
			app := App{AppID: testApp, DeploymentID: testDep, Bucket: testBucket, Region: "eu-north-1"}

			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9000/"+testBucket+"?delete", strings.NewReader(tc.framed))
			req.Header.Set("Content-Encoding", "aws-chunked")
			req.Header.Set("X-Amz-Content-Sha256", tc.mode)
			req.Header.Set("X-Amz-Decoded-Content-Length", strconv.Itoa(len(origXML)))
			if tc.trailer != "" {
				req.Header.Set("X-Amz-Trailer", tc.trailer)
				req.Header.Set("X-Amz-Sdk-Checksum-Algorithm", "CRC32")
			}

			rec := httptest.NewRecorder()
			proxy.ServeApp(rec, req, app)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			assertNoGuestChecksumHeaders(t, got.header)
			wantMD5 := md5.Sum(got.body)
			wantSHA := sha256.Sum256(got.body)
			if got.header.Get("Content-Md5") != base64.StdEncoding.EncodeToString(wantMD5[:]) {
				t.Fatalf("Content-Md5=%q", got.header.Get("Content-Md5"))
			}
			if got.header.Get("X-Amz-Content-Sha256") != hex.EncodeToString(wantSHA[:]) {
				t.Fatalf("X-Amz-Content-Sha256=%q", got.header.Get("X-Amz-Content-Sha256"))
			}
			if got.contentLength != int64(len(got.body)) {
				t.Fatalf("Content-Length=%d, want %d", got.contentLength, len(got.body))
			}
		})
	}

	t.Run("oversized_decoded_xml_rejected", func(t *testing.T) {
		proxy := &Proxy{Upstream: Upstream{Endpoint: "http://127.0.0.1:1"}, Creds: testCreds{}}
		app := App{AppID: testApp, DeploymentID: testDep, Bucket: testBucket, Region: "eu-north-1"}
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9000/"+testBucket+"?delete", strings.NewReader("0\r\n\r\n"))
		req.Header.Set("Content-Encoding", "aws-chunked")
		req.Header.Set("X-Amz-Content-Sha256", streamingUnsignedTrailer)
		req.Header.Set("X-Amz-Decoded-Content-Length", strconv.Itoa(maxXMLBody+1))
		rec := httptest.NewRecorder()
		proxy.ServeApp(rec, req, app)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "<Code>MalformedXML</Code>") {
			t.Fatalf("got status=%d body=%s, want 400 MalformedXML", rec.Code, rec.Body.String())
		}
	})
}

func TestDeleteObjectsSecurityInvariants(t *testing.T) {
	upstreamCalled := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalled = true
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	proxy := &Proxy{Upstream: Upstream{Endpoint: upstream.URL}, Creds: testCreds{}}
	app := App{AppID: testApp, DeploymentID: testDep, Bucket: testBucket, Region: "eu-north-1"}

	// Build 1001-key DeleteObjects XML.
	var tooMany bytes.Buffer
	tooMany.WriteString(`<Delete>`)
	for i := 0; i < 1001; i++ {
		fmt.Fprintf(&tooMany, `<Object><Key>%s/k-%d</Key></Object>`, testApp, i)
	}
	tooMany.WriteString(`</Delete>`)

	cases := []struct {
		name       string
		body       string
		wantStatus int
		wantCode   string
	}{
		{
			name:       "other_app_prefix",
			body:       `<Delete xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Object><Key>d-000000000000002/a</Key></Object></Delete>`,
			wantStatus: http.StatusForbidden,
			wantCode:   "AccessDenied",
		},
		{
			name:       "path_traversal",
			body:       `<Delete><Object><Key>` + testApp + `/../d-000000000000002/a</Key></Object></Delete>`,
			wantStatus: http.StatusForbidden,
			wantCode:   "AccessDenied",
		},
		{
			name:       "version_id_rejected",
			body:       `<Delete><Object><Key>` + testApp + `/a</Key><VersionId>v1</VersionId></Object></Delete>`,
			wantStatus: http.StatusForbidden,
			wantCode:   "AccessDenied",
		},
		{
			name:       "over_1000_keys_rejected",
			body:       tooMany.String(),
			wantStatus: http.StatusBadRequest,
			wantCode:   "MalformedXML",
		},
		{
			name:       "empty_list_rejected",
			body:       `<Delete></Delete>`,
			wantStatus: http.StatusBadRequest,
			wantCode:   "MalformedXML",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstreamCalled = false
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9000/"+testBucket+"?delete", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			proxy.ServeApp(rec, req, app)
			if rec.Code != tc.wantStatus || !strings.Contains(rec.Body.String(), "<Code>"+tc.wantCode+"</Code>") {
				t.Fatalf("got status=%d body=%s, want %d %s", rec.Code, rec.Body.String(), tc.wantStatus, tc.wantCode)
			}
			if upstreamCalled {
				t.Fatal("refused DeleteObjects request reached upstream")
			}
		})
	}

	// Verify exactly 1000 keys is accepted.
	var exact1000 bytes.Buffer
	exact1000.WriteString(`<Delete>`)
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(&exact1000, `<Object><Key>%s/k-%d</Key></Object>`, testApp, i)
	}
	exact1000.WriteString(`</Delete>`)
	_, keys, _, _, e := readDeleteKeys(&exact1000, testApp+"/")
	if e != nil || len(keys) != 1000 {
		t.Fatalf("1000 keys: len=%d err=%v", len(keys), e)
	}
}

func TestCompleteMultipartUploadPreservesBodyAndChecksums(t *testing.T) {
	const uploadID = "test-upload-1"
	var gotComplete capturedRequest
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if e := verifyStrictS3Digests(r, body, false); e != nil {
			writeError(w, e)
			return
		}
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && q.Has("uploads"):
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><Bucket>`+testBucket+`</Bucket><Key>`+testApp+`/mp.bin</Key><UploadId>`+uploadID+`</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut && q.Get("uploadId") == uploadID:
			w.Header().Set("ETag", `"part-etag-1"`)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && q.Get("uploadId") == uploadID:
			gotComplete = capturedRequest{
				header:        r.Header.Clone(),
				contentLength: r.ContentLength,
				body:          body,
			}
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><Bucket>`+testBucket+`</Bucket><Key>`+testApp+`/mp.bin</Key><ETag>"final-etag"</ETag></CompleteMultipartUploadResult>`)
		default:
			w.WriteHeader(http.StatusNotImplemented)
		}
	}))
	defer upstream.Close()

	proxy := &Proxy{Upstream: Upstream{Endpoint: upstream.URL}, Creds: testCreds{}}
	app := App{AppID: testApp, DeploymentID: testDep, Bucket: testBucket, Region: "eu-north-1"}
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeApp(w, r, app)
	}))
	defer proxySrv.Close()

	client := s3.NewFromConfig(aws.Config{
		Region:           "eu-north-1",
		Credentials:      credentials.NewStaticCredentialsProvider("nibrunner-host-services", "signed-again-by-the-host", ""),
		RetryMaxAttempts: 1,
	}, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(proxySrv.URL)
		o.UsePathStyle = true
	})

	ctx := context.Background()
	key := aws.String(testApp + "/mp.bin")
	created, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String(testBucket),
		Key:    key,
	})
	if err != nil {
		t.Fatalf("CreateMultipartUpload: %v", err)
	}
	part, err := client.UploadPart(ctx, &s3.UploadPartInput{
		Bucket:     aws.String(testBucket),
		Key:        key,
		UploadId:   created.UploadId,
		PartNumber: aws.Int32(1),
		Body:       bytes.NewReader([]byte("part-1-data")),
	})
	if err != nil {
		t.Fatalf("UploadPart: %v", err)
	}
	if _, err := client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:   aws.String(testBucket),
		Key:      key,
		UploadId: created.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{
			Parts: []types.CompletedPart{{PartNumber: aws.Int32(1), ETag: part.ETag}},
		},
	}); err != nil {
		t.Fatalf("CompleteMultipartUpload: %v", err)
	}
	if len(gotComplete.body) == 0 || gotComplete.contentLength != int64(len(gotComplete.body)) {
		t.Fatalf("unexpected CompleteMultipartUpload upstream body len=%d contentLength=%d", len(gotComplete.body), gotComplete.contentLength)
	}
}
