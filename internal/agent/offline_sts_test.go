package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/hostservices"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/offlinebudget"
)

// The only HTTP services in this fixture are STS and S3. After the first
// session expires, S3 accepts only credentials obtained from a new exchange.
func TestOfflineGrantDownloadsAfterSTSSessionExpiry(t *testing.T) {
	dir := t.TempDir()
	ledger, err := offlinebudget.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	start := time.Now().UTC().Truncate(24 * time.Hour)
	grant := dropapi.OfflineGrant{
		ID: "12341234123412341234123412341234", Epoch: ledger.Epoch(), Node: "abc123abc123abc",
		App: hsApp, Deployment: hsDep, Starts: start.Unix(), Ends: start.AddDate(0, 0, 1).Unix(),
		ComputeUnits: 1, S3: 100000, RetentionDays: 7,
		Pricing: dropapi.CreditSettings{EuroMicrosPerCredit: 1000000, MarkupPPM: 1000000, EURPerUSDPPM: 1000000},
	}
	if err := ledger.Apply(grant.Node, hsApp, hsDep, grant); err != nil {
		t.Fatal(err)
	}
	var seconds atomic.Int64
	seconds.Store(start.Unix())
	now := func() time.Time { return time.Unix(seconds.Load(), 0).UTC() }
	var generation atomic.Int32
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Form.Get("RoleSessionName") != hsApp || r.Form.Get("WebIdentityToken") == "" {
			http.Error(w, "unexpected STS request", http.StatusForbidden)
			return
		}
		n := generation.Add(1)
		fmt.Fprintf(w, "<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>fake-%d</AccessKeyId><SecretAccessKey>fake</SecretAccessKey><SessionToken>session-%d</SessionToken><Expiration>%s</Expiration></Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>", n, n, now().Add(time.Hour).Format(time.RFC3339))
	}))
	defer sts.Close()
	const content = "funded download"
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := 1
		if !now().Before(start.Add(time.Hour)) {
			want = 2
		}
		if r.URL.Path != "/"+hsBucket+"/"+hsApp+"/file" || !strings.Contains(r.Header.Get("Authorization"), fmt.Sprintf("Credential=fake-%d/", want)) || r.Header.Get("X-Amz-Security-Token") != fmt.Sprintf("session-%d", want) {
			http.Error(w, "wrong or expired session", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		w.Header().Set("ETag", `"object-v1"`)
		if r.Method == http.MethodGet {
			fmt.Fprint(w, content)
		}
	}))
	defer s3.Close()
	signer, _ := testSigner(t, dir)
	usage, err := hostservices.OpenUsage("")
	if err != nil {
		t.Fatal(err)
	}
	proxy := &hostservices.Proxy{
		LocalBudget: ledger, Usage: usage, Now: now,
		Upstream: hostservices.Upstream{Endpoint: s3.URL, Client: s3.Client()},
		Creds:    &stsSessions{signer: signer, region: "eu-north-1", endpoint: sts.URL, client: sts.Client(), now: now},
		Budget: func(context.Context, dropapi.StorageBudget) error {
			t.Error("grant-funded request contacted the control plane")
			return errors.New("control plane is offline")
		},
	}
	for i, elapsed := range []time.Duration{0, time.Hour + time.Second} {
		seconds.Store(start.Add(elapsed).Unix())
		req := httptest.NewRequest("GET", "/"+hsBucket+"/"+hsApp+"/file", nil)
		w := httptest.NewRecorder()
		proxy.ServeApp(w, req, hostservices.App{AppID: hsApp, DeploymentID: hsDep, Bucket: hsBucket, Region: "eu-north-1", GrantID: grant.ID})
		if w.Code != http.StatusOK || w.Body.String() != content || generation.Load() != int32(i+1) {
			t.Fatalf("download %d: %d %q, STS exchanges %d", i+1, w.Code, w.Body.String(), generation.Load())
		}
	}
	// Both downloads start with the same ledger and the refreshed session.
	startDownloads := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			<-startDownloads
			w := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/"+hsBucket+"/"+hsApp+"/file", nil)
			proxy.ServeApp(w, req, hostservices.App{AppID: hsApp, DeploymentID: hsDep, Bucket: hsBucket, Region: "eu-north-1", GrantID: grant.ID})
			results <- w
		}()
	}
	close(startDownloads)
	for range 2 {
		w := <-results
		if w.Code != http.StatusOK || w.Body.String() != content {
			t.Errorf("concurrent offline download: %d %q", w.Code, w.Body.String())
		}
	}
	if generation.Load() != 2 {
		t.Fatalf("unexpected STS exchanges: %d", generation.Load())
	}

}
