package hostservices

import (
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"sync"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
)

// AppsSchema names the file the node agent writes for this process.
const AppsSchema = "drop.host-services/v1"

// AppsFile is <agent state dir>/host-services.json: the app deployments
// that may use host services, with what only Drop knows (bucket, region and
// limits). The agent writes it before desired.json. An app can have two
// entries for a moment: its new deployment and the old one whose VM is still
// stopping.
type AppsFile struct {
	Schema string     `json:"schema"`
	Apps   []AppEntry `json:"apps"`
}

// AppEntry is one app of AppsFile.
type AppEntry struct {
	GrantID      string     `json:"grantId,omitempty"`
	AppID        string     `json:"appId"`
	DeploymentID string     `json:"deploymentId"`
	Bucket       string     `json:"bucket,omitempty"`
	Region       string     `json:"region,omitempty"`
	SignInEmail  string     `json:"signInEmail,omitempty"`
	ActionInbox  bool       `json:"actionInbox,omitempty"`
	WakeStream   bool       `json:"wakeStream,omitempty"`
	Limits       FileLimits `json:"limits"`
}

// FileLimits are Limits in the file's JSON form (zero: default or none).
type FileLimits struct {
	RPS              int   `json:"rps,omitempty"`
	Burst            int   `json:"burst,omitempty"`
	MaxObjectBytes   int64 `json:"maxObjectBytes,omitempty"`
	StoredBytesQuota int64 `json:"storedBytesQuota,omitempty"`
	MonthlyBytesOut  int64 `json:"monthlyBytesOut,omitempty"`
}

var (
	appIDPattern  = appspec.AppIDPattern
	bucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionPattern = appspec.AWSRegionPattern
)

// Registry answers Lookup from the agent's host-services.json alone, read
// again when it changes (checked at most once a second). An app's
// deployment is served exactly while the file lists that pair.
//
// The agent decides the lifetime of each entry (docs/agent.md "Host
// services"): it writes a new deployment's entry before desired.json, keeps an
// entry while NibRunner reports that deployment's VM alive (also when the
// desired document says stopped, so the terminate hook can finish its final
// sync), and drops it once the VM is reported stopped or gone. The registry
// no longer second-guesses that from desired.json, whose stopped entries
// carry no hostServices: NibRunner relays guest connections only for VMs it
// started with hostServices.s3, so a connection always comes from a live VM.
type Registry struct {
	AppsPath string
	OnReload func(active map[string]bool)

	mu      sync.Mutex
	checked time.Time
	stamp   fileStamp
	apps    map[appKey]App
}

type appKey struct{ appID, deploymentID string }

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

// Lookup implements Lookup for S3 proxy grants (requires bucket and region).
func (r *Registry) Lookup(appID, deploymentID string) (App, bool) {
	a, ok := r.lookupRaw(appID, deploymentID)
	if !ok || a.Bucket == "" || a.Region == "" {
		return App{}, false
	}
	return a, true
}

// LookupApp returns any live app deployment listed in host-services.json
// (S3 proxy, sign-in email, or action_inbox_v1 push).
func (r *Registry) LookupApp(appID, deploymentID string) (App, bool) {
	return r.lookupRaw(appID, deploymentID)
}

// LookupSignInEmail returns the configured sign-in email recipient for a live
// app deployment from host-services.json (without reading desired.json).
func (r *Registry) LookupSignInEmail(appID, deploymentID string) string {
	a, ok := r.lookupRaw(appID, deploymentID)
	if !ok {
		return ""
	}
	return a.SignInEmail
}

func (r *Registry) lookupRaw(appID, deploymentID string) (App, bool) {
	var onReload func(map[string]bool)
	var active map[string]bool
	r.mu.Lock()
	if time.Since(r.checked) >= time.Second {
		r.checked = time.Now()
		stamp := stampOf(r.AppsPath)
		if stamp != r.stamp || r.apps == nil {
			apps, err := load(r.AppsPath)
			if err != nil {
				apps = map[appKey]App{}
			}
			r.apps, r.stamp = apps, stamp
			if r.OnReload != nil {
				onReload = r.OnReload
				active = make(map[string]bool, len(apps))
				for k := range apps {
					active[k.appID] = true
				}
			}
		}
	}
	a, ok := r.apps[appKey{appID, deploymentID}]
	r.mu.Unlock()
	if onReload != nil {
		onReload(active)
	}
	if !ok || deploymentID == "" {
		return App{}, false
	}
	return a, true
}

// load reads the agent's file; any doubt yields no app at all, and an entry
// that fails a check is left out alone.
func load(appsPath string) (map[appKey]App, error) {
	raw, err := os.ReadFile(appsPath)
	if err != nil {
		return nil, err
	}
	var f AppsFile
	if err := json.Unmarshal(raw, &f); err != nil || f.Schema != AppsSchema {
		return nil, errors.New("invalid host services apps file")
	}
	apps := map[appKey]App{}
	for _, e := range f.Apps {
		if !appIDPattern.MatchString(e.AppID) || !appspec.DeploymentIDOK(e.AppID, e.DeploymentID) {
			continue
		}
		hasS3 := e.Bucket != "" || e.Region != ""
		if hasS3 && (!bucketPattern.MatchString(e.Bucket) || !regionPattern.MatchString(e.Region)) {
			continue
		}
		mail := ""
		if e.SignInEmail != "" {
			if !appspec.ValidSignInMailbox(e.SignInEmail) {
				continue
			}
			mail = e.SignInEmail
		}
		if !hasS3 && mail == "" && !e.ActionInbox && !e.WakeStream {
			continue
		}
		l := e.Limits
		apps[appKey{e.AppID, e.DeploymentID}] = App{
			GrantID: e.GrantID, AppID: e.AppID, DeploymentID: e.DeploymentID,
			Bucket: e.Bucket, Region: e.Region, SignInEmail: mail, ActionInbox: e.ActionInbox, WakeStream: e.WakeStream,
			Limits: Limits{
				RPS: float64(l.RPS), Burst: l.Burst, MaxObjectBytes: l.MaxObjectBytes, StoredBytesQuota: l.StoredBytesQuota, MonthlyBytesOut: l.MonthlyBytesOut,
			},
		}
	}
	return apps, nil
}

// WriteAppsFile writes the agent's file atomically (0600).
func WriteAppsFile(path string, apps []AppEntry) error {
	if apps == nil {
		apps = []AppEntry{}
	}
	data, err := json.MarshalIndent(AppsFile{Schema: AppsSchema, Apps: apps}, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(path, append(data, '\n'))
}
