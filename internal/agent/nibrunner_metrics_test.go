package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateNibrunnerMetricsURL(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"off", ""},
		{"false", ""},
		{"none", ""},
		{"http://127.0.0.1:9100/metrics", "http://127.0.0.1:9100/metrics"},
		{"http://localhost:9100/metrics", "http://localhost:9100/metrics"},
		{"http://[::1]:9100/metrics", "http://[::1]:9100/metrics"},
	}
	for _, tc := range valid {
		got, err := validateNibrunnerMetricsURL(tc.in)
		if err != nil {
			t.Fatalf("validateNibrunnerMetricsURL(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("validateNibrunnerMetricsURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"https://127.0.0.1:9100/metrics",
		"http://169.254.169.254/latest/meta-data",
		"http://10.0.0.1:9100/metrics",
		"http://example.com/metrics",
		"http://user:pass@127.0.0.1:9100/metrics",
	}
	for _, raw := range invalid {
		if _, err := validateNibrunnerMetricsURL(raw); err == nil {
			t.Fatalf("validateNibrunnerMetricsURL(%q) succeeded, want error", raw)
		}
	}
}

func TestParseAndScrapeNibrunnerMetrics(t *testing.T) {
	const sample = `# HELP nibrunner_slots Slots on this host
# TYPE nibrunner_slots gauge
nibrunner_slots{of="used"} 24
nibrunner_slots{of="total"} 500
# HELP nibrunner_host_memory_available_bytes Kernel available memory
# TYPE nibrunner_host_memory_available_bytes gauge
nibrunner_host_memory_available_bytes 53687091200
# HELP nibrunner_wake_refusals_total Wakes refused
# TYPE nibrunner_wake_refusals_total counter
nibrunner_wake_refusals_total{reason="no_room"} 3
nibrunner_wake_refusals_total{reason="never_answered"} 9
# HELP nibrunner_start_refusals_total Starts refused
# TYPE nibrunner_start_refusals_total counter
nibrunner_start_refusals_total{reason="no_room"} 1
nibrunner_start_refusals_total{reason="not_isolated"} 4
nibrunner_app_memory_used_bytes{app="d-secretapp123456"} 999999
`
	m := parseNibrunnerMetrics(strings.NewReader(sample))
	if m == nil {
		t.Fatal("expected parsed HostMetrics, got nil")
	}
	if m.SlotsUsed != 24 || m.SlotsTotal != 500 {
		t.Fatalf("slots = %d/%d, want 24/500", m.SlotsUsed, m.SlotsTotal)
	}
	if m.MemoryAvailableMiB == nil || *m.MemoryAvailableMiB != 51200 {
		t.Fatalf("memoryAvailableMiB = %v, want 51200", m.MemoryAvailableMiB)
	}
	if m.WakeRefusalsNoRoom != 3 || m.StartRefusalsNoRoom != 1 {
		t.Fatalf("refusals = wake:%d start:%d, want wake:3 start:1", m.WakeRefusalsNoRoom, m.StartRefusalsNoRoom)
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(sample))
	}))
	defer ts.Close()

	got := scrapeNibrunnerMetrics(context.Background(), ts.URL)
	if got == nil || got.SlotsTotal != 500 || got.WakeRefusalsNoRoom != 3 {
		t.Fatalf("scrapeNibrunnerMetrics got %+v, want slotsTotal=500 wakeRefusalsNoRoom=3", got)
	}

	// Non-200 or unreachable fails silently (nil).
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer errSrv.Close()
	if got := scrapeNibrunnerMetrics(context.Background(), errSrv.URL); got != nil {
		t.Fatalf("expected nil on HTTP 500, got %+v", got)
	}
	if got := scrapeNibrunnerMetrics(context.Background(), ""); got != nil {
		t.Fatalf("expected nil when endpoint disabled, got %+v", got)
	}
}
