package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRuntimeMetricsCollectorCountsAndPrivacy(t *testing.T) {
	dir := t.TempDir()
	appID := "d-0123456789abcde"
	dep := appID + "-dep-1"
	now := time.Now().UTC()
	oldTs := now.Add(-10 * time.Minute).Format(time.RFC3339Nano)
	curTs := now.Add(time.Second).Format(time.RFC3339Nano)

	logPath := filepath.Join(dir, appID+".jsonl")
	lines := "" +
		// Historical line before agent start using NibRunner's observedAt -> ignored on first scan.
		fmt.Sprintf(`{"observedAt":%q,"appId":%q,"deploymentId":%q,"kind":"data","stream":"stderr","text":"time=2026-12-18 level=ERROR msg=\"retention enforcement failed\" error=\"api error BadDigest\""}`+"\n", oldTs, appID, dep) +
		// Historical line using legacy `at` -> ignored on first scan.
		fmt.Sprintf(`{"at":%q,"appId":%q,"deploymentId":%q,"kind":"data","stream":"stderr","text":"time=2026-12-19 level=ERROR msg=\"litestream compaction failed\""}`+"\n", oldTs, appID, dep) +
		// Line without timestamp on first scan -> ignored rather than replaying unknown history.
		fmt.Sprintf(`{"appId":%q,"deploymentId":%q,"kind":"data","stream":"stderr","text":"time=2026-12-18 level=ERROR msg=\"litestream sync failed\""}`+"\n", appID, dep) +
		// Different deployment -> ignored.
		fmt.Sprintf(`{"observedAt":%q,"appId":%q,"deploymentId":%q,"kind":"data","stream":"stderr","text":"panic: wrong deployment"}`+"\n", curTs, appID, appID+"-dep-99") +
		// Current Litestream error -> counted.
		fmt.Sprintf(`{"observedAt":%q,"appId":%q,"deploymentId":%q,"kind":"data","stream":"stderr","text":"time=2026-12-19 level=ERROR msg=\"compaction failed\" err=\"BadDigest\""}`+"\n", curTs, appID, dep) +
		// Normal info log -> ignored.
		fmt.Sprintf(`{"observedAt":%q,"appId":%q,"deploymentId":%q,"kind":"data","stream":"stdout","text":"HTTP 200 GET /"}`+"\n", curTs, appID, dep) +
		// SQLite corrupt error -> counted.
		fmt.Sprintf(`{"observedAt":%q,"appId":%q,"deploymentId":%q,"kind":"data","stream":"stderr","text":"SQLITE_CORRUPT: database disk image is malformed"}`+"\n", curTs, appID, dep) +
		// Panic -> counted.
		fmt.Sprintf(`{"observedAt":%q,"appId":%q,"deploymentId":%q,"kind":"data","stream":"stderr","text":"panic: runtime error: invalid memory address"}`+"\n", curTs, appID, dep)

	if err := os.WriteFile(logPath, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	c := newRuntimeMetricsCollector(now)
	m := c.Read(dir, appID, dep)
	if m == nil {
		t.Fatal("expected non-nil runtime metrics")
	}
	if m.Seq != 1 || m.LitestreamErrors != 1 || m.SQLiteErrors != 1 || m.Panics != 1 {
		t.Fatalf("unexpected first metrics: %+v", m)
	}

	// Re-reading without new lines must not bump seq or double-count.
	m2 := c.Read(dir, appID, dep)
	if m2.Seq != 1 || m2.LitestreamErrors != 1 {
		t.Fatalf("unexpected repeat metrics: %+v", m2)
	}

	// Appending another Litestream error bumps seq and counter.
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(f, `{"observedAt":%q,"appId":%q,"deploymentId":%q,"kind":"data","stream":"stderr","text":"litestream: level=ERROR msg=\"ltx delete failed\""}`+"\n", curTs, appID, dep)
	_ = f.Close()

	m3 := c.Read(dir, appID, dep)
	if m3.Seq != 2 || m3.LitestreamErrors != 2 || m3.SQLiteErrors != 1 || m3.Panics != 1 {
		t.Fatalf("unexpected incremental metrics: %+v", m3)
	}

	// Old file mtime fast-forwards to EOF without replaying historical errors.
	staleApp := "d-fedcba987654321"
	staleDep := staleApp + "-dep-1"
	stalePath := filepath.Join(dir, staleApp+".jsonl")
	staleLine := fmt.Sprintf(`{"observedAt":%q,"appId":%q,"deploymentId":%q,"kind":"data","stream":"stderr","text":"time=2026-12-18 level=ERROR msg=\"litestream compaction failed\""}`+"\n", oldTs, staleApp, staleDep)
	if err := os.WriteFile(stalePath, []byte(staleLine), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := now.Add(-1 * time.Hour)
	if err := os.Chtimes(stalePath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	staleCollector := newRuntimeMetricsCollector(now)
	if got := staleCollector.Read(dir, staleApp, staleDep); got != nil {
		t.Fatalf("expected nil for stale pre-start log file, got %+v", got)
	}

	// Symlink refusal.
	symDir := t.TempDir()
	_ = os.Symlink(logPath, filepath.Join(symDir, appID+".jsonl"))
	if got := newRuntimeMetricsCollector(now).Read(symDir, appID, dep); got != nil {
		t.Fatalf("expected nil on symlink, got %+v", got)
	}
}
