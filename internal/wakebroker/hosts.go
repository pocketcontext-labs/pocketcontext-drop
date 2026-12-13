package wakebroker

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-core/atomicfile"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
)

const (
	// DefaultSocketPath is the root-only Unix socket between host-services
	// (guest publisher) and privateingress (SSE subscriber).
	DefaultSocketPath = "/run/drop-agent/wake-broker.sock"

	// HostsSchema names the node-local file written by `drop agent run` and
	// read by `drop private-ingress` to map app hostnames to (appId, secret).
	HostsSchema = "drop.wake-hosts/v1"
)

var hostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// HostsFile is <state dir>/wake-hosts.json (mode 0600). Secret values stay on
// the node and in desired.json only — never in state.json, reports, logs, or
// the Drop control plane.
type HostsFile struct {
	Schema string      `json:"schema"`
	Apps   []HostEntry `json:"apps"`
}

// HostEntry maps one active app's hostnames to its node-local wake secret.
type HostEntry struct {
	AppID     string   `json:"appId"`
	Hostnames []string `json:"hostnames"`
	Secret    string   `json:"secret"`
}

// GenerateSecret creates a 32-byte (64 lowercase hex) node-local HMAC secret
// for one app's wake stream.
func GenerateSecret() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// ReadHostsFile loads a wake-hosts.json file, returning an empty file when
// missing.
func ReadHostsFile(path string) (HostsFile, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return HostsFile{}, nil
	}
	if err != nil {
		return HostsFile{}, err
	}
	var f HostsFile
	if err := json.Unmarshal(raw, &f); err != nil || f.Schema != HostsSchema {
		return HostsFile{}, errors.New("invalid wake hosts file")
	}
	return f, nil
}

// WriteHostsFile writes wake-hosts.json atomically (mode 0600) and fsyncs its
// parent directory.
func WriteHostsFile(path string, apps []HostEntry) error {
	if apps == nil {
		apps = []HostEntry{}
	}
	out := make([]HostEntry, len(apps))
	for i, a := range apps {
		hosts := slices.Clone(a.Hostnames)
		if hosts == nil {
			hosts = []string{}
		}
		slices.Sort(hosts)
		out[i] = HostEntry{
			AppID:     a.AppID,
			Hostnames: slices.Compact(hosts),
			Secret:    a.Secret,
		}
	}
	slices.SortFunc(out, func(a, b HostEntry) int { return strings.Compare(a.AppID, b.AppID) })
	data, err := json.MarshalIndent(HostsFile{Schema: HostsSchema, Apps: out}, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicfile.WriteAtomic(path, append(data, '\n'), 0o600); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

type hostTarget struct {
	appID  string
	secret []byte
}

type fileStamp struct {
	size  int64
	mtime time.Time
	ok    bool
}

func stampOf(path string) fileStamp {
	st, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	return fileStamp{size: st.Size(), mtime: st.ModTime(), ok: true}
}

// HostsRegistry resolves incoming request hostnames to (appID, secret) from
// wake-hosts.json, reloading when the file's mtime/size changes (checked at
// most once per second).
type HostsRegistry struct {
	HostsPath string
	OnReload  func(active map[string]bool)

	mu      sync.Mutex
	checked time.Time
	stamp   fileStamp
	hosts   map[string]hostTarget
}

// Lookup implements privateingress.WakeLookup.
func (r *HostsRegistry) Lookup(host string) (string, []byte, bool) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return "", nil, false
	}
	var onReload func(map[string]bool)
	var active map[string]bool
	r.mu.Lock()
	if time.Since(r.checked) >= time.Second || r.hosts == nil {
		r.checked = time.Now()
		stamp := stampOf(r.HostsPath)
		if stamp != r.stamp || r.hosts == nil {
			hosts, act, err := loadHosts(r.HostsPath)
			if err != nil {
				hosts = map[string]hostTarget{}
				act = map[string]bool{}
			}
			r.hosts, r.stamp = hosts, stamp
			if r.OnReload != nil {
				onReload = r.OnReload
				active = act
			}
		}
	}
	t, ok := r.hosts[host]
	r.mu.Unlock()
	if onReload != nil {
		onReload(active)
	}
	if !ok {
		return "", nil, false
	}
	return t.appID, t.secret, true
}

func loadHosts(path string) (map[string]hostTarget, map[string]bool, error) {
	f, err := ReadHostsFile(path)
	if err != nil {
		return nil, nil, err
	}
	if f.Schema != HostsSchema {
		return map[string]hostTarget{}, map[string]bool{}, nil
	}
	hosts := make(map[string]hostTarget, len(f.Apps))
	active := make(map[string]bool, len(f.Apps))
	for _, entry := range f.Apps {
		if !appspec.AppIDPattern.MatchString(entry.AppID) || len(entry.Secret) < 16 {
			continue
		}
		sec := []byte(entry.Secret)
		added := false
		for _, h := range entry.Hostnames {
			h = strings.ToLower(strings.TrimSpace(h))
			if h == "" || len(h) > 253 || !hostPattern.MatchString(h) {
				continue
			}
			hosts[h] = hostTarget{appID: entry.AppID, secret: sec}
			added = true
		}
		if added {
			active[entry.AppID] = true
		}
	}
	return hosts, active, nil
}
