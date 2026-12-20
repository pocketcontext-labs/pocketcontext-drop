package agent

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const maxRuntimeMetricsReadBytes = 2 << 20 // 2 MiB safety cap per scan

type runtimeMetricsFileState struct {
	inode            uint64
	offset           int64
	deploymentID     string
	seq              int64
	litestreamErrors int64
	sqliteErrors     int64
	panics           int64
}

// runtimeMetricsCollector scans NibRunner's per-app <appId>.jsonl stdout/stderr
// logs on the host and exports strictly numeric runtime error counters
// (Litestream errors, SQLite corruption/full errors, and Go panics). It never
// stores or transmits raw log lines, paths, or tenant data, and adds zero
// memory overhead inside the 256 MiB guest microVM.
type runtimeMetricsCollector struct {
	mu        sync.Mutex
	startedAt time.Time
	apps      map[string]*runtimeMetricsFileState
}

func newRuntimeMetricsCollector(startedAt time.Time) *runtimeMetricsCollector {
	return &runtimeMetricsCollector{
		startedAt: startedAt.UTC(),
		apps:      map[string]*runtimeMetricsFileState{},
	}
}

func classifyRuntimeLogLine(text string) (litestreamErr, sqliteErr, panicErr bool) {
	if text == "" {
		return false, false, false
	}
	lower := strings.ToLower(text)
	// Litestream v0.5 slog format: `time=... level=ERROR msg=...` (or prefix `litestream:`)
	if (strings.Contains(lower, "level=error") && (strings.Contains(lower, "litestream") || strings.Contains(lower, "ltx") || strings.Contains(lower, "compaction") || strings.Contains(lower, "replica") || strings.Contains(lower, "sync") || strings.Contains(lower, "baddigest"))) ||
		(strings.Contains(lower, "litestream") && (strings.Contains(lower, "level=error") || strings.Contains(lower, "failed to sync") || strings.Contains(lower, "compact") && strings.Contains(lower, "error"))) {
		litestreamErr = true
	}
	if strings.Contains(lower, "sqlite_corrupt") ||
		strings.Contains(lower, "sqlite_notadb") ||
		strings.Contains(lower, "sqlite_full") ||
		strings.Contains(lower, "database disk image is malformed") {
		sqliteErr = true
	}
	if strings.Contains(text, "panic:") || strings.Contains(lower, "fatal error:") {
		panicErr = true
	}
	return litestreamErr, sqliteErr, panicErr
}

func (c *runtimeMetricsCollector) Read(logsDir, appID, deploymentID string) *dropapi.AppRuntimeMetrics {
	if c == nil || !appspec.AppIDPattern.MatchString(appID) || !appspec.DeploymentIDOK(appID, deploymentID) {
		return nil
	}
	path := filepath.Join(logsDir, appID+".jsonl")
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	var inode uint64
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		inode = st.Ino
	}
	size := info.Size()

	c.mu.Lock()
	defer c.mu.Unlock()
	cur := c.apps[appID]
	firstSeen := cur == nil
	if cur == nil || cur.deploymentID != deploymentID {
		cur = &runtimeMetricsFileState{
			inode:        inode,
			deploymentID: deploymentID,
		}
		c.apps[appID] = cur
	}
	if inode != cur.inode || size < cur.offset {
		cur.inode = inode
		cur.offset = 0
	}
	if firstSeen && !c.startedAt.IsZero() && info.ModTime().Before(c.startedAt.Add(-2*time.Minute)) {
		// Sleeping/idle app whose log file hasn't been written since before
		// this agent started: advance to EOF without replaying historical errors.
		cur.offset = size
		return nil
	}
	if size > cur.offset {
		start := cur.offset
		if size-start > maxRuntimeMetricsReadBytes {
			start = size - maxRuntimeMetricsReadBytes
		}
		data, err := io.ReadAll(io.NewSectionReader(file, start, size-start))
		if err == nil && len(data) > 0 {
			lastNL := bytes.LastIndexByte(data, '\n')
			if lastNL >= 0 {
				chunk := data[:lastNL]
				cur.offset = start + int64(lastNL+1)
				var added int64
				for _, line := range bytes.Split(chunk, []byte{'\n'}) {
					line = bytes.TrimSpace(line)
					if len(line) == 0 {
						continue
					}
					var entry struct {
						ObservedAt   string `json:"observedAt"`
						At           string `json:"at"`
						AppID        string `json:"appId"`
						DeploymentID string `json:"deploymentId"`
						Kind         string `json:"kind"`
						Stream       string `json:"stream"`
						Text         string `json:"text"`
					}
					if json.Unmarshal(line, &entry) != nil || entry.AppID != appID || entry.DeploymentID != deploymentID {
						continue
					}
					if entry.Kind != "data" || (entry.Stream != "stdout" && entry.Stream != "stderr") {
						continue
					}
					if firstSeen && !c.startedAt.IsZero() {
						rawTS := entry.ObservedAt
						if rawTS == "" {
							rawTS = entry.At
						}
						ts, err := time.Parse(time.RFC3339Nano, rawTS)
						if err != nil || ts.Before(c.startedAt.Add(-2*time.Minute)) {
							continue
						}
					}
					ls, sq, pn := classifyRuntimeLogLine(entry.Text)
					if ls {
						cur.litestreamErrors++
						added++
					}
					if sq {
						cur.sqliteErrors++
						added++
					}
					if pn {
						cur.panics++
						added++
					}
				}
				if added > 0 {
					cur.seq++
				}
			}
		}
	}
	if cur.litestreamErrors == 0 && cur.sqliteErrors == 0 && cur.panics == 0 {
		return nil
	}
	return &dropapi.AppRuntimeMetrics{
		DeploymentID:     cur.deploymentID,
		Seq:              cur.seq,
		LitestreamErrors: cur.litestreamErrors,
		SQLiteErrors:     cur.sqliteErrors,
		Panics:           cur.panics,
	}
}
