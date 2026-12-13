// Package wakebroker provides the node-local, in-memory SSE doorbell broker
// shared between Drop's host-services (guest publisher) and privateingress
// (external subscriber). It runs strictly on the node (never on the control
// plane and never inside NibRunner) so sleeping microVMs stay asleep at zero
// cost while connected local watchers wait silently for topic-scoped wakes.
package wakebroker

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// PublicWakePath is intercepted by privateingress before requests reach
	// NibRunner so SSE connections and reconnects never wake sleeping microVMs.
	PublicWakePath = "/.well-known/drop/wake"

	// GuestWakePath is intercepted by hostservices on the guest's existing
	// loopback host-services HTTP channel.
	GuestWakePath = "/_drop/wake"

	tokenPrefix   = "pcw1."
	ringSize      = 256
	maxSubsPerApp = 32
	maxTopics     = 32
	defaultPing   = 25 * time.Second
)

var topicPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type Event struct {
	Seq   uint64 `json:"seq"`
	Topic string `json:"topic,omitempty"`
	At    string `json:"at,omitempty"`
}

type TokenPayload struct {
	App    string   `json:"app"`
	Iat    int64    `json:"iat"`
	Topics []string `json:"topics,omitempty"`
}

type subscriber struct {
	ch     chan Event
	topics map[string]bool
}

func (s *subscriber) matches(topic string) bool {
	if len(s.topics) == 0 || topic == "" {
		return true
	}
	return s.topics[topic]
}

type appQueue struct {
	queueID string
	seq     uint64
	ring    []Event
	subs    map[uint64]*subscriber
	nextSub uint64
}

// Broker holds per-app in-memory wake queues for one Drop node.
type Broker struct {
	Keepalive time.Duration

	mu     sync.Mutex
	queues map[string]*appQueue
}

func New() *Broker {
	return &Broker{
		Keepalive: defaultPing,
		queues:    make(map[string]*appQueue),
	}
}

func newQueueID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(raw[:])
}

func sanitizeTopic(topic string) string {
	topic = strings.TrimSpace(topic)
	if topic == "" || !topicPattern.MatchString(topic) {
		return ""
	}
	return topic
}

func sanitizeTopics(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out []string
	seen := map[string]bool{}
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			t := strings.TrimSpace(part)
			if t == "" {
				continue
			}
			if !topicPattern.MatchString(t) {
				return nil, fmt.Errorf("invalid wake topic %q", t)
			}
			if !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
			if len(out) > maxTopics {
				return nil, fmt.Errorf("at most %d wake topics are allowed", maxTopics)
			}
		}
	}
	return out, nil
}

func resolveTopics(tokenTopics, queryTopics []string) (map[string]bool, error) {
	requested, err := sanitizeTopics(queryTopics)
	if err != nil {
		return nil, err
	}
	if len(tokenTopics) > 0 {
		allowed := make(map[string]bool, len(tokenTopics))
		for _, t := range tokenTopics {
			allowed[t] = true
		}
		if len(requested) == 0 {
			return allowed, nil
		}
		out := make(map[string]bool, len(requested))
		for _, t := range requested {
			if !allowed[t] {
				return nil, fmt.Errorf("topic %q is outside this wake token's scope", t)
			}
			out[t] = true
		}
		return out, nil
	}
	if len(requested) == 0 {
		return nil, nil
	}
	out := make(map[string]bool, len(requested))
	for _, t := range requested {
		out[t] = true
	}
	return out, nil
}

func (b *Broker) queueLocked(appID string) *appQueue {
	q, ok := b.queues[appID]
	if !ok {
		q = &appQueue{
			queueID: newQueueID(),
			ring:    make([]Event, 0, ringSize),
			subs:    make(map[uint64]*subscriber),
		}
		b.queues[appID] = q
	}
	return q
}

// Ring advances appID's doorbell sequence for an optional opaque topic and
// notifies only active SSE subscribers matching that topic.
func (b *Broker) Ring(appID, topic string) uint64 {
	topic = sanitizeTopic(topic)
	ev := Event{Topic: topic, At: time.Now().UTC().Format(time.RFC3339)}
	b.mu.Lock()
	defer b.mu.Unlock()
	q := b.queueLocked(appID)
	q.seq++
	ev.Seq = q.seq
	if len(q.ring) >= ringSize {
		copy(q.ring, q.ring[1:])
		q.ring[len(q.ring)-1] = ev
	} else {
		q.ring = append(q.ring, ev)
	}
	for _, sub := range q.subs {
		if !sub.matches(topic) {
			continue
		}
		select {
		case sub.ch <- ev:
		default:
			select {
			case <-sub.ch:
			default:
			}
			select {
			case sub.ch <- ev:
			default:
			}
		}
	}
	return ev.Seq
}

// Forget removes an app's in-memory queue (for example after an app moves off
// this node). Any future reconnect elsewhere receives a fresh queue_id resync.
func (b *Broker) Forget(appID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.queues, appID)
}

// PruneApps removes in-memory queues for apps no longer active on this node.
func (b *Broker) PruneApps(active map[string]bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id := range b.queues {
		if !active[id] {
			delete(b.queues, id)
		}
	}
}

// VerifyToken checks a Crew/Drop pcw1 HMAC wake token against appID and secret
// without contacting the guest microVM or the Drop control plane.
func VerifyToken(appID string, secret []byte, token string) (TokenPayload, bool) {
	var zero TokenPayload
	if appID == "" || len(secret) < 16 || !strings.HasPrefix(token, tokenPrefix) {
		return zero, false
	}
	rest := strings.TrimPrefix(token, tokenPrefix)
	encoded, gotSig, ok := strings.Cut(rest, ".")
	if !ok || encoded == "" || gotSig == "" || strings.Contains(gotSig, ".") {
		return zero, false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("drop-wake-v1\x00"))
	mac.Write([]byte(encoded))
	wantSig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(gotSig), []byte(wantSig)) {
		return zero, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return zero, false
	}
	var payload TokenPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return zero, false
	}
	if payload.App != appID {
		return zero, false
	}
	return payload, true
}

// ExtractBearer extracts the wake token from X-Drop-Wake-Token or an
// Authorization Bearer header.
func ExtractBearer(r *http.Request) string {
	if tok := strings.TrimSpace(r.Header.Get("X-Drop-Wake-Token")); tok != "" {
		return tok
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) < 8 || !strings.EqualFold(auth[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(auth[7:])
}

func parseLastEventID(raw string) (queueID string, seq uint64, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", 0, false
	}
	qid, seqStr, found := strings.Cut(raw, ":")
	if !found || qid == "" || seqStr == "" {
		return "", 0, false
	}
	n, err := strconv.ParseUint(seqStr, 10, 64)
	if err != nil {
		return "", 0, false
	}
	return qid, n, true
}

// ServeSSE serves GET /.well-known/drop/wake for one app directly on the node.
func (b *Broker) ServeSSE(w http.ResponseWriter, r *http.Request, appID string, secret []byte) {
	token := ExtractBearer(r)
	payload, ok := VerifyToken(appID, secret, token)
	if !ok {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "invalid wake token", http.StatusUnauthorized)
		return
	}
	topics, err := resolveTopics(payload.Topics, r.URL.Query()["topics"])
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	lastID := r.Header.Get("Last-Event-ID")
	if lastID == "" {
		lastID = r.URL.Query().Get("last_event_id")
	}

	b.mu.Lock()
	q := b.queueLocked(appID)
	if len(q.subs) >= maxSubsPerApp {
		b.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "too many wake subscribers", http.StatusTooManyRequests)
		return
	}
	q.nextSub++
	subID := q.nextSub
	sub := &subscriber{ch: make(chan Event, 16), topics: topics}
	q.subs[subID] = sub

	qid := q.queueID
	curSeq := q.seq
	var replay []Event
	needResync := false
	if lastID != "" {
		prevQID, prevSeq, valid := parseLastEventID(lastID)
		if !valid || prevQID != qid || prevSeq > curSeq {
			needResync = true
		} else if prevSeq < curSeq {
			if len(q.ring) == 0 || prevSeq+1 < q.ring[0].Seq {
				needResync = true
			} else {
				for _, ev := range q.ring {
					if ev.Seq > prevSeq && sub.matches(ev.Topic) {
						replay = append(replay, ev)
					}
				}
			}
		}
	}
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		if cur, exists := b.queues[appID]; exists {
			delete(cur.subs, subID)
		}
		b.mu.Unlock()
	}()

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	writeEvent := func(name string, seq uint64, topic string) error {
		body := map[string]any{"queue_id": qid, "seq": seq}
		if topic != "" {
			body["topic"] = topic
		}
		raw, _ := json.Marshal(body)
		if _, err := fmt.Fprintf(w, "id: %s:%d\nevent: %s\ndata: %s\n\n", qid, seq, name, raw); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	if needResync {
		if err := writeEvent("resync", curSeq, ""); err != nil {
			return
		}
	} else if len(replay) > 0 {
		for _, ev := range replay {
			if err := writeEvent("wake", ev.Seq, ev.Topic); err != nil {
				return
			}
		}
	} else {
		if _, err := fmt.Fprintf(w, ": connected %s:%d\n\n", qid, curSeq); err != nil {
			return
		}
		flusher.Flush()
	}

	interval := b.Keepalive
	if interval <= 0 {
		interval = defaultPing
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-sub.ch:
			if err := writeEvent("wake", ev.Seq, ev.Topic); err != nil {
				return
			}
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// ListenRingSocket creates the root-only Unix domain socket (mode 0600) for
// internal POST /ring/<appID> notifications from host-services.
func ListenRingSocket(socketPath string) (*net.UnixListener, error) {
	if socketPath == "" || !filepath.IsAbs(socketPath) {
		return nil, errors.New("wake broker socket must be an absolute path")
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
		return nil, err
	}
	if st, err := os.Lstat(socketPath); err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", socketPath)
		}
		if err := os.Remove(socketPath); err != nil {
			return nil, err
		}
	}
	old := syscall.Umask(0o177)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	l.SetUnlinkOnClose(true)
	return l, nil
}

// ServeRingListener serves internal POST /ring/<appID> notifications on an
// already-bound Unix listener until ctx ends.
func (b *Broker) ServeRingListener(ctx context.Context, l *net.UnixListener) error {
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			appID, ok := strings.CutPrefix(r.URL.Path, "/ring/")
			if !ok || appID == "" || strings.Contains(appID, "/") {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var body struct {
				Topic string `json:"topic"`
			}
			if r.Body != nil {
				_ = json.NewDecoder(io.LimitReader(r.Body, 512)).Decode(&body)
			}
			seq := b.Ring(appID, body.Topic)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, `{"seq":%d}`, seq)
		}),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// ServeRingSocket accepts internal POST /ring/<appID> notifications from the
// node's host-services process over a root-only Unix domain socket.
func (b *Broker) ServeRingSocket(ctx context.Context, socketPath string) error {
	l, err := ListenRingSocket(socketPath)
	if err != nil {
		return err
	}
	defer l.Close()
	return b.ServeRingListener(ctx, l)
}

// RingSocketClient sends a non-blocking doorbell ring from hostservices to
// privateingress over the local Unix socket.
type RingSocketClient struct {
	client *http.Client
}

func NewRingSocketClient(socketPath string) *RingSocketClient {
	return &RingSocketClient{
		client: &http.Client{
			Timeout: 2 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", socketPath)
				},
			},
		},
	}
}

func (c *RingSocketClient) Ring(ctx context.Context, appID, topic string) error {
	var body []byte
	if topic != "" {
		body, _ = json.Marshal(map[string]string{"topic": topic})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://wakebroker/ring/"+appID, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("wake broker returned HTTP %d", resp.StatusCode)
	}
	return nil
}
