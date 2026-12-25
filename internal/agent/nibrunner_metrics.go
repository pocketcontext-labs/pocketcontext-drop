package agent

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const (
	// DefaultNibrunnerMetricsURL is NibRunner's loopback Prometheus endpoint.
	DefaultNibrunnerMetricsURL = "http://127.0.0.1:9100/metrics"
	nibrunnerMetricsTimeout    = 2 * time.Second
	nibrunnerMetricsMaxBytes   = 2 << 20 // 2 MiB safety cap
)

var nibrunnerMetricsClient = &http.Client{
	Timeout: nibrunnerMetricsTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// validateNibrunnerMetricsURL enforces loopback-only HTTP URLs so an agent
// configuration can never be used to probe non-local services.
func validateNibrunnerMetricsURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "off") || strings.EqualFold(raw, "false") || strings.EqualFold(raw, "none") {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("%s must be a loopback http:// URL or 'off'", EnvNibrunnerMetricsURL)
	}
	host := u.Hostname()
	if host != "localhost" {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return "", fmt.Errorf("%s must point to loopback (127.0.0.1, ::1, or localhost)", EnvNibrunnerMetricsURL)
		}
	}
	return u.String(), nil
}

// scrapeNibrunnerMetrics fetches NibRunner's local Prometheus exposition page
// and extracts only the bounded host-capacity and refusal counters. Returns nil
// silently when disabled or unreachable so heartbeats are never blocked.
func scrapeNibrunnerMetrics(ctx context.Context, endpoint string) *dropapi.HostMetrics {
	if endpoint == "" {
		return nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, nibrunnerMetricsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil
	}
	resp, err := nibrunnerMetricsClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	return parseNibrunnerMetrics(io.LimitReader(resp.Body, nibrunnerMetricsMaxBytes))
}

// parseNibrunnerMetrics parses NibRunner's Prometheus text exposition format
// and extracts only our allowlisted numeric host capacity/refusal series.
func parseNibrunnerMetrics(r io.Reader) *dropapi.HostMetrics {
	var out dropapi.HostMetrics
	var found bool
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 16*1024), 256*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, labels, val, ok := parsePromSample(line)
		if !ok {
			continue
		}
		switch name {
		case "nibrunner_slots":
			switch labels["of"] {
			case "used":
				out.SlotsUsed = int(val)
				found = true
			case "total":
				out.SlotsTotal = int(val)
				found = true
			}
		case "nibrunner_host_memory_available_bytes":
			mib := int64(val) / (1024 * 1024)
			out.MemoryAvailableMiB = &mib
			found = true
		case "nibrunner_wake_refusals_total":
			if labels["reason"] == "no_room" {
				out.WakeRefusalsNoRoom = int64(val)
				found = true
			}
		case "nibrunner_start_refusals_total":
			if labels["reason"] == "no_room" {
				out.StartRefusalsNoRoom = int64(val)
				found = true
			}
		}
	}
	if !found || !out.Valid() {
		return nil
	}
	return &out
}

// parsePromSample parses a single Prometheus text sample line of the form
// `metric_name{k="v",...} 123 [timestamp]` or `metric_name 123 [timestamp]`.
func parsePromSample(line string) (name string, labels map[string]string, value float64, ok bool) {
	// Fast prefix filter so we skip 99% of lines with zero allocations.
	if !strings.HasPrefix(line, "nibrunner_slots") &&
		!strings.HasPrefix(line, "nibrunner_host_memory_available_bytes") &&
		!strings.HasPrefix(line, "nibrunner_wake_refusals_total") &&
		!strings.HasPrefix(line, "nibrunner_start_refusals_total") {
		return "", nil, 0, false
	}
	var rest string
	if idx := strings.IndexByte(line, '{'); idx >= 0 {
		end := strings.IndexByte(line[idx:], '}')
		if end < 0 {
			return "", nil, 0, false
		}
		name = line[:idx]
		rawLabels := line[idx+1 : idx+end]
		rest = strings.TrimSpace(line[idx+end+1:])
		labels = parsePromLabels(rawLabels)
	} else {
		sp := strings.IndexAny(line, " \t")
		if sp <= 0 {
			return "", nil, 0, false
		}
		name = line[:sp]
		rest = strings.TrimSpace(line[sp+1:])
	}
	if rest == "" {
		return "", nil, 0, false
	}
	// Strip optional trailing timestamp.
	if sp := strings.IndexAny(rest, " \t"); sp > 0 {
		rest = rest[:sp]
	}
	v, err := strconv.ParseFloat(rest, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return "", nil, 0, false
	}
	return name, labels, v, true
}

func parsePromLabels(raw string) map[string]string {
	out := map[string]string{}
	for raw != "" {
		raw = strings.TrimLeft(raw, ", \t")
		if raw == "" {
			break
		}
		eq := strings.IndexByte(raw, '=')
		if eq <= 0 || eq+1 >= len(raw) || raw[eq+1] != '"' {
			break
		}
		key := strings.TrimSpace(raw[:eq])
		raw = raw[eq+2:]
		var sb strings.Builder
		closed := false
		for i := 0; i < len(raw); i++ {
			if raw[i] == '\\' && i+1 < len(raw) {
				i++
				sb.WriteByte(raw[i])
				continue
			}
			if raw[i] == '"' {
				raw = raw[i+1:]
				closed = true
				break
			}
			sb.WriteByte(raw[i])
		}
		if !closed {
			break
		}
		out[key] = sb.String()
	}
	return out
}
