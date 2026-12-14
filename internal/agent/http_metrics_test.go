package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHTTPMetricsCollectorCountsAndRotates(t *testing.T) {
	dir := t.TempDir()
	appID := "d-aaaaaaaaaaaaaaa"
	dep := appID + "-dep-1"
	now := time.Now().UTC()
	col := newHTTPMetricsCollector(now)

	logPath := filepath.Join(dir, appID+".http.jsonl")
	oldTS := now.Add(-10 * time.Minute).Format(time.RFC3339Nano)
	freshTS := now.Add(5 * time.Second).Format(time.RFC3339Nano)

	initial := fmt.Sprintf(
		`{"at":%q,"method":"GET","path":"/old","status":500,"durationMicros":100,"deploymentId":%q}`+"\n"+
			`{"at":%q,"method":"GET","path":"/ok","status":200,"durationMicros":120,"deploymentId":%q}`+"\n"+
			`{"at":%q,"method":"POST","path":"/bad","status":404,"durationMicros":80,"deploymentId":%q}`+"\n"+
			`{"at":%q,"method":"POST","path":"/boom","status":502,"durationMicros":300,"deploymentId":%q}`+"\n"+
			`{"at":%q,"method":"GET","path":"/other-dep","status":500,"durationMicros":10,"deploymentId":"%s-dep-99"}`+"\n",
		oldTS, dep, freshTS, dep, freshTS, dep, freshTS, dep, freshTS, appID,
	)
	if err := os.WriteFile(logPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	got := col.Read(dir, appID, dep)
	if got == nil {
		t.Fatal("expected metrics")
	}
	if got.Total != 3 || got.Status4xx != 1 || got.Status5xx != 1 || got.Status502_503_504 != 1 || got.Seq != 1 {
		t.Fatalf("unexpected initial metrics: %+v", got)
	}

	// Appending another 500 increments monotonically.
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(f, `{"at":%q,"method":"GET","path":"/crash","status":500,"durationMicros":90,"deploymentId":%q}`+"\n", freshTS, dep)
	_ = f.Close()

	got2 := col.Read(dir, appID, dep)
	if got2.Total != 4 || got2.Status5xx != 2 || got2.Status502_503_504 != 1 || got2.Seq != 2 {
		t.Fatalf("unexpected appended metrics: %+v", got2)
	}

	// Simulate file rotation (replace with new inode).
	rotated := filepath.Join(dir, appID+".http.jsonl.new")
	if err := os.WriteFile(rotated, []byte(fmt.Sprintf(`{"at":%q,"method":"GET","path":"/post-rot","status":503,"durationMicros":40,"deploymentId":%q}`+"\n", freshTS, dep)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(rotated, logPath); err != nil {
		t.Fatal(err)
	}
	got3 := col.Read(dir, appID, dep)
	if got3.Total != 5 || got3.Status5xx != 3 || got3.Status502_503_504 != 2 || got3.Seq != 3 {
		t.Fatalf("unexpected rotated metrics: %+v", got3)
	}

	// Symlink must be refused.
	symDir := t.TempDir()
	if err := os.Symlink(logPath, filepath.Join(symDir, appID+".http.jsonl")); err != nil {
		t.Fatal(err)
	}
	if s := newHTTPMetricsCollector(now).Read(symDir, appID, dep); s != nil {
		t.Fatalf("expected nil for symlinked http log, got %+v", s)
	}
}
