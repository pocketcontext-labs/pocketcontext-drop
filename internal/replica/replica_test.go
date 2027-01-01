package replica

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeLitestream serves Litestream 0.5.18's POST /sync on a Unix socket.
type fakeLitestream struct {
	socket   string
	calls    atomic.Int32
	mu       sync.Mutex
	requests []syncRequest
	// handle answers one request; nil answers synced.
	handle func(w http.ResponseWriter, req syncRequest)
}

func newFake(t *testing.T) *fakeLitestream {
	t.Helper()
	// Unix socket paths are short; t.TempDir can exceed the limit.
	dir, err := os.MkdirTemp("", "rb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return newFakeAt(t, filepath.Join(dir, "ls.sock"))
}

func newFakeAt(t *testing.T, socket string) *fakeLitestream {
	t.Helper()
	f := &fakeLitestream{socket: socket}
	l, err := net.Listen("unix", f.socket)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sync", func(w http.ResponseWriter, r *http.Request) {
		var req syncRequest
		if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&req) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.calls.Add(1)
		f.mu.Lock()
		f.requests = append(f.requests, req)
		handle := f.handle
		f.mu.Unlock()
		if handle != nil {
			handle(w, req)
			return
		}
		synced(w, req)
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return f
}

func (f *fakeLitestream) set(h func(w http.ResponseWriter, req syncRequest)) {
	f.mu.Lock()
	f.handle = h
	f.mu.Unlock()
}

func synced(w http.ResponseWriter, req syncRequest) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"status": "synced", "path": req.Path, "txid": 7, "replicated_txid": 7})
}

func TestWaitSendsLitestreamSyncRequest(t *testing.T) {
	f := newFake(t)
	b := NewSocket(f.socket, 3*time.Second, "")
	if err := b.BindPath("/var/lib/drop/live/./data.db"); err != nil {
		t.Fatal(err)
	}
	if err := b.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) != 1 {
		t.Fatalf("requests %d", len(f.requests))
	}
	if got := f.requests[0]; got != (syncRequest{Path: "/var/lib/drop/live/data.db", Wait: true, Timeout: 3}) {
		t.Fatalf("request %+v", got)
	}
}

func TestBindPathRefusesAnotherDatabase(t *testing.T) {
	b := NewSocket("/nonexistent.sock", 0, "/srv/live/data.db")
	if err := b.BindPath("/srv/other/data.db"); err == nil {
		t.Fatal("a different working database was accepted")
	}
	if err := b.BindPath("/srv/live//data.db"); err != nil {
		t.Fatal(err)
	}
	if b.Timeout() != DefaultTimeout {
		t.Fatalf("timeout %v", b.Timeout())
	}
}

func TestNoChangeStillCounts(t *testing.T) {
	f := newFake(t)
	f.set(func(w http.ResponseWriter, req syncRequest) {
		json.NewEncoder(w).Encode(map[string]any{"status": "no_change", "path": req.Path, "txid": 9, "replicated_txid": 9})
	})
	b := NewSocket(f.socket, time.Second, "")
	b.BindPath("/db")
	if err := b.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestFailuresAreUnavailable(t *testing.T) {
	cases := map[string]func(w http.ResponseWriter, req syncRequest){
		"not found": func(w http.ResponseWriter, _ syncRequest) {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]any{"error": "database not found: /db"})
		},
		"server error": func(w http.ResponseWriter, _ syncRequest) {
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte("boom"))
		},
		"behind": func(w http.ResponseWriter, req syncRequest) {
			json.NewEncoder(w).Encode(map[string]any{"status": "synced", "path": req.Path, "txid": 9, "replicated_txid": 8})
		},
		"missing positions": func(w http.ResponseWriter, req syncRequest) {
			json.NewEncoder(w).Encode(map[string]any{"status": "synced", "path": req.Path})
		},
		"local only": func(w http.ResponseWriter, req syncRequest) {
			json.NewEncoder(w).Encode(map[string]any{"status": "synced_local", "path": req.Path, "txid": 1, "replicated_txid": 1})
		},
		"garbage": func(w http.ResponseWriter, _ syncRequest) { w.Write([]byte("{")) },
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.set(h)
			b := NewSocket(f.socket, time.Second, "")
			b.BindPath("/db")
			if err := b.Wait(context.Background()); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("err %v", err)
			}
		})
	}
	t.Run("no socket", func(t *testing.T) {
		b := NewSocket(filepath.Join(t.TempDir(), "absent.sock"), time.Second, "")
		b.BindPath("/db")
		if err := b.Wait(context.Background()); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("no path", func(t *testing.T) {
		f := newFake(t)
		b := NewSocket(f.socket, time.Second, "")
		if err := b.Wait(context.Background()); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err %v", err)
		}
		if f.calls.Load() != 0 {
			t.Fatal("a request without a path was sent")
		}
	})
}

func TestWaitTimesOut(t *testing.T) {
	f := newFake(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.set(func(w http.ResponseWriter, req syncRequest) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
		synced(w, req)
	})
	b := NewSocket(f.socket, 200*time.Millisecond, "")
	b.BindPath("/db")
	started := time.Now()
	err := b.Wait(context.Background())
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("waited %v", took)
	}
}

// Waiters that arrive while a request runs share the next request: many
// concurrent waits cost two requests, and each is released only by a request
// that started after it called Wait.
func TestConcurrentWaitersCoalesce(t *testing.T) {
	f := newFake(t)
	entered := make(chan struct{}, 4)
	gate := make(chan struct{})
	f.set(func(w http.ResponseWriter, req syncRequest) {
		entered <- struct{}{}
		<-gate
		synced(w, req)
	})
	b := NewSocket(f.socket, 5*time.Second, "")
	b.BindPath("/db")
	first := make(chan error, 1)
	go func() { first <- b.Wait(context.Background()) }()
	<-entered // the first request is in flight
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() { errs <- b.Wait(context.Background()) })
	}
	// Let every waiter join the pending round before the first request ends.
	deadline := time.Now().Add(2 * time.Second)
	for {
		b.mu.Lock()
		joined := b.next != nil
		b.mu.Unlock()
		if joined || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	select {
	case err := <-errs:
		t.Fatalf("a waiter that arrived during the first request was released by it: %v", err)
	default:
	}
	gate <- struct{}{} // finish the first request
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	<-entered // the shared second request starts
	gate <- struct{}{}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := b.Requests(); got != 2 {
		t.Fatalf("requests %d, want 2", got)
	}
}

func TestCallerContextEndsWait(t *testing.T) {
	f := newFake(t)
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	f.set(func(w http.ResponseWriter, req syncRequest) { <-gate; synced(w, req) })
	b := NewSocket(f.socket, 5*time.Second, "")
	b.BindPath("/db")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.Wait(ctx); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
}

func TestWaitRetriesMissingSocketUntilLitestreamStarts(t *testing.T) {
	dir, err := os.MkdirTemp("", "rb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sockDir := filepath.Join(dir, "run")
	socket := filepath.Join(sockDir, "ls.sock")

	type startedServer struct {
		srv *http.Server
		err error
	}
	done := make(chan startedServer, 1)
	go func() {
		time.Sleep(250 * time.Millisecond)
		if err := os.MkdirAll(sockDir, 0o700); err != nil {
			done <- startedServer{err: err}
			return
		}
		l, err := net.Listen("unix", socket)
		if err != nil {
			done <- startedServer{err: err}
			return
		}
		mux := http.NewServeMux()
		mux.HandleFunc("POST /sync", func(w http.ResponseWriter, r *http.Request) {
			var req syncRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			synced(w, req)
		})
		srv := &http.Server{Handler: mux}
		go srv.Serve(l)
		done <- startedServer{srv: srv}
	}()

	b := NewSocket(socket, 2*time.Second, "")
	b.BindPath("/db")
	started := time.Now()
	waitErr := b.Wait(context.Background())
	res := <-done
	if res.srv != nil {
		t.Cleanup(func() { res.srv.Close() })
	}
	if res.err != nil {
		t.Fatal(res.err)
	}
	if waitErr != nil {
		t.Fatalf("Wait failed while socket was starting: %v", waitErr)
	}
	if took := time.Since(started); took < 200*time.Millisecond {
		t.Fatalf("returned too early (%v); expected wait for delayed socket", took)
	}
}

func TestWaitRetriesRefusedSocketUntilLitestreamListens(t *testing.T) {
	dir, err := os.MkdirTemp("", "rb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "ls.sock")

	// Leave a stale socket file so initial dials return ECONNREFUSED.
	stale, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()

	type startedServer struct {
		srv *http.Server
		err error
	}
	done := make(chan startedServer, 1)
	go func() {
		time.Sleep(250 * time.Millisecond)
		if err := os.Remove(socket); err != nil {
			done <- startedServer{err: err}
			return
		}
		l, err := net.Listen("unix", socket)
		if err != nil {
			done <- startedServer{err: err}
			return
		}
		mux := http.NewServeMux()
		mux.HandleFunc("POST /sync", func(w http.ResponseWriter, r *http.Request) {
			var req syncRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			synced(w, req)
		})
		srv := &http.Server{Handler: mux}
		go srv.Serve(l)
		done <- startedServer{srv: srv}
	}()

	b := NewSocket(socket, 2*time.Second, "")
	b.BindPath("/db")
	waitErr := b.Wait(context.Background())
	res := <-done
	if res.srv != nil {
		t.Cleanup(func() { res.srv.Close() })
	}
	if res.err != nil {
		t.Fatal(res.err)
	}
	if waitErr != nil {
		t.Fatalf("Wait failed on stale/restarting socket: %v", waitErr)
	}
}

func TestWaitRetriesConflictUntilDatabaseOpens(t *testing.T) {
	f := newFake(t)
	var attempts atomic.Int32
	f.set(func(w http.ResponseWriter, req syncRequest) {
		if attempts.Add(1) <= 2 {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]any{"error": "database not open"})
			return
		}
		synced(w, req)
	})
	b := NewSocket(f.socket, 2*time.Second, "")
	b.BindPath("/db")
	if err := b.Wait(context.Background()); err != nil {
		t.Fatalf("Wait failed on transient 409: %v", err)
	}
	if got := f.calls.Load(); got != 3 {
		t.Fatalf("calls %d, want 3", got)
	}
}

func TestWaitTransientTimeoutPreservesCauseAndPermanentErrorsDoNotRetry(t *testing.T) {
	t.Run("missing socket times out preserving ENOENT", func(t *testing.T) {
		b := NewSocket(filepath.Join(t.TempDir(), "absent.sock"), 350*time.Millisecond, "")
		b.BindPath("/db")
		started := time.Now()
		err := b.Wait(context.Background())
		took := time.Since(started)
		if !errors.Is(err, ErrUnavailable) || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("err = %v, want ErrUnavailable wrapping os.ErrNotExist", err)
		}
		if took < 200*time.Millisecond {
			t.Fatalf("returned too early (%v); expected retry until timeout", took)
		}
	})
	t.Run("409 times out preserving status", func(t *testing.T) {
		f := newFake(t)
		f.set(func(w http.ResponseWriter, _ syncRequest) {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]any{"error": "database not open"})
		})
		b := NewSocket(f.socket, 250*time.Millisecond, "")
		b.BindPath("/db")
		err := b.Wait(context.Background())
		if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "409") {
			t.Fatalf("err = %v, want ErrUnavailable with 409", err)
		}
		if got := f.calls.Load(); got < 2 {
			t.Fatalf("calls = %d, want retries", got)
		}
	})
	t.Run("404 does not retry", func(t *testing.T) {
		f := newFake(t)
		f.set(func(w http.ResponseWriter, _ syncRequest) {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]any{"error": "database not found"})
		})
		b := NewSocket(f.socket, 2*time.Second, "")
		b.BindPath("/db")
		started := time.Now()
		err := b.Wait(context.Background())
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
		if got := f.calls.Load(); got != 1 {
			t.Fatalf("calls = %d, want 1 (no retries on 404)", got)
		}
		if took := time.Since(started); took > 500*time.Millisecond {
			t.Fatalf("404 took %v; should fail immediately", took)
		}
	})
}
