package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeveloperLogTailFilteringRedactionAndBounds(t *testing.T) {
	dir := t.TempDir()
	appID := "d-abcdefghijklmno"
	dep := appID + "-dep-3"
	otherDep := appID + "-dep-2"

	lines := []map[string]any{
		{"appId": appID, "deploymentId": otherDep, "kind": "data", "stream": "stderr", "text": "stale deployment error"},
		{"appId": appID, "deploymentId": dep, "kind": "cron", "stream": "stdout", "text": "cron must be ignored"},
		{"appId": appID, "deploymentId": dep, "kind": "data", "stream": "stdout", "text": "listening on :8080\x00"},
		{"appId": appID, "deploymentId": dep, "kind": "data", "stream": "stderr", "text": "token=super-secret-value-99 failed\n"},
	}
	var buf strings.Builder
	for _, l := range lines {
		b, _ := json.Marshal(l)
		buf.Write(b)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, appID+".jsonl"), []byte(buf.String()), 0600); err != nil {
		t.Fatal(err)
	}

	got := developerLogTail(dir, appID, dep, []string{"super-secret-value-99"})
	if strings.Contains(got, "stale deployment error") {
		t.Fatalf("included stale deployment: %q", got)
	}
	if strings.Contains(got, "cron must be ignored") {
		t.Fatalf("included non-data log: %q", got)
	}
	if strings.Contains(got, "super-secret-value-99") {
		t.Fatalf("leaked secret value in log tail: %q", got)
	}
	if !strings.Contains(got, "stdout: listening on :8080") || !strings.Contains(got, "stderr: token=[redacted] failed") {
		t.Fatalf("unexpected log tail: %q", got)
	}

	// Symlinks must be refused.
	symDir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, appID+".jsonl"), filepath.Join(symDir, appID+".jsonl")); err != nil {
		t.Fatal(err)
	}
	if s := developerLogTail(symDir, appID, dep, nil); s != "" {
		t.Fatalf("expected symlink refusal, got %q", s)
	}

	// Output is bounded to 1024 bytes.
	bigLine, _ := json.Marshal(map[string]any{
		"appId": appID, "deploymentId": dep, "kind": "data", "stream": "stderr",
		"text": strings.Repeat("x", 2048),
	})
	if err := os.WriteFile(filepath.Join(dir, appID+".jsonl"), append(bigLine, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	bounded := developerLogTail(dir, appID, dep, nil)
	if len(bounded) > 1024 || len(bounded) == 0 {
		t.Fatalf("expected 1..1024 bytes, got %d", len(bounded))
	}
}
