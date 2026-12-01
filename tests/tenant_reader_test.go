package tests

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

// TestTenantReader exercises the built reader against the hosted public router.
func TestTenantReader(t *testing.T) {
	if os.Getenv("DROP_TEST_BROWSER") != "1" {
		t.Skip("set DROP_TEST_BROWSER=1 with the built reader and Playwright installed")
	}
	root := droptest.Root(t)
	h := droptest.NewHosted(t, droptest.Options{ReaderDir: filepath.Join(root, "ui", "dist"), ProbeSocket: droptest.StartManifestProbe(t)})
	admin := h.Token(h.Owner())
	_, _, nodeToken := h.Node("tenant-node", "host-tenant")
	h.MustOp(admin, "node.set_pool", map[string]any{"node": "tenant-node", "pool": "shared"})
	reportBody, _ := json.Marshal(map[string]any{
		"schema": "drop.report/v1", "hostId": "host-tenant", "agentVersion": "0.1.0", "desiredSeq": 0, "acceptedRevision": "",
		"nibrunner": map[string]any{
			"state": "ready", "reportedAt": "2026-11-20T10:00:00Z",
			"capacity":    map[string]any{"vcpuCount": 8, "memoryMib": 16384, "cacheBytes": 1073741824},
			"allocatable": map[string]any{"vcpuCount": 8, "memoryMib": 16384, "cacheBytes": 1073741824},
			"versions":    map[string]any{"agent": "0.1", "customPublicIngress": true, "cpuQuarterQuota": true},
		},
		"apps": []any{},
	})
	if w := h.Request(http.MethodPost, "/api/drop/agent/report", nodeToken, string(reportBody)); w.Code != http.StatusOK {
		t.Fatalf("node report: %d %s", w.Code, w.Body)
	}
	type tenant struct {
		Token string `json:"token"`
		ID    string `json:"id"`
		App   string `json:"app"`
		Name  string `json:"name"`
	}
	var tenants []tenant
	for i, name := range []string{"first-tenant", "second-tenant"} {
		user, token := h.User(name+"@example.test", "developer")
		link := h.MustOp(token, "developer.build_upload", nil)
		up := h.Upload(link["path"].(string), droptest.ELF(4096, byte(i+1)))
		if up.Code != http.StatusOK {
			t.Fatalf("build upload: %d %s", up.Code, up.Body)
		}
		var info struct {
			SHA256 string `json:"sha256"`
		}
		if err := json.Unmarshal(up.Body.Bytes(), &info); err != nil {
			t.Fatal(err)
		}
		created := h.MustOp(token, "developer.build_create", map[string]any{"sha256": info.SHA256, "name": name, "multiplier": 1})
		app := created["app"].(map[string]any)
		tenants = append(tenants, tenant{token, user.Id, app["id"].(string), name})
	}

	// Translate the loopback test origin to the synthetic hosted origin.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") == "http://"+r.Host {
			r.Header.Set("Origin", "https://"+droptest.Domain)
		}
		r.Host = droptest.Domain
		h.Server.Public().ServeHTTP(w, r)
	}))
	defer server.Close()
	input, err := json.Marshal(tenants)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", filepath.Join(root, "tests", "tenant_reader.mjs"), server.URL)
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}
