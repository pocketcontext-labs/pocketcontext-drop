package usage

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// golden compares got (as indented JSON) with testdata/name, or rewrites it.
func golden(t *testing.T, name string, got any) {
	t.Helper()
	data, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, data) {
		t.Errorf("%s differs (rerun with -update to accept):\n%s", name, data)
	}
}

type hourRow struct {
	App, Hour string
	Counts
}

// The fixture is synthetic, in the exact layout of S3 server access logs
// (documentation addresses, a made-up account and request ids).
func TestParseLogGolden(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "accesslog.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s, err := ParseLog(f)
	if err != nil {
		t.Fatal(err)
	}
	rows := []hourRow{}
	for k, c := range s.Hours {
		rows = append(rows, hourRow{App: k.App, Hour: k.Hour, Counts: *c})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].App != rows[j].App {
			return rows[i].App < rows[j].App
		}
		return rows[i].Hour < rows[j].Hour
	})
	golden(t, "accesslog.golden.json", map[string]any{
		"lines": s.Lines, "malformed": s.Malformed, "unattributed": s.Unattributed, "ignored": s.Ignored, "hours": rows,
	})
	// Spot checks that do not depend on the golden file.
	a := s.Hours[HourKey{"d-aaaaaaaaaaaaaaa", "2026-11-25T14:00:00Z"}]
	if a == nil || a.BytesIn != 1048576 || a.Deletes != 1 || a.Status5xx != 1 {
		t.Fatalf("app A 14:00: %+v", a)
	}
	b := s.Hours[HourKey{"d-bbbbbbbbbbbbbbb", "2026-11-25T14:00:00Z"}]
	if b == nil || b.Denied != 2 || b.Deletes != 3 {
		t.Fatalf("app B 14:00: %+v", b)
	}
	if late := s.Hours[HourKey{"d-aaaaaaaaaaaaaaa", "2026-11-25T15:00:00Z"}]; late == nil || late.ClassB != 2 {
		t.Fatalf("app A 15:00 (one record in +0100): %+v", late)
	}
	if s.Malformed != 6 {
		t.Fatalf("malformed %d, want 6", s.Malformed)
	}
}

func TestParseLineStrict(t *testing.T) {
	good := `0000 bucket [25/Nov/2026:14:05:01 +0000] 192.0.2.1 - REQ REST.GET.OBJECT d-aaaaaaaaaaaaaaa/k "GET /d-aaaaaaaaaaaaaaa/k HTTP/1.1" 200 - 5 5 1 1 "-" "-" -`
	l, err := ParseLine(good)
	if err != nil || l.Status != 200 || l.BytesSent != 5 || l.Key != "d-aaaaaaaaaaaaaaa/k" || !l.Time.Equal(time.Date(2026, 11, 25, 14, 5, 1, 0, time.UTC)) {
		t.Fatalf("good line: %+v %v", l, err)
	}
	for _, bad := range []string{
		"",
		strings.Replace(good, " 200 ", "  200 ", 1), // empty field
		" " + good, // leading space
		good + " ", // trailing space
		strings.Replace(good, `"-" -`, `"-"-`, 1),          // no space after a quote
		strings.Replace(good, "[25/Nov", "25/Nov", 1),      // no bracket
		strings.Replace(good, "REST.GET.OBJECT", "-", 1),   // no operation
		strings.Replace(good, " 200 ", " 999 ", 1),         // bad status
		strings.Replace(good, " 5 5 ", " 5 x ", 1),         // bad size
		strings.Replace(good, "-0000]", "+0000]", 1) + `"`, // stray quote
	} {
		if _, err := ParseLine(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestParseLogS3LifecycleDashStatus(t *testing.T) {
	// Real AWS S3 lifecycle operations (noncurrent version expiration and
	// expired object delete marker cleanup) log "-" for HTTP status.
	lines := []string{
		`0000000000000000000000000000000000000000000000000000000000000000 replicas-example [27/Dec/2026:18:42:47 +0000] - AmazonS3 REQ00000000000001 S3.EXPIRE.OBJECT d-aaaaaaaaaaaaaaa/sites-drop/sqlite/0000/0001.ltx "-" - - - 39790 - - "-" "-" VER00000000000001 SYNTHETICHOSTID000= - - - - - - - -`,
		`0000000000000000000000000000000000000000000000000000000000000000 replicas-example [28/Dec/2026:22:05:54 +0000] - AmazonS3 REQ00000000000002 S3.EXPIRE.OBJECT d-aaaaaaaaaaaaaaa/sites-drop/sqlite/0000/0001.ltx "-" - - - 0 - - "-" "-" VER00000000000002 SYNTHETICHOSTID000= - - - - - - - -`,
		`0000000000000000000000000000000000000000000000000000000000000000 replicas-example [28/Dec/2026:22:05:55 +0000] - AmazonS3 REQ00000000000003 S3.CREATE.DELETEMARKER d-aaaaaaaaaaaaaaa/sites-drop/sqlite/0000/0002.ltx "-" - - - 0 - - "-" "-" VER00000000000003 SYNTHETICHOSTID000= - - - - - - - -`,
	}
	parsed, err := ParseLine(lines[0])
	if err != nil {
		t.Fatalf("ParseLine S3.EXPIRE.OBJECT with dash status: %v", err)
	}
	if parsed.Status != 0 || parsed.Operation != "S3.EXPIRE.OBJECT" || parsed.ObjectSize != 39790 {
		t.Fatalf("unexpected parsed lifecycle line: %+v", parsed)
	}
	s, err := ParseLog(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Lines != 3 || s.Malformed != 0 || s.Ignored != 3 || s.Unattributed != 0 || len(s.Hours) != 0 || len(s.Errors) != 0 {
		t.Fatalf("expected 3 ignored lifecycle lines and 0 malformed, got %+v", s)
	}
	// REST.* and BATCH.* operations still require a numeric HTTP status, and
	// S3.* operations still reject non-dash garbage statuses.
	for _, bad := range []string{
		`0000 bucket [28/Dec/2026:22:05:54 +0000] 192.0.2.1 - REQ REST.GET.OBJECT d-aaaaaaaaaaaaaaa/k "GET /d-aaaaaaaaaaaaaaa/k HTTP/1.1" - - 5 5 1 1 "-" "-" -`,
		`0000 bucket [28/Dec/2026:22:05:54 +0000] 192.0.2.1 - REQ BATCH.DELETE.OBJECT d-aaaaaaaaaaaaaaa/k "-" - - - 5 - - "-" "-" -`,
		`0000 bucket [28/Dec/2026:22:05:54 +0000] - AmazonS3 REQ S3.EXPIRE.OBJECT d-aaaaaaaaaaaaaaa/k "-" abc - - 0 - - "-" "-" -`,
		`0000 bucket [28/Dec/2026:22:05:54 +0000] - AmazonS3 REQ S3.EXPIRE.OBJECT d-aaaaaaaaaaaaaaa/k "-" 999 - - 0 - - "-" "-" -`,
	} {
		if _, err := ParseLine(bad); err == nil {
			t.Errorf("accepted invalid status line: %q", bad)
		}
	}
}

func TestParseLogLongLine(t *testing.T) {
	good := `0000 bucket [25/Nov/2026:14:05:01 +0000] 192.0.2.1 - REQ REST.GET.OBJECT d-aaaaaaaaaaaaaaa/k "GET /d-aaaaaaaaaaaaaaa/k HTTP/1.1" 200 - 5 5 1 1 "-" "-" -`
	input := good + "\n" + strings.Repeat("x", 200<<10) + "\n" + good
	s, err := ParseLog(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if s.Lines != 3 || s.Malformed != 1 || s.Hours[HourKey{"d-aaaaaaaaaaaaaaa", "2026-11-25T14:00:00Z"}].ClassB != 2 {
		t.Fatalf("summary %+v", s)
	}
}

func TestParseLogDeleteObjectsBadDigestAttributionAndErrorCode(t *testing.T) {
	badDigest := `0000 bucket [15/Dec/2026:10:05:01 +0000] 192.0.2.1 arn:aws:sts::224391044680:assumed-role/workloads/d-ccccccccccccccc REQ1 REST.POST.MULTI_OBJECT_DELETE - "POST /?delete HTTP/1.1" 400 BadDigest 312 - 5 4 "-" "drop-host-services" - HOST= SigV4 TLS_AES_128_GCM_SHA256 AuthHeader bucket.s3.eu-north-1.amazonaws.com TLSv1.3 - -`
	noSuchKey := `0000 bucket [15/Dec/2026:10:05:02 +0000] 192.0.2.1 arn:aws:sts::224391044680:assumed-role/workloads/d-ccccccccccccccc REQ2 REST.GET.OBJECT d-ccccccccccccccc/missing "GET /d-ccccccccccccccc/missing HTTP/1.1" 404 NoSuchKey 243 - 5 4 "-" "drop-host-services" - HOST= SigV4 TLS_AES_128_GCM_SHA256 AuthHeader bucket.s3.eu-north-1.amazonaws.com TLSv1.3 - -`
	s, err := ParseLog(strings.NewReader(badDigest + "\n" + noSuchKey + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Unattributed != 0 {
		t.Fatalf("expected 0 unattributed, got %d", s.Unattributed)
	}
	c := s.Hours[HourKey{"d-ccccccccccccccc", "2026-12-15T10:00:00Z"}]
	if c == nil || c.Deletes != 1 || c.ClassA != 0 || c.Status4xx != 2 {
		t.Fatalf("expected DeleteObjects attributed as Delete (not ClassA), got %+v", c)
	}
	key := ErrorKey{App: "d-ccccccccccccccc", Operation: "REST.POST.MULTI_OBJECT_DELETE", Status: 400, Code: "BadDigest"}
	if s.Errors[key] != 1 {
		t.Fatalf("expected BadDigest in Errors, got %+v", s.Errors)
	}
	if len(s.Errors) != 1 {
		t.Fatalf("expected 404 NoSuchKey excluded from anomalous Errors, got %+v", s.Errors)
	}
}

func TestParseLogExpectedNonAppVsUnexpectedUnattributed(t *testing.T) {
	lines := []string{
		// Expected bucket-config & platform release traffic:
		`0000 bucket [19/Dec/2026:13:20:01 +0000] 192.0.2.1 arn:aws:iam::224391044680:role/cp REQ1 REST.GET.METRICS - "GET /?metrics=&x-id=ListBucketMetricsConfigurations HTTP/1.1" 200 - 120 - 5 4 "-" "aws-sdk-go-v2" - HOST= SigV4 TLS_AES_128_GCM_SHA256 AuthHeader bucket.s3.eu-north-1.amazonaws.com TLSv1.3 - -`,
		`0000 bucket [19/Dec/2026:13:20:02 +0000] 192.0.2.1 arn:aws:iam::224391044680:role/cp REQ2 REST.GET.LIFECYCLE - "GET /?lifecycle HTTP/1.1" 200 - 120 - 5 4 "-" "aws-sdk-go-v2" - HOST= SigV4 TLS_AES_128_GCM_SHA256 AuthHeader bucket.s3.eu-north-1.amazonaws.com TLSv1.3 - -`,
		`0000 bucket [19/Dec/2026:13:20:03 +0000] 192.0.2.1 arn:aws:iam::224391044680:role/cp REQ3 REST.HEAD.BUCKET - "HEAD / HTTP/1.1" 200 - - - 5 4 "-" "aws-sdk-go-v2" - HOST= SigV4 TLS_AES_128_GCM_SHA256 AuthHeader bucket.s3.eu-north-1.amazonaws.com TLSv1.3 - -`,
		`0000 bucket [19/Dec/2026:13:20:04 +0000] 192.0.2.1 arn:aws:iam::224391044680:role/cp REQ4 REST.PUT.OBJECT releases/abcdef0123 "PUT /releases/abcdef0123 HTTP/1.1" 200 - - 42 5 4 "-" "aws-sdk-go-v2" - HOST= SigV4 TLS_AES_128_GCM_SHA256 AuthHeader bucket.s3.eu-north-1.amazonaws.com TLSv1.3 - -`,
		// Unexpected unattributed data/list/delete traffic:
		`0000 bucket [19/Dec/2026:13:20:05 +0000] 192.0.2.1 - REQ5 REST.POST.MULTI_OBJECT_DELETE - "POST /?delete HTTP/1.1" 200 - 120 - 5 4 "-" "aws-sdk-go-v2" - HOST= SigV4 TLS_AES_128_GCM_SHA256 AuthHeader bucket.s3.eu-north-1.amazonaws.com TLSv1.3 - -`,
		`0000 bucket [19/Dec/2026:13:20:06 +0000] 192.0.2.1 - REQ6 REST.GET.BUCKET - "GET /?list-type=2 HTTP/1.1" 200 - 120 - 5 4 "-" "aws-sdk-go-v2" - HOST= SigV4 TLS_AES_128_GCM_SHA256 AuthHeader bucket.s3.eu-north-1.amazonaws.com TLSv1.3 - -`,
		`0000 bucket [19/Dec/2026:13:20:07 +0000] 192.0.2.1 - REQ7 REST.GET.OBJECT rogue/file.db "GET /rogue/file.db HTTP/1.1" 200 - 120 120 5 4 "-" "aws-sdk-go-v2" - HOST= SigV4 TLS_AES_128_GCM_SHA256 AuthHeader bucket.s3.eu-north-1.amazonaws.com TLSv1.3 - -`,
	}
	s, err := ParseLog(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Unattributed != 7 {
		t.Fatalf("expected 7 total unattributed, got %d", s.Unattributed)
	}
	if s.UnexpectedUnattributed != 3 {
		t.Fatalf("expected 3 unexpected unattributed, got %d", s.UnexpectedUnattributed)
	}
}

func TestClassify(t *testing.T) {
	for op, want := range map[string]Class{
		"REST.PUT.OBJECT": ClassA, "REST.COPY.OBJECT": ClassA, "REST.POST.UPLOADS": ClassA, "REST.POST.UPLOAD": ClassA,
		"REST.PUT.PART": ClassA, "REST.GET.BUCKET": ClassA, "REST.GET.BUCKETVERSIONS": ClassA, "REST.GET.UPLOADS": ClassA,
		"REST.GET.OBJECT": ClassB, "REST.HEAD.OBJECT": ClassB, "REST.GET.BUCKETPOLICY": ClassB, "REST.OPTIONS.PREFLIGHT": ClassB,
		"REST.DELETE.OBJECT": Delete, "BATCH.DELETE.OBJECT": Delete, "REST.DELETE.UPLOAD": Delete,
		"S3.EXPIRE.OBJECT": Ignored, "S3.CREATE.DELETEMARKER": Ignored, "REST.COPY.OBJECT_GET": Ignored,
	} {
		if got := Classify(op); got != want {
			t.Errorf("%s: %v, want %v", op, got, want)
		}
	}
}

func TestInventoryGolden(t *testing.T) {
	mf, err := os.Open(filepath.Join("testdata", "inventory-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer mf.Close()
	m, err := ParseManifest(mf)
	if err != nil {
		t.Fatal(err)
	}
	csv, err := os.ReadFile(filepath.Join("testdata", "inventory.csv"))
	if err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write(csv)
	w.Close()
	inv := NewInventory()
	if err := inv.AddFile(&gz, m.FileSchema); err != nil {
		t.Fatal(err)
	}
	golden(t, "inventory.golden.json", inv)
	b := inv.Apps["d-bbbbbbbbbbbbbbb"]
	if b == nil || b.CurrentBytes != 5242880+4096 || b.NoncurrentBytes != 7000 || b.Objects != 2 || b.Versions != 4 {
		t.Fatalf("app B: %+v", b)
	}
	if d := ManifestDay("inventory/replicas-example/daily-all-versions/2026-11-25T01-00Z/manifest.json"); d != "2026-11-25" {
		t.Fatalf("day %q", d)
	}
	for _, k := range []string{"inventory/x/data/manifest.json", "inventory/x/2026-11-25T01-00Z/manifest.checksum"} {
		if ManifestDay(k) != "" {
			t.Errorf("%s is a manifest", k)
		}
	}
	if _, err := ParseManifest(strings.NewReader(`{"fileFormat":"ORC","fileSchema":"Key, IsLatest, Size"}`)); err == nil {
		t.Error("ORC accepted")
	}
	if _, err := ParseManifest(strings.NewReader(`{"fileFormat":"CSV","fileSchema":"Bucket, Key"}`)); err == nil {
		t.Error("a schema without versions or sizes accepted")
	}
}

func TestLimits(t *testing.T) {
	l := Effective(Override{BytesOut: 5 * GB})
	if l.RequestsA != 100_000 || l.Hard(MetricRequestsA) != 1_000_000 || l.BytesOut != 5*GB || l.StoredBytes != GB {
		t.Fatalf("limits %+v", l)
	}
	p := Period{Counts: Counts{ClassA: 60_000, Deletes: 40_000, ClassB: 2_000_000, BytesOut: GB}, Stored: 11 * GB}
	for metric, want := range map[string]string{MetricRequestsA: LevelSoft, MetricRequestsB: LevelSoft, MetricBytesOut: LevelOK, MetricStored: LevelHard} {
		if got := Level(p.Value(metric), l, metric); got != want {
			t.Errorf("%s: %s, want %s", metric, got, want)
		}
	}
}

func TestOfflineGrantAccessLogAttribution(t *testing.T) {
	const grant = "1234567890abcdef1234567890abcdef"
	const record = "0000 bucket [25/Nov/2026:14:05:01 +0000] 192.0.2.1 - REQ REST.GET.OBJECT d-aaaaaaaaaaaaaaa/k \"GET /d-aaaaaaaaaaaaaaa/k HTTP/1.1\" 200 - 5 5 1 1 \"-\" \""
	input := record + OfflineGrantMarker + grant + "\" -\n" + record + "unmarked\" -\n"
	summary, err := ParseLog(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	hour := HourKey{"d-aaaaaaaaaaaaaaa", "2026-11-25T14:00:00Z"}
	marked := summary.GrantUsage[hour][grant]
	if marked.ClassB != 1 || marked.BytesOut != 5 || summary.Hours[hour].ClassB != 2 {
		t.Fatalf("unexpected grant attribution: %+v", summary)
	}
}

func TestInventorySeparatesAppFilesAssets(t *testing.T) {
	csvData := strings.Join([]string{
		`"b","d-aaaaaaaaaaaaaaa/files/abc123","v1","true","false","4096"`,
		`"b","d-aaaaaaaaaaaaaaa/files/def456","v1","true","false","8192"`,
		`"b","d-aaaaaaaaaaaaaaa/files/old789","v1","false","false","1024"`,
		`"b","d-aaaaaaaaaaaaaaa/files/del000","v2","true","true",""`,
		`"b","d-aaaaaaaaaaaaaaa/sites-drop/sqlite/0001/0001.ltx","v1","true","false","2048"`,
		`"b","d-aaaaaaaaaaaaaaa/sites-drop/enrollment","v1","true","false","32"`,
	}, "\n") + "\n"
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte(csvData))
	_ = w.Close()

	inv := NewInventory()
	if err := inv.AddFile(&gz, "Bucket, Key, VersionId, IsLatest, IsDeleteMarker, Size"); err != nil {
		t.Fatal(err)
	}
	got := inv.Apps["d-aaaaaaaaaaaaaaa"]
	if got == nil {
		t.Fatal("missing app summary")
	}
	// Total stored counts still include files/ for accurate S3 billing.
	if got.Objects != 4 || got.CurrentBytes != 4096+8192+2048+32 {
		t.Fatalf("unexpected total stored: %+v", got)
	}
	if got.NoncurrentBytes != 1024 || got.Versions != 5 {
		t.Fatalf("unexpected versions/noncurrent: %+v", got)
	}
	// Only current non-delete-marker objects under <app>/files/ count as assets.
	if got.AssetObjects != 2 || got.AssetBytes != 4096+8192 {
		t.Fatalf("unexpected asset breakdown: %+v", got)
	}
}

func TestInventoryStaleNoncurrentVersions(t *testing.T) {
	const schema = "Bucket, Key, VersionId, IsLatest, IsDeleteMarker, Size, LastModifiedDate, StorageClass, IsMultipartUploaded"
	shard1 := strings.Join([]string{
		// Created Dec 10, deleted Dec 19 (delete marker in shard2) -> noncurrent since Dec 19.
		`"b","d-aaaaaaaaaaaaaaa/sites-drop/sqlite/0001.ltx","v1","false","false","4096","2026-12-10T11:25:49.000Z","STANDARD","false"`,
		// Overwritten key: v1 (Dec 1) became noncurrent on Dec 5 (stale on Dec 25),
		// v2 (Dec 5) became noncurrent on Dec 24 (fresh on Dec 25).
		`"b","d-aaaaaaaaaaaaaaa/sites-drop/sqlite/overwritten.ltx","v1","false","false","1000","2026-12-01T10:00:00.000Z","STANDARD","false"`,
		`"b","d-aaaaaaaaaaaaaaa/sites-drop/sqlite/overwritten.ltx","v2","false","false","2000","2026-12-05T10:00:00.000Z","STANDARD","false"`,
		`"b","d-aaaaaaaaaaaaaaa/sites-drop/sqlite/overwritten.ltx","v3","true","false","3000","2026-12-24T10:00:00.000Z","STANDARD","false"`,
		// Already-stale deleted object: created Dec 10, deleted Dec 12 (13d old on Dec 25).
		`"b","d-aaaaaaaaaaaaaaa/sites-drop/sqlite/stale.ltx","v1","false","false","8192","2026-12-10T09:00:00.000Z","STANDARD","false"`,
		`"b","d-aaaaaaaaaaaaaaa/sites-drop/sqlite/stale.ltx","v2","true","true","","2026-12-12T09:00:00.000Z","",""`,
	}, "\n") + "\n"
	shard2 := strings.Join([]string{
		// Delete marker for 0001.ltx arrives in a separate shard.
		`"b","d-aaaaaaaaaaaaaaa/sites-drop/sqlite/0001.ltx","v2","true","true","","2026-12-19T09:33:29.000Z","",""`,
	}, "\n") + "\n"

	run := func(day string) *Stored {
		inv := NewInventory()
		for _, csvData := range []string{shard1, shard2} {
			var gz bytes.Buffer
			w := gzip.NewWriter(&gz)
			_, _ = w.Write([]byte(csvData))
			_ = w.Close()
			if err := inv.AddFile(&gz, schema); err != nil {
				t.Fatal(err)
			}
		}
		inv.FinalizeStaleNoncurrent(day, DefaultNoncurrentStaleAge)
		return inv.Apps["d-aaaaaaaaaaaaaaa"]
	}

	// On 2026-12-25 (cutoff 2026-12-16T00:00:00Z):
	// - 0001.ltx became noncurrent on Dec 19 (NOT stale yet despite Dec 10 creation date)
	// - overwritten.ltx v1 became noncurrent on Dec 5 (stale: 1000 B)
	// - overwritten.ltx v2 became noncurrent on Dec 24 (NOT stale)
	// - stale.ltx v1 became noncurrent on Dec 12 (stale: 8192 B)
	dec25 := run("2026-12-25")
	if dec25 == nil || dec25.StaleNoncurrentVersions != 2 || dec25.StaleNoncurrentBytes != 1000+8192 {
		t.Fatalf("2026-12-25 stale noncurrent = %+v, want versions=2 bytes=%d", dec25, 1000+8192)
	}

	// On 2026-12-29 (cutoff 2026-12-20T00:00:00Z):
	// - 0001.ltx (deleted Dec 19) has now passed NoncurrentDays(7)+2d grace and counts as stale too.
	dec29 := run("2026-12-29")
	if dec29 == nil || dec29.StaleNoncurrentVersions != 3 || dec29.StaleNoncurrentBytes != 1000+8192+4096 {
		t.Fatalf("2026-12-29 stale noncurrent = %+v, want versions=3 bytes=%d", dec29, 1000+8192+4096)
	}
}
