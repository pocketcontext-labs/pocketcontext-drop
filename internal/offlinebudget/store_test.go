package offlinebudget

import (
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func TestDurableDisjointSpending(t *testing.T) {
	dir := t.TempDir()
	open := func(dir string) *Store {
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		s.now = func() time.Time { return time.Unix(86410, 0) }
		t.Cleanup(func() { s.Close() })
		return s
	}
	a, b := open(dir), open(dir)
	g := dropapi.OfflineGrant{ComputeUnits: 1, ID: "0123456789abcdef0123456789abcdef", Epoch: a.Epoch(), Node: "abc123abc123abc",
		App: "d-abc123abc123abc", Deployment: "d-abc123abc123abc-dep-1", Starts: 86400, Ends: 172800,
		Compute: 100, S3: 100, Pricing: dropapi.CreditSettings{EuroMicrosPerCredit: 1000, MarkupPPM: 1000000, EURPerUSDPPM: 1000000}}
	if err := a.Apply(g.Node, g.App, g.Deployment, g); err != nil {
		t.Fatal(err)
	}
	if b.Epoch() != a.Epoch() {
		t.Fatal("processes did not share the durable identity")
	}
	if err := b.SpendCompute(g.ID, 90); err != nil {
		t.Fatal(err)
	}
	if err := b.SpendCompute(g.ID, 11); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("compute overspend %v", err)
	}
	var winners atomic.Int64
	var wg sync.WaitGroup
	for i := range 30 {
		s := []*Store{a, b}[i%2]
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.ReserveS3(g.ID, 10); err == nil {
				winners.Add(1)
			} else if !errors.Is(err, ErrUnavailable) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 10 {
		t.Fatalf("admitted %d requests", winners.Load())
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	a = open(dir)
	if err := a.Apply(g.Node, g.App, g.Deployment, g); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ReserveS3(g.ID, 1); !errors.Is(err, ErrUnavailable) {
		t.Fatal("ambiguous requests refilled after restart", err)
	}
	g.S3++
	if err := a.Apply(g.Node, g.App, g.Deployment, g); !errors.Is(err, ErrUnavailable) {
		t.Fatal("changed replay accepted", err)
	}
	g.S3--
	if err := a.CloseGrant(g.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(g.Node, g.App, g.Deployment, g); err != nil {
		t.Fatal(err)
	}
	if err := a.SpendCompute(g.ID, 1); !errors.Is(err, ErrUnavailable) {
		t.Fatal("closed grant reopened")
	}
	rows, err := a.Receipts()
	if err != nil || len(rows) != 1 || rows[0].Compute != 90 || rows[0].S3 != 100 || !rows[0].Closed {
		t.Fatal(rows, err)
	}
	other := open(filepath.Join(dir, "replacement"))
	if err := other.Apply(g.Node, g.App, g.Deployment, g); err == nil {
		t.Fatal("replacement ledger accepted an old grant")
	}
}

func TestReservationReleasesOnlyObservedDifference(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.now = func() time.Time { return time.Unix(86402, 0) }
	g := dropapi.OfflineGrant{ComputeUnits: 1, ID: "abcdabcdabcdabcdabcdabcdabcdabcd", Node: "abc123abc123abc", App: "d-abc123abc123abc", Deployment: "d-abc123abc123abc-dep-1", Epoch: s.Epoch(), Starts: 86400, Ends: 172800, S3: 50, Pricing: dropapi.CreditSettings{EuroMicrosPerCredit: 1, EURPerUSDPPM: 1, MarkupPPM: 1}}
	if err := s.Apply(g.Node, g.App, g.Deployment, g); err != nil {
		t.Fatal(err)
	}
	obs, err := s.ReserveS3(g.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if err := obs(20); err != nil {
		t.Fatal(err)
	}
	if err := obs(0); !errors.Is(err, ErrUnavailable) {
		t.Fatal("duplicate observation refunded")
	}
	if _, err := s.ReserveS3(g.ID, 31); !errors.Is(err, ErrUnavailable) {
		t.Fatal("overdraft")
	}
	if _, err := s.ReserveS3(g.ID, 30); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Unix(g.Ends, 0) }
	if _, err := s.ReserveS3(g.ID, 0); !errors.Is(err, ErrUnavailable) {
		t.Fatal("expired grant authorized a free request")
	}
}

func TestGrantReservesVersionRetentionAndEgress(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.now = func() time.Time { return time.Unix(86410, 0) }
	g := dropapi.OfflineGrant{ComputeUnits: 1, ID: "abcdabcdabcdabcdabcdabcdabcdabcd", Node: "abc123abc123abc", App: "d-abc123abc123abc", Deployment: "d-abc123abc123abc-dep-1", Epoch: store.Epoch(), Starts: 86400, Ends: 172800, S3: 200000, RetentionDays: 28, Pricing: dropapi.CreditSettings{EuroMicrosPerCredit: 1000000, MarkupPPM: 1000000, EURPerUSDPPM: 1000000}}
	if err := store.Apply(g.Node, g.App, g.Deployment, g); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		observe, err := store.ReserveExchange(g.ID, g.App, g.Deployment, "write", 1<<20, 1<<30, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := observe(0); err != nil {
			t.Fatal(err)
		}
	}
	r, err := store.Receipts()
	if err != nil || len(r) != 1 || r[0].S3 != 46010 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := store.ReserveExchange(g.ID, g.App, "wrong", "read", 10, 0, false); err == nil {
		t.Fatal("cross-deployment request")
	}
}
