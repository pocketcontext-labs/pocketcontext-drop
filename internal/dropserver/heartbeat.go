package dropserver

import (
	"net"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"golang.org/x/time/rate"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Heartbeats. An agent reports every 30 seconds (reports.go). Writing each
// report to the database would make the synced database write back all the
// time, so the server keeps the last report time of each node in memory and
// persists the node's fields only when they change (agent version, accepted
// revision, nibrunner's state, capacity, allocatable or versions) or when
// HeartbeatPersistEvery has passed since the last write. In steady state that
// is one write per node every five minutes. node.list and status read the
// in-memory time first and fall back to the stored last_heartbeat after a
// restart.

// HeartbeatPersistEvery is the longest a node's stored heartbeat lags.
const HeartbeatPersistEvery = 5 * time.Minute

// agentState is the server's in-memory state of its nodes, one per app.
type agentState struct {
	mu    sync.Mutex
	now   func() time.Time
	beats map[string]*beat
	// routes limits each node on the agent routes; signIn limits each client
	// address on the node sign-in routes (core's hosted budget counts users
	// accounts only).
	routes map[string]*rate.Limiter
	signIn *clientLimiter
	// resume is the barrier and evidence of the reconciliation with the
	// nodes after a start (resume.go).
	resume resumeState
}

// beat is one node's last report: when it arrived, when the node's fields
// were last written and what they were, and the last persisted memory sample.
type beat struct {
	seen, persisted time.Time
	fingerprint     string
	memPersisted    time.Time
	lastMem         dropapi.GuestMemory
	hasMem          bool
	hostMetrics     *dropapi.HostMetrics
}

const agentStateKey = "dropAgentState"

func newAgentState() *agentState {
	return &agentState{now: time.Now, beats: map[string]*beat{}, routes: map[string]*rate.Limiter{},
		signIn: newClientLimiter(rate.Every(6*time.Second), 10)}
}

// agentStateOf returns the app's agent state, creating it on first use.
func agentStateOf(app core.App) *agentState {
	return app.Store().GetOrSet(agentStateKey, func() any { return newAgentState() }).(*agentState)
}

// SetAgentClock replaces the clock of the agent routes (tests).
func SetAgentClock(app core.App, now func() time.Time) {
	s := agentStateOf(app)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

func (s *agentState) clock() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now()
}

// seen records a report of node at now and reports whether the node's fields
// must be written: they changed (fingerprint) or the last write is older than
// HeartbeatPersistEvery. The caller confirms a write with persisted.
func (s *agentState) seen(node, fingerprint string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.beats[node]
	if b == nil {
		b = &beat{}
		s.beats[node] = b
	}
	b.seen = now
	return b.persisted.IsZero() || b.fingerprint != fingerprint || now.Sub(b.persisted) >= HeartbeatPersistEvery
}

// persisted records that node's fields were written at now.
func (s *agentState) persisted(node, fingerprint string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b := s.beats[node]; b != nil {
		b.persisted, b.fingerprint = now, fingerprint
	}
}

// shouldPersistMemory reports whether a guest-memory sample is worth writing
// to SQLite (first sample, 5m elapsed, VM count changed, or >=32 MiB shift).
func (s *agentState) shouldPersistMemory(node string, m dropapi.GuestMemory, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.beats[node]
	if b == nil || !b.hasMem {
		return true
	}
	if now.Sub(b.memPersisted) >= HeartbeatPersistEvery {
		return true
	}
	if m.RunningVMs != b.lastMem.RunningVMs {
		return true
	}
	diff := func(a, b int) int {
		if a > b {
			return a - b
		}
		return b - a
	}
	return diff(m.UsedMiB, b.lastMem.UsedMiB) >= 32 || diff(m.CommittedMiB, b.lastMem.CommittedMiB) >= 32
}

// memoryPersisted records the guest-memory sample just written for node.
func (s *agentState) memoryPersisted(node string, m dropapi.GuestMemory, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.beats[node]
	if b == nil {
		b = &beat{}
		s.beats[node] = b
	}
	b.memPersisted, b.lastMem, b.hasMem = now, m, true
}

// setHostMetrics records the latest scraped NibRunner host metrics in memory
// without forcing a SQLite write on every 30-second heartbeat.
func (s *agentState) setHostMetrics(node string, m *dropapi.HostMetrics) {
	if m == nil {
		return
	}
	cp := *m
	if m.MemoryAvailableMiB != nil {
		v := *m.MemoryAvailableMiB
		cp.MemoryAvailableMiB = &v
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.beats[node]
	if b == nil {
		b = &beat{}
		s.beats[node] = b
	}
	b.hostMetrics = &cp
}

// hostMetrics returns a copy of the latest scraped NibRunner host metrics for node.
func (s *agentState) hostMetrics(node string) *dropapi.HostMetrics {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.beats[node]
	if b == nil || b.hostMetrics == nil {
		return nil
	}
	cp := *b.hostMetrics
	if b.hostMetrics.MemoryAvailableMiB != nil {
		v := *b.hostMetrics.MemoryAvailableMiB
		cp.MemoryAvailableMiB = &v
	}
	return &cp
}

// forget drops a node's in-memory heartbeat, so its next report is written
// (after its password or state changed).
func (s *agentState) forget(node string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.beats, node)
	delete(s.routes, node)
}

// lastSeen is when node last reported: in memory, else its stored
// last_heartbeat.
func (s *agentState) lastSeen(node *core.Record) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.beats[node.Id]
	if b != nil && !b.seen.IsZero() {
		return b.seen
	}
	return node.GetDateTime("last_heartbeat").Time()
}

// allowRoute spends one agent route request of node: 30 at once, then one a
// second.
func (s *agentState) allowRoute(node string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.routes[node]
	if l == nil {
		l = rate.NewLimiter(rate.Every(time.Second), 30)
		s.routes[node] = l
	}
	return l.AllowN(s.now(), 1)
}

// clientLimiter is a hard-bounded token bucket per client address; idle
// addresses are swept at most once a minute and capped at maxLimiterClients
// so an IP spray cannot grow memory without bound or trigger O(N^2) scans.
const (
	maxLimiterClients = 8192
	limiterIdleTTL    = 10 * time.Minute
	limiterSweepEvery = time.Minute
)

type clientLimiter struct {
	mu        sync.Mutex
	every     rate.Limit
	burst     int
	lastSweep time.Time
	clients   map[string]*uploadClient
}

func newClientLimiter(every rate.Limit, burst int) *clientLimiter {
	return &clientLimiter{every: every, burst: burst, clients: map[string]*uploadClient{}}
}

func (l *clientLimiter) allow(remoteAddr string, now time.Time) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if c, ok := l.clients[host]; ok {
		c.seen = now
		return c.limiter.AllowN(now, 1)
	}
	if len(l.clients) >= maxLimiterClients {
		if now.Sub(l.lastSweep) >= limiterSweepEvery {
			l.lastSweep = now
			for k, c := range l.clients {
				if now.Sub(c.seen) > limiterIdleTTL {
					delete(l.clients, k)
				}
			}
		}
		if len(l.clients) >= maxLimiterClients {
			// Evict up to 64 arbitrary entries in O(1) work to stay strictly bounded.
			removed := 0
			for k := range l.clients {
				delete(l.clients, k)
				removed++
				if removed >= 64 {
					break
				}
			}
		}
	}
	c := &uploadClient{limiter: rate.NewLimiter(l.every, l.burst), seen: now}
	l.clients[host] = c
	return c.limiter.AllowN(now, 1)
}
