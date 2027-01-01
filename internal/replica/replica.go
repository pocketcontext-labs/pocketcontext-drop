// Package replica is the control plane's optional durability barrier: it
// waits until the Litestream process that follows core's private working
// database has uploaded every commit made before the call, so the server can
// hold back an external effect (an SSM delete, an S3 purge, an email, an
// answer an agent or person acts on) until a restore from the replica would
// still contain the change that caused it.
//
// The barrier talks to Litestream's control socket directly, with the
// standard library's HTTP client over a Unix socket. The protocol is the one
// `litestream sync -wait -socket SOCK DB` speaks in Litestream 0.5.18
// (cmd/litestream/sync.go and server.go there):
//
//	POST http://localhost/sync
//	Content-Type: application/json
//	{"path": "<database path as configured>", "wait": true, "timeout": <seconds>}
//
//	200 {"status": "synced"|"no_change", "path": ..., "txid": N, "replicated_txid": M}
//	4xx/5xx {"error": "...", "details": ...}
//
// With wait, Litestream converts the WAL into its own transaction files
// (db.Sync) and then uploads everything up to that position (Replica.Sync)
// before it answers; "no_change" only means no new WAL frames were found,
// and the upload still ran. The barrier also requires replicated_txid >= txid.
// A 404 means Litestream does not follow that path; a 409 that the database is
// not open yet. Any answer other than 200 with those fields is a failure.
//
// This is Litestream's documented control API in 0.5.x but not a versioned
// wire contract: a Litestream upgrade must be checked against it (the
// operator test deploy/drop-ax41/test-control-replica.py exercises it).
package replica

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// DefaultTimeout bounds one wait when the configuration names none.
const DefaultTimeout = 5 * time.Second

// transientRetryDelay pauses between retries when the Litestream Unix socket
// is not listening yet or reports 409 while opening the database (for example
// during a drop.service + drop-control-litestream.service restart).
const transientRetryDelay = 100 * time.Millisecond

// Barrier waits until the replica holds every commit made before Wait was
// called. Wait never runs inside a database transaction.
type Barrier interface {
	Wait(ctx context.Context) error
}

// ErrUnavailable wraps every failure of a wait: Litestream unreachable or
// failing, the database unknown to it, or the timeout.
var ErrUnavailable = errors.New("control-plane replica unavailable")

// Socket is the Litestream control-socket barrier. Concurrent waiters share
// one sync request: a waiter joins the next request that has not started yet,
// so the request that releases it always starts after the waiter's commit.
type Socket struct {
	socket  string
	timeout time.Duration
	expect  string
	client  *http.Client

	mu      sync.Mutex
	path    string
	next    *round
	running bool
	// Requests counts sync requests sent (tests check coalescing).
	requests int
}

type round struct {
	done chan struct{}
	err  error
}

// NewSocket returns a barrier that asks the Litestream control socket at
// socket. timeout bounds one wait (DefaultTimeout when zero). expect, when
// not empty, is the database path Litestream is configured with
// (DROP_CONTROL_LIVE_DB); BindPath refuses another path.
func NewSocket(socket string, timeout time.Duration, expect string) *Socket {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	s := &Socket{socket: socket, timeout: timeout, expect: expect}
	s.client = &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives: true,
		},
	}
	return s
}

// Timeout is the longest one wait takes.
func (s *Socket) Timeout() time.Duration { return s.timeout }

// BindPath sets the database path sent to Litestream: core's private working
// database, known once the server has its project. A path that differs from
// the expected one is refused, because Litestream would answer every wait
// with "database not found".
func (s *Socket) BindPath(path string) error {
	clean := filepath.Clean(path)
	if s.expect != "" && filepath.Clean(s.expect) != clean {
		return fmt.Errorf("DROP_CONTROL_LIVE_DB is %s but the server's working database is %s", s.expect, clean)
	}
	s.mu.Lock()
	s.path = clean
	s.mu.Unlock()
	return nil
}

// Requests reports how many sync requests the barrier has sent.
func (s *Socket) Requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// Wait returns nil once Litestream has uploaded every commit made before the
// call, or an error wrapping ErrUnavailable after at most the timeout.
func (s *Socket) Wait(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	s.mu.Lock()
	if s.next == nil {
		s.next = &round{done: make(chan struct{})}
	}
	r := s.next
	if !s.running {
		s.running = true
		go s.loop()
	}
	s.mu.Unlock()
	select {
	case <-r.done:
		return r.err
	case <-ctx.Done():
		return fmt.Errorf("%w: %v", ErrUnavailable, ctx.Err())
	}
}

// loop sends one request per round until no waiter is left.
func (s *Socket) loop() {
	for {
		s.mu.Lock()
		r := s.next
		if r == nil {
			s.running = false
			s.mu.Unlock()
			return
		}
		s.next = nil
		s.requests++
		path := s.path
		s.mu.Unlock()
		r.err = s.sync(path)
		close(r.done)
	}
}

type syncRequest struct {
	Path    string `json:"path"`
	Wait    bool   `json:"wait"`
	Timeout int    `json:"timeout"`
}

type syncResponse struct {
	Status         string  `json:"status"`
	TXID           *uint64 `json:"txid"`
	ReplicatedTXID *uint64 `json:"replicated_txid"`
}

type errorResponse struct {
	Error string `json:"error"`
}

func (s *Socket) sync(path string) error {
	if path == "" {
		return fmt.Errorf("%w: no database path bound", ErrUnavailable)
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	for {
		err, retryable := s.syncOnce(ctx, deadline, path)
		if err == nil || !retryable {
			return err
		}
		if time.Until(deadline) <= transientRetryDelay {
			return err
		}
		timer := time.NewTimer(transientRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
	}
}

func (s *Socket) syncOnce(ctx context.Context, deadline time.Time, path string) (error, bool) {
	remaining := time.Until(deadline)
	seconds := max(int((remaining+time.Second-1)/time.Second), 1)
	body, err := json.Marshal(syncRequest{Path: path, Wait: true, Timeout: seconds})
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err), false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/sync", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err), false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err), isTransientDialError(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("%w: read answer: %v", ErrUnavailable, err), false
	}
	if resp.StatusCode != http.StatusOK {
		retryable := resp.StatusCode == http.StatusConflict
		var e errorResponse
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			return fmt.Errorf("%w: litestream answered %d: %s", ErrUnavailable, resp.StatusCode, clip(e.Error)), retryable
		}
		return fmt.Errorf("%w: litestream answered %d", ErrUnavailable, resp.StatusCode), retryable
	}
	var out syncResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("%w: unreadable answer", ErrUnavailable), false
	}
	if out.Status != "synced" && out.Status != "no_change" {
		return fmt.Errorf("%w: litestream status %q", ErrUnavailable, clip(out.Status)), false
	}
	if out.TXID == nil || out.ReplicatedTXID == nil || *out.ReplicatedTXID < *out.TXID {
		return fmt.Errorf("%w: replica position behind the database", ErrUnavailable), false
	}
	return nil, false
}

func isTransientDialError(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}

func clip(s string) string {
	if len(s) > 200 {
		return s[:200]
	}
	return s
}
