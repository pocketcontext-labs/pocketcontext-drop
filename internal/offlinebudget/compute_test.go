package offlinebudget

import (
	"errors"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

func TestComputePrepaymentIsStickyAndDeploymentScoped(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(86420, 0)
	s.now = func() time.Time { return now }
	g := dropapi.OfflineGrant{ID: "abcdef0123456789abcdef0123456789", Node: "abc123abc123abc", Epoch: s.Epoch(), App: "d-abc123abc123abc", Deployment: "d-abc123abc123abc-dep-1", Starts: 86400, Ends: 172800, ComputeUnits: 2, Compute: 2778, Pricing: dropapi.CreditSettings{EuroMicrosPerCredit: 1, EURPerUSDPPM: 1, MarkupPPM: 1}}
	if err = s.EnrollCompute(g.App, g.Deployment); err != nil {
		t.Fatal(err)
	}
	if _, err = s.PrepayCompute(g.App, g.Deployment, now); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unfunded %v", err)
	}
	if err = s.Apply(g.Node, g.App, g.Deployment, g); err != nil {
		t.Fatal(err)
	}
	other := g.App + "-dep-2"
	if _, err = s.PrepayCompute(g.App, other, now); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("wrong deployment %v", err)
	}
	until, err := s.PrepayCompute(g.App, g.Deployment, now)
	if err != nil || until.Sub(now) != 5*time.Second {
		t.Fatalf("window %v %v", until, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenComputeGuard(dir, g.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.now = func() time.Time { return now }
	if err = s.Apply(g.Node, g.App, g.Deployment, g); err != nil {
		t.Fatal(err)
	}
	if _, err = s.PrepayCompute(g.App, g.Deployment, now); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("replayed compute %v", err)
	}
	if err = s.CloseGrant(g.ID); err != nil {
		t.Fatal(err)
	}
	if yes, err := s.ComputeEnrolled(g.App, g.Deployment); !yes || err != nil {
		t.Fatalf("enrollment lost %v %v", yes, err)
	}
	if yes, err := s.ComputeEnrolled(g.App, other); yes || err != nil {
		t.Fatalf("legacy deployment enrolled %v %v", yes, err)
	}
	if _, err = OpenComputeGuard(dir, "11111111111111111111111111111111"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("epoch mismatch %v", err)
	}
	if _, err = OpenComputeGuard(t.TempDir(), g.Epoch); err == nil {
		t.Fatal("missing ledger became spendable")
	}
}

func TestExclusiveProvisionKeepsPinnedDiskIdentity(t *testing.T) {
	dir := t.TempDir()
	if _, err := ProvisionedEpoch(dir); err == nil {
		t.Fatal("missing ledger read as initialized")
	}
	epoch, err := Provision(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Provision(dir); err == nil {
		t.Fatal("reprovision replaced active ledger")
	}
	identity, err := ProvisionedEpoch(dir)
	if err != nil || identity != epoch {
		t.Fatalf("published identity %s %v", identity, err)
	}
	store, err := OpenComputeGuard(dir, epoch)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	replacement := t.TempDir()
	newEpoch, err := Provision(replacement)
	if err != nil || epoch == newEpoch {
		t.Fatalf("replacement identity %s %v", newEpoch, err)
	}
	if _, err := OpenComputeGuard(replacement, epoch); err == nil {
		t.Fatal("replacement opened under old pin")
	}
}
