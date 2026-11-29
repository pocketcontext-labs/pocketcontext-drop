package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/offlinebudget"
)

func TestTerminalReceiptSurvivesReportOutageAndAgentRestart(t *testing.T) {
	dir := t.TempDir()
	id := strings.Repeat("a", 32)
	var call int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report dropapi.Report
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Error(err)
		}
		call++
		if call <= 3 && (len(report.GrantReceipts) != 1 || !report.GrantReceipts[0].Closed || report.GrantReceipts[0].ID != id) {
			t.Errorf("lost receipt on call %d: %+v", call, report.GrantReceipts)
		}
		if call == 4 && len(report.GrantReceipts) != 0 {
			t.Error("acked receipt sent after restart")
		}
		if call == 1 {
			w.WriteHeader(503)
			return
		}
		reply := dropapi.ReportResult{}
		if call == 2 {
			reply.ClosedGrants = []string{strings.Repeat("b", 32)}
		}
		if call == 3 {
			reply.ClosedGrants = []string{id}
		}
		json.NewEncoder(w).Encode(reply)
	}))
	defer server.Close()
	cfg := Config{Server: server.URL, StateDir: dir, Desired: filepath.Join(dir, "desired.json"), Reported: filepath.Join(dir, "reported.json")}
	run := func(first bool) {
		s, err := offlinebudget.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if first {
			day := time.Now().UTC().Truncate(24 * time.Hour).Unix()
			g := dropapi.OfflineGrant{ID: id, Epoch: s.Epoch(), App: appA, Node: "aaaaaaaaaaaaaaa", Deployment: appA + "-dep-1", Starts: day, Ends: day + 86400, ComputeUnits: 1, Pricing: dropapi.CreditSettings{EuroMicrosPerCredit: 1, MarkupPPM: 1, EURPerUSDPPM: 1}}
			if err := s.Apply(g.Node, g.App, g.Deployment, g); err != nil {
				t.Fatal(err)
			}
			if err := s.CloseGrant(id); err != nil {
				t.Fatal(err)
			}
		}
		a := New(cfg, "", "dev", Stores{}, t.Logf)
		a.grants = s
		if err := a.report(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for n := 0; n < 4; n++ {
		run(n == 0)
	}
}
