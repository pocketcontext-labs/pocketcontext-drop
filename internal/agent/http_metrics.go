package agent

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const maxHTTPMetricsReadBytes = 2 << 20 // 2 MiB safety cap per scan

type httpMetricsFileState struct {
	inode        uint64
	offset       int64
	deploymentID string
	seq          int64
	total        int64
	status4xx    int64
	status5xx    int64
	status50234  int64
}

// httpMetricsCollector aggregates purely numeric HTTP status counters from
// NibRunner's per-app <appId>.http.jsonl logs. It never parses or transmits
// request paths, query strings, IP addresses, or payloads.
type httpMetricsCollector struct {
	mu        sync.Mutex
	startedAt time.Time
	apps      map[string]*httpMetricsFileState
}

func newHTTPMetricsCollector(startedAt time.Time) *httpMetricsCollector {
	return &httpMetricsCollector{
		startedAt: startedAt.UTC(),
		apps:      map[string]*httpMetricsFileState{},
	}
}

func (c *httpMetricsCollector) Read(logsDir, appID, deploymentID string) *dropapi.AppHTTPMetrics {
	if c == nil || !appspec.AppIDPattern.MatchString(appID) || !appspec.DeploymentIDOK(appID, deploymentID) {
		return nil
	}
	path := filepath.Join(logsDir, appID+".http.jsonl")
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
		cur = &httpMetricsFileState{
			inode:        inode,
			deploymentID: deploymentID,
		}
		c.apps[appID] = cur
	}
	if inode != cur.inode || size < cur.offset {
		cur.inode = inode
		cur.offset = 0
	}
	if size > cur.offset {
		start := cur.offset
		if size-start > maxHTTPMetricsReadBytes {
			start = size - maxHTTPMetricsReadBytes
		}
		data, err := io.ReadAll(io.NewSectionReader(file, start, size-start))
		if err == nil && len(data) > 0 {
			// Only advance past the last complete newline so partial lines are
			// read on the next pass.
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
					var rec struct {
						At           string `json:"at"`
						Status       int    `json:"status"`
						DeploymentID string `json:"deploymentId"`
					}
					if json.Unmarshal(line, &rec) != nil || rec.DeploymentID != deploymentID || rec.Status < 100 || rec.Status > 599 {
						continue
					}
					if firstSeen && !c.startedAt.IsZero() && rec.At != "" {
						if ts, err := time.Parse(time.RFC3339Nano, rec.At); err == nil && ts.Before(c.startedAt.Add(-2*time.Minute)) {
							continue
						}
					}
					added++
					cur.total++
					switch {
					case rec.Status >= 500:
						cur.status5xx++
						if rec.Status == 502 || rec.Status == 503 || rec.Status == 504 {
							cur.status50234++
						}
					case rec.Status >= 400:
						cur.status4xx++
					}
				}
				if added > 0 {
					cur.seq++
				}
			}
		}
	}
	if cur.total == 0 {
		return nil
	}
	return &dropapi.AppHTTPMetrics{
		DeploymentID:      cur.deploymentID,
		Seq:               cur.seq,
		Total:             cur.total,
		Status4xx:         cur.status4xx,
		Status5xx:         cur.status5xx,
		Status502_503_504: cur.status50234,
	}
}
