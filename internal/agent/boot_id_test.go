package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadBootIDFile(t *testing.T) {
	dir := t.TempDir()

	validPath := filepath.Join(dir, "boot_id")
	if err := os.WriteFile(validPath, []byte("4e028821-b2e4-4d05-9fff-347444492644\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readBootIDFile(validPath); got != "4e028821-b2e4-4d05-9fff-347444492644" {
		t.Fatalf("readBootIDFile(valid) = %q, want UUID", got)
	}

	if got := readBootIDFile(filepath.Join(dir, "missing")); got != "" {
		t.Fatalf("readBootIDFile(missing) = %q, want empty", got)
	}

	invalidPath := filepath.Join(dir, "invalid")
	if err := os.WriteFile(invalidPath, []byte("not a valid boot id with spaces\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readBootIDFile(invalidPath); got != "" {
		t.Fatalf("readBootIDFile(invalid) = %q, want empty", got)
	}
}
