package nodescheduler

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/leakscan"
)

func TestStoreSyncPreservesNextAtAndValidatesInput(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const appA = "d-aaaaaaaaaaaaaaa"
	const depA = "d-aaaaaaaaaaaaaaa-dep-1"
	const appB = "d-bbbbbbbbbbbbbbb"
	const depB = "d-bbbbbbbbbbbbbbb-dep-1"

	t0 := time.Date(2026, 12, 4, 10, 0, 10, 0, time.UTC)
	refused, err := store.Sync([]SyncApp{
		{
			AppID:        appA,
			DeploymentID: depA,
			Active:       true,
			Schedules: []dropapi.DesiredSchedule{{
				ID:         "sched0000000001",
				Name:       "every-five",
				CronExpr:   "*/5 * * * *",
				Timezone:   "UTC",
				JobName:    "sync",
				ParamsJSON: `{"batch":10}`,
				TimeoutSec: 60,
			}},
		},
	}, nil, t0)
	if err != nil || len(refused) != 0 {
		t.Fatalf("initial sync: err=%v refused=%+v", err, refused)
	}
	next1, ok, err := store.NextDueTime()
	if err != nil || !ok || next1 != time.Date(2026, 12, 4, 10, 5, 0, 0, time.UTC).Unix() {
		t.Fatalf("next1 = %d (ok=%v err=%v)", next1, ok, err)
	}

	// Re-sync unchanged schedule 4 minutes later: next_at must stay pinned at 10:05.
	t1 := time.Date(2026, 12, 4, 10, 4, 30, 0, time.UTC)
	refused, err = store.Sync([]SyncApp{
		{
			AppID:        appA,
			DeploymentID: depA,
			Active:       true,
			Schedules: []dropapi.DesiredSchedule{{
				ID:         "sched0000000001",
				Name:       "every-five",
				CronExpr:   "*/5 * * * *",
				Timezone:   "UTC",
				JobName:    "sync",
				ParamsJSON: `{"batch":10}`,
				TimeoutSec: 60,
			}},
		},
		{
			AppID:        appB,
			DeploymentID: depB,
			Active:       true,
			Schedules: []dropapi.DesiredSchedule{{
				ID:         "sched0000000002",
				Name:       "bad-tz",
				CronExpr:   "0 * * * *",
				Timezone:   "../etc/passwd",
				JobName:    "bad",
				ParamsJSON: "{}",
				TimeoutSec: 60,
			}},
		},
	}, nil, t1)
	if err != nil {
		t.Fatal(err)
	}
	if _, badB := refused[appB]; !badB {
		t.Fatalf("expected invalid schedule on appB to be refused, got %+v", refused)
	}
	if _, badA := refused[appA]; badA {
		t.Fatalf("appA should not be affected by appB refusal: %+v", refused)
	}
	next2, ok, err := store.NextDueTime()
	if err != nil || !ok || next2 != next1 {
		t.Fatalf("unchanged schedule next_at changed: got %d want %d", next2, next1)
	}

	// Changing cron_expr recomputes next_at.
	refused, err = store.Sync([]SyncApp{
		{
			AppID:        appA,
			DeploymentID: depA,
			Active:       true,
			Schedules: []dropapi.DesiredSchedule{{
				ID:         "sched0000000001",
				Name:       "every-five",
				CronExpr:   "30 11 * * *",
				Timezone:   "UTC",
				JobName:    "sync",
				ParamsJSON: `{"batch":10}`,
				TimeoutSec: 60,
			}},
		},
	}, nil, t1)
	if err != nil || len(refused) != 0 {
		t.Fatalf("update sync: err=%v refused=%+v", err, refused)
	}
	next3, ok, err := store.NextDueTime()
	if err != nil || !ok || next3 != time.Date(2026, 12, 4, 11, 30, 0, 0, time.UTC).Unix() {
		t.Fatalf("updated next_at = %d (ok=%v err=%v)", next3, ok, err)
	}

	// Handoff disables firing.
	if _, err := store.Sync([]SyncApp{{
		AppID:        appA,
		DeploymentID: depA,
		Active:       false,
		Handoff:      42,
		Schedules:    nil,
	}}, nil, t1); err != nil {
		t.Fatal(err)
	}
	if _, hasAny, err := store.NextDueTime(); err != nil || hasAny {
		t.Fatalf("expected no active schedules after handoff, got hasAny=%v err=%v", hasAny, err)
	}

	leakscan.Require(t, []leakscan.Sentinel{{Label: "node-secret", Value: "synthetic-secret-sentinel-99"}}, leakscan.Path(filepath.Join(dir, dbFilename)))
}

func TestRunnerFiresSingleFlightAndCancelsOnHandoff(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const appA = "d-aaaaaaaaaaaaaaa"
	const depA = "d-aaaaaaaaaaaaaaa-dep-1"

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	setNow := func(v time.Time) {
		clockMu.Lock()
		now = v
		clockMu.Unlock()
	}

	if _, err := store.Sync([]SyncApp{{
		AppID:        appA,
		DeploymentID: depA,
		Active:       true,
		Schedules: []dropapi.DesiredSchedule{{
			ID:         "sched0000000010",
			Name:       "every-minute",
			CronExpr:   "* * * * *",
			Timezone:   "UTC",
			JobName:    "tick",
			ParamsJSON: `{"k":"v"}`,
			TimeoutSec: 30,
		}},
	}}, nil, getNow()); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{}, 2)
	release := make(chan struct{})
	receiptCh := make(chan struct{}, 4)
	var calls atomic.Int32

	r := NewRunner(RunnerOptions{
		Store:     store,
		IsApplied: func(a, d string) bool { return a == appA && d == depA },
		Now:       getNow,
		OnReceipt: func() { receiptCh <- struct{}{} },
		Dispatch: func(ctx context.Context, run DueRun, deliveryID string) (int, int64, string, bool) {
			calls.Add(1)
			started <- struct{}{}
			select {
			case <-release:
				return 200, 15, "", true
			case <-ctx.Done():
				return 0, 5, "cancelled", false
			}
		},
	})

	ctx := context.Background()
	// Advance past 10:01:00 -> fires first run.
	setNow(time.Date(2026, 12, 4, 10, 1, 5, 0, time.UTC))
	r.Tick(ctx)
	<-started

	if got := r.ActiveForApp(appA); got != 1 {
		t.Fatalf("ActiveForApp = %d, want 1", got)
	}

	// Advance to 10:02:05 while first run is still active -> single-flight skips overlap.
	setNow(time.Date(2026, 12, 4, 10, 2, 5, 0, time.UTC))
	r.Tick(ctx)
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected single-flight to skip overlapping run, calls=%d", got)
	}

	// Release first run and verify receipt persisted & acknowledged.
	close(release)
	<-receiptCh
	r.Wait()

	pending, err := store.PendingReceipts(10)
	if err != nil || len(pending) != 1 || !pending[0].Success || pending[0].StatusCode != 200 || pending[0].ScheduleID != "sched0000000010" {
		t.Fatalf("pending receipts = %+v (%v)", pending, err)
	}
	if err := store.AckReceipts([]string{pending[0].ID}); err != nil {
		t.Fatal(err)
	}
	pending, err = store.PendingReceipts(10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("expected 0 pending receipts after ack, got %+v (%v)", pending, err)
	}

	// Verify CancelApp cancels an in-flight run during move handoff.
	release2 := make(chan struct{})
	r.dispatch = func(ctx context.Context, run DueRun, deliveryID string) (int, int64, string, bool) {
		started <- struct{}{}
		select {
		case <-release2:
			return 200, 1, "", true
		case <-ctx.Done():
			return 0, 2, "cancelled", false
		}
	}
	setNow(time.Date(2026, 12, 4, 10, 3, 5, 0, time.UTC))
	r.Tick(ctx)
	<-started
	r.CancelApp(appA)
	<-receiptCh
	r.Wait()
	if got := r.ActiveForApp(appA); got != 0 {
		t.Fatalf("ActiveForApp after cancel = %d, want 0", got)
	}
}
