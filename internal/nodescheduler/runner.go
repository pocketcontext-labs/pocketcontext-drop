package nodescheduler

import (
	"context"
	"sync"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const (
	defaultMaxConcurrentRuns = 4
	maxIdleSleep             = time.Minute
)

// DispatchFunc delivers one cron webhook payload to a local guest microVM and
// returns the HTTP status code, elapsed milliseconds, bounded error reason,
// and whether the run succeeded (2xx).
type DispatchFunc func(ctx context.Context, run DueRun, deliveryID string) (statusCode int, durationMs int64, errReason string, ok bool)

// Runner evaluates locally persisted schedules in Store and dispatches due runs
// independently of control-plane connectivity.
type Runner struct {
	store     *Store
	isApplied func(appID, deploymentID string) bool
	dispatch  DispatchFunc
	onReceipt func()
	now       func() time.Time
	logf      func(string, ...any)

	wake chan struct{}
	sem  chan struct{}

	mu            sync.Mutex
	inFlight      map[string]context.CancelFunc
	inFlightByApp map[string]map[string]context.CancelFunc
	wg            sync.WaitGroup
}

// RunnerOptions configures a local cron Runner.
type RunnerOptions struct {
	Store         *Store
	IsApplied     func(appID, deploymentID string) bool
	Dispatch      DispatchFunc
	OnReceipt     func()
	Now           func() time.Time
	Logf          func(string, ...any)
	MaxConcurrent int
}

// NewRunner constructs a Runner backed by Store.
func NewRunner(opts RunnerOptions) *Runner {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logf := opts.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	maxConc := opts.MaxConcurrent
	if maxConc < 1 {
		maxConc = defaultMaxConcurrentRuns
	}
	return &Runner{
		store:         opts.Store,
		isApplied:     opts.IsApplied,
		dispatch:      opts.Dispatch,
		onReceipt:     opts.OnReceipt,
		now:           nowFn,
		logf:          logf,
		wake:          make(chan struct{}, 1),
		sem:           make(chan struct{}, maxConc),
		inFlight:      map[string]context.CancelFunc{},
		inFlightByApp: map[string]map[string]context.CancelFunc{},
	}
}

// Notify wakes the scheduler loop after schedules change in Store.
func (r *Runner) Notify() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// CancelApp cancels all currently in-flight cron runs for appID (used when an
// app enters move handoff or stops).
func (r *Runner) CancelApp(appID string) {
	r.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(r.inFlightByApp[appID]))
	for _, cancel := range r.inFlightByApp[appID] {
		cancels = append(cancels, cancel)
	}
	r.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// ActiveForApp reports how many local cron runs are currently in flight for appID.
func (r *Runner) ActiveForApp(appID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.inFlightByApp[appID])
}

// Wait blocks until all in-flight dispatched runs finish.
func (r *Runner) Wait() { r.wg.Wait() }

// Run drives the event-driven scheduler loop until ctx ends, then waits for
// active runs to exit.
func (r *Runner) Run(ctx context.Context) {
	defer r.wg.Wait()
	for {
		if ctx.Err() != nil {
			return
		}
		r.Tick(ctx)
		nextAt, hasAny, err := r.store.NextDueTime()
		if err != nil {
			r.logf("node scheduler: reading next due time: %v", err)
		}
		delay := maxIdleSleep
		if err == nil && hasAny {
			d := time.Unix(nextAt, 0).Sub(r.now())
			if d < 0 {
				d = 0
			}
			if d < delay {
				delay = d
			}
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-r.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// Tick evaluates due schedules once at r.now() and launches bounded workers for
// each due run whose target deployment is locally applied.
func (r *Runner) Tick(ctx context.Context) {
	now := r.now()
	due, err := r.store.TakeDue(now)
	if err != nil {
		if ctx.Err() == nil {
			r.logf("node scheduler: taking due schedules: %v", err)
		}
		return
	}
	for _, run := range due {
		if ctx.Err() != nil {
			return
		}
		if r.isApplied != nil && !r.isApplied(run.AppID, run.DeploymentID) {
			continue
		}
		r.launch(ctx, run)
	}
}

func (r *Runner) launch(ctx context.Context, run DueRun) {
	r.mu.Lock()
	if _, busy := r.inFlight[run.ScheduleID]; busy {
		r.mu.Unlock()
		return
	}
	select {
	case r.sem <- struct{}{}:
	default:
		r.mu.Unlock()
		r.logf("node scheduler: worker pool full; skipping due run for schedule %s", run.ScheduleID)
		return
	}
	sec := run.TimeoutSec
	if sec < 1 || sec > dropapi.MaxCronTimeoutSec {
		sec = dropapi.DefaultCronTimeoutSec
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(sec)*time.Second)
	r.inFlight[run.ScheduleID] = cancel
	if r.inFlightByApp[run.AppID] == nil {
		r.inFlightByApp[run.AppID] = map[string]context.CancelFunc{}
	}
	r.inFlightByApp[run.AppID][run.ScheduleID] = cancel
	r.wg.Add(1)
	r.mu.Unlock()

	go func() {
		defer func() {
			cancel()
			r.mu.Lock()
			delete(r.inFlight, run.ScheduleID)
			if m := r.inFlightByApp[run.AppID]; m != nil {
				delete(m, run.ScheduleID)
				if len(m) == 0 {
					delete(r.inFlightByApp, run.AppID)
				}
			}
			r.mu.Unlock()
			<-r.sem
			r.wg.Done()
		}()
		deliveryID, err := GenerateRunID()
		if err != nil {
			r.logf("node scheduler: generating run id: %v", err)
			return
		}
		statusCode, durationMs, errReason, ok := r.dispatch(runCtx, run, deliveryID)
		finishedAt := r.now().Unix()
		receipt := dropapi.CronReceipt{
			ID:           deliveryID,
			ScheduleID:   run.ScheduleID,
			AppID:        run.AppID,
			DeploymentID: run.DeploymentID,
			JobName:      run.JobName,
			ScheduledAt:  run.ScheduledAt,
			FinishedAt:   finishedAt,
			Success:      ok,
			StatusCode:   statusCode,
			DurationMs:   max(int64(0), durationMs),
			Error:        errReason,
		}
		if err := r.store.SaveReceipt(receipt); err != nil {
			r.logf("node scheduler: saving cron receipt %s: %v", deliveryID, err)
			return
		}
		if r.onReceipt != nil {
			r.onReceipt()
		}
	}()
}
