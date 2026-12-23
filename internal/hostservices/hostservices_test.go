package hostservices

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	testApp    = "d-000000000000001"
	testDep    = "d-000000000000001-dep-1"
	testBucket = "drop-replica"
)

func TestParseRequestAllowsOnlyTheAppsOperations(t *testing.T) {
	p := "/" + testBucket + "/" + testApp
	cases := []struct {
		method, target string
		header         map[string]string
		op             Op
		code           string
	}{
		{"GET", p + "/files/abc?x-id=GetObject", nil, OpGetObject, ""},
		{"HEAD", p + "/files/abc", nil, OpHeadObject, ""},
		{"PUT", p + "/files/abc?x-id=PutObject", nil, OpPutObject, ""},
		{"DELETE", p + "/crew-drop/x", nil, OpDeleteObject, ""},
		{"POST", "/" + testBucket + "?delete", nil, OpDeleteObjects, ""},
		{"GET", "/" + testBucket + "?list-type=2&prefix=" + testApp + "%2Fcrew-drop%2F&max-keys=1", nil, OpListObjectsV2, ""},
		{"POST", p + "/s/1.ltx?uploads", nil, OpCreateUpload, ""},
		{"PUT", p + "/s/1.ltx?partNumber=2&uploadId=u1&x-id=UploadPart", nil, OpUploadPart, ""},
		{"POST", p + "/s/1.ltx?uploadId=u1", nil, OpCompleteUpload, ""},
		{"DELETE", p + "/s/1.ltx?uploadId=u1", nil, OpAbortUpload, ""},
		// Refused.
		{"GET", "/" + testBucket + "/d-000000000000002/files/abc", nil, "", "AccessDenied"},
		{"GET", "/other-bucket/" + testApp + "/x", nil, "", "AccessDenied"},
		{"GET", p + "/../d-000000000000002/x", nil, "", "AccessDenied"},
		{"GET", p + "/a/%2e%2e/b", nil, "", "AccessDenied"},
		{"GET", p + "//x", nil, "", "AccessDenied"},
		{"GET", p + "/x%0a", nil, "", "AccessDenied"},
		{"GET", "/" + testBucket + "/" + testApp + "x/y", nil, "", "AccessDenied"},
		{"GET", "/" + testBucket + "?list-type=2&prefix=d-000000000000002%2F", nil, "", "AccessDenied"},
		{"GET", "/" + testBucket + "?list-type=2", nil, "", "AccessDenied"},
		{"GET", "/" + testBucket + "?list-type=2&prefix=" + testApp + "%2F&start-after=d-000000000000002", nil, "", "AccessDenied"},
		{"GET", p + "/x?acl", nil, "", "NotImplemented"},
		{"GET", p + "/x?versionId=abc", nil, "", "NotImplemented"},
		{"DELETE", p + "/x?versionId=abc", nil, "", "NotImplemented"},
		{"PUT", p + "/x?tagging", nil, "", "NotImplemented"},
		{"PUT", p + "/x", map[string]string{"X-Amz-Copy-Source": "/drop-replica/d-000000000000002/x"}, "", "NotImplemented"},
		{"GET", "/" + testBucket + "?list-type=1", nil, "", "NotImplemented"},
		{"GET", "/" + testBucket, nil, "", "NotImplemented"},
		{"PUT", "/" + testBucket, nil, "", "NotImplemented"},
		{"POST", p + "/x?select&select-type=2", nil, "", "NotImplemented"},
		{"PATCH", p + "/x", nil, "", "MethodNotAllowed"},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, "http://127.0.0.1:9000"+c.target, nil)
		for k, v := range c.header {
			r.Header.Set(k, v)
		}
		req, e := parseRequest(r, testBucket, testApp+"/")
		switch {
		case c.code == "" && (e != nil || req.op != c.op):
			t.Errorf("%s %s: got %v %v, want %s", c.method, c.target, req, e, c.op)
		case c.code != "" && (e == nil || e.code != c.code):
			t.Errorf("%s %s: got %v %v, want %s", c.method, c.target, req, e, c.code)
		}
	}
}

func TestDeleteListStaysUnderThePrefixAndNeverNamesAVersion(t *testing.T) {
	ok := `<Delete><Object><Key>` + testApp + `/a</Key></Object><Object><Key>` + testApp + `/b</Key></Object><Quiet>true</Quiet></Delete>`
	clean, keys, md5B64, shaHex, e := readDeleteKeys(strings.NewReader(ok), testApp+"/")
	if e != nil || len(keys) != 2 || len(clean) == 0 || md5B64 == "" || len(shaHex) != 64 {
		t.Fatalf("valid list: %v %v", keys, e)
	}
	for _, body := range []string{
		`<Delete><Object><Key>d-000000000000002/a</Key></Object></Delete>`,
		`<Delete><Object><Key>` + testApp + `/a</Key><VersionId>v1</VersionId></Object></Delete>`,
		`<Delete><Object><Key>` + testApp + `/a</Key><VersionId>v1</VersionId><VersionId></VersionId></Object></Delete>`,
		`<Delete></Delete>`,
		`not xml`,
	} {
		if _, _, _, _, e := readDeleteKeys(strings.NewReader(body), testApp+"/"); e == nil {
			t.Errorf("accepted %s", body)
		}
	}
}

func TestSignedChunksAreDecodedToTheirData(t *testing.T) {
	body := "5;chunk-signature=aaaa\r\nhello\r\n6;chunk-signature=bbbb\r\n world\r\n0;chunk-signature=cccc\r\n\r\n"
	got, err := io.ReadAll(&exactReader{r: newChunkDecoder(strings.NewReader(body)), n: 11})
	if err != nil || string(got) != "hello world" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := io.ReadAll(&exactReader{r: newChunkDecoder(strings.NewReader("5;x\r\nhel")), n: 5}); err == nil {
		t.Fatal("truncated chunk accepted")
	}
	// Oversized chunk header without newline must fail immediately without buffering beyond 4 KiB.
	if _, err := io.ReadAll(&exactReader{r: newChunkDecoder(strings.NewReader(strings.Repeat("a", 8192))), n: 1}); err == nil {
		t.Fatal("oversized chunk header accepted")
	}
	r := httptest.NewRequest("PUT", "/b/k", strings.NewReader(body))
	r.Header.Set("X-Amz-Content-Sha256", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD-TRAILER")
	if _, e := preparePayload(r, DefaultMaxObjectBytes); e == nil {
		t.Fatal("signed trailer accepted")
	}
	// Oversized Content-Length relative to decoded length must be rejected.
	r2 := httptest.NewRequest("PUT", "/b/k", strings.NewReader("x"))
	r2.ContentLength = 10 << 20
	r2.Header.Set("X-Amz-Content-Sha256", streamingSigned)
	r2.Header.Set("X-Amz-Decoded-Content-Length", "1")
	if _, e := preparePayload(r2, DefaultMaxObjectBytes); e == nil || e.code != "EntityTooLarge" {
		t.Fatalf("oversized wire framing accepted: %+v", e)
	}
}

func TestUsageSequenceGoesUpOnlyWithChangesAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	u, err := OpenUsage(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	ref := u.deployment(testApp, testDep)
	ref.request(ClassWrite, 100)
	ref.reject()
	u.bytesOut(testApp, testDep, 40, now)
	if err := u.Flush(now); err != nil {
		t.Fatal(err)
	}
	if err := u.Flush(now); err != nil {
		t.Fatal(err)
	}
	f, err := ReadUsageFile(path)
	if err != nil || len(f.Deployments) != 1 {
		t.Fatalf("%+v %v", f, err)
	}
	d := f.Deployments[0]
	if d.Seq != 1 || d.Counters.WriteRequests != 1 || d.Counters.RejectedRequests != 1 || d.Counters.BytesIn != 100 || d.Counters.BytesOut != 40 {
		t.Fatalf("counters %+v", d)
	}
	again, err := OpenUsage(path)
	if err != nil {
		t.Fatal(err)
	}
	again.deployment(testApp, testDep).request(ClassRead, 0)
	_ = again.Flush(now)
	f, _ = ReadUsageFile(path)
	if f.Deployments[0].Seq != 2 || f.Deployments[0].Counters.ReadRequests != 1 || f.Deployments[0].Counters.WriteRequests != 1 {
		t.Fatalf("after restart %+v", f.Deployments[0])
	}
	if again.monthOut(testApp, now) != 40 || again.monthOut(testApp, now.AddDate(0, 1, 0)) != 0 {
		t.Fatal("monthly download total")
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("usage file mode %v", st.Mode())
	}
}

func TestRegistryServesExactlyTheAgentsEntries(t *testing.T) {
	dir := t.TempDir()
	apps := filepath.Join(dir, "host-services.json")
	entry := func(dep string) AppEntry {
		return AppEntry{AppID: testApp, DeploymentID: dep, Bucket: testBucket, Region: "eu-north-1", Limits: FileLimits{RPS: 5}}
	}
	oldDep, newDep := testDep, testApp+"-dep-2"
	for _, c := range []struct {
		name    string
		entries []AppEntry
		dep     string
		want    bool
	}{
		{"listed", []AppEntry{entry(oldDep)}, oldDep, true},
		{"another deployment is unknown", []AppEntry{entry(oldDep)}, newDep, false},
		{"a new deployment never reuses the old entry", []AppEntry{entry(newDep)}, oldDep, false},
		{"old VM still stopping beside the new deployment", []AppEntry{entry(oldDep), entry(newDep)}, oldDep, true},
		{"new deployment beside the old", []AppEntry{entry(oldDep), entry(newDep)}, newDep, true},
		{"deployment of another app", []AppEntry{entry("d-000000000000002-dep-1")}, "d-000000000000002-dep-1", false},
		{"empty", nil, oldDep, false},
	} {
		if err := WriteAppsFile(apps, c.entries); err != nil {
			t.Fatal(err)
		}
		app, ok := (&Registry{AppsPath: apps}).Lookup(testApp, c.dep)
		if ok != c.want || (ok && (app.Bucket != testBucket || app.Limits.RPS != 5 || app.DeploymentID != c.dep)) {
			t.Errorf("%s: %v %+v", c.name, ok, app)
		}
	}
	if err := os.WriteFile(apps, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := (&Registry{AppsPath: apps}).Lookup(testApp, oldDep); ok {
		t.Fatal("served from an unreadable apps file")
	}
	os.Remove(apps)
	if _, ok := (&Registry{AppsPath: apps}).Lookup(testApp, oldDep); ok {
		t.Fatal("served without the agent's apps file")
	}
}

func TestErrorsAreS3Documents(t *testing.T) {
	w := httptest.NewRecorder()
	writeError(w, refuse(http.StatusServiceUnavailable, "SlowDown", "Please reduce your request rate."))
	if w.Code != 503 || w.Header().Get("Retry-After") != "1" || !strings.Contains(w.Body.String(), "<Code>SlowDown</Code>") {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
	}
}

func TestActionInboxPushLeastPrivilege(t *testing.T) {
	dir := t.TempDir()
	appsPath := filepath.Join(dir, "host-services.json")
	if err := WriteAppsFile(appsPath, []AppEntry{
		{AppID: testApp, DeploymentID: testDep, ActionInbox: true},
	}); err != nil {
		t.Fatal(err)
	}
	reg := &Registry{AppsPath: appsPath}
	// S3-only Lookup must still refuse an ActionInbox-only app.
	if _, ok := reg.Lookup(testApp, testDep); ok {
		t.Fatal("S3 Lookup must not grant S3 to ActionInbox-only app")
	}
	// LookupApp must recognize the ActionInbox-only app.
	app, ok := reg.LookupApp(testApp, testDep)
	if !ok || !app.ActionInbox {
		t.Fatalf("LookupApp expected ActionInbox=true, got %+v ok=%v", app, ok)
	}

	var gotApp, gotDep string
	var gotBody []byte
	sock := filepath.Join(dir, "host-services.sock")
	srv := &Server{
		Socket:     sock,
		Lookup:     reg.LookupApp,
		peerFilter: func(*net.UnixConn) error { return nil },
		InboxPush: func(_ context.Context, appID, depID string, payload []byte) error {
			gotApp, gotDep = appID, depID
			gotBody = append([]byte(nil), payload...)
			return nil
		},
	}
	l, err := srv.Listen()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, l) }()

	// 1. Valid POST /_drop/inbox succeeds with 204.
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	payload := `{"schema":"drop.inbox/v1","revision":"r1","items":[]}`
	fmt.Fprintf(c, "CONNECT %s %s\nPOST /_drop/inbox HTTP/1.1\r\nHost: host\r\nContent-Length: %d\r\n\r\n%s", testApp, testDep, len(payload), payload)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 on /_drop/inbox, got %d", resp.StatusCode)
	}
	if gotApp != testApp || gotDep != testDep || string(gotBody) != payload {
		t.Fatalf("unexpected inbox push callback: app=%q dep=%q body=%q", gotApp, gotDep, string(gotBody))
	}

	// 2. Attempting an S3 GET on the same connection is refused with 403 AccessDenied.
	c2, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	fmt.Fprintf(c2, "CONNECT %s %s\nGET /some-bucket/key HTTP/1.1\r\nHost: host\r\n\r\n", testApp, testDep)
	resp2, err := http.ReadResponse(bufio.NewReader(c2), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp2.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on S3 request from ActionInbox-only app, got %d", resp2.StatusCode)
	}
}
