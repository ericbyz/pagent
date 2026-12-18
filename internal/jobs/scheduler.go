package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// Executor performs one job type. It pulls items from the store itself so
// progress checkpoints stay item-granular (V2 §5.3) and long jobs unwind
// quickly when ctx is cancelled or ClaimItem returns ErrJobStopped.
type Executor interface {
	Execute(ctx context.Context, j Job, s *Store) error
}

// ExecutorFunc adapts a function to Executor.
type ExecutorFunc func(ctx context.Context, j Job, s *Store) error

// Execute implements Executor.
func (f ExecutorFunc) Execute(ctx context.Context, j Job, s *Store) error { return f(ctx, j, s) }

// Scheduler drives registered executors. Single-flight per process (V2
// phase 2): one job at a time, priority-ordered, with lease heartbeat and
// crash recovery. Future multi-worker deployments reuse the same store
// semantics.
type Scheduler struct {
	store    *Store
	executor Executor // nil executor = queue persists jobs without running them
	// ClaimTypes limits claiming to these job types (driver-managed types
	// like document.reindex stay out of the generic scheduler); empty = all.
	ClaimTypes []string
	workerID   string
	lease      time.Duration
	poll       time.Duration
	logger     *slog.Logger

	mu   sync.Mutex
	cur  string // currently running job id ("")
	wake chan struct{}
}

// NewScheduler builds a scheduler over the store. executor may be nil for
// persistence-only deployments (API creates/reports jobs, a future worker
// claims them).
func NewScheduler(store *Store, executor Executor, logger *slog.Logger) *Scheduler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Scheduler{
		store:    store,
		executor: executor,
		workerID: "host-" + newID("w"),
		lease:    2 * time.Minute,
		poll:     2 * time.Second,
		logger:   logger,
		wake:     make(chan struct{}, 1),
	}
}

// Notify wakes the scheduler loop (used right after a job is submitted).
func (sc *Scheduler) Notify() {
	select {
	case sc.wake <- struct{}{}:
	default:
	}
}

// RunningJob reports the job id currently executing ("" when idle).
func (sc *Scheduler) RunningJob() string {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.cur
}

// Run blocks until ctx is cancelled. On every pass it recovers expired
// leases, claims the next runnable job and executes it with heartbeat and
// cancellation polling.
func (sc *Scheduler) Run(ctx context.Context) {
	if _, err := sc.store.RecoverExpired(); err != nil {
		sc.logger.Warn("jobs: boot recovery failed", "err", err)
	}
	for {
		if ctx.Err() != nil {
			return
		}
		recovered, err := sc.store.RecoverExpired()
		if err != nil {
			sc.logger.Warn("jobs: recovery", "err", err)
		}
		if recovered > 0 {
			sc.logger.Info("jobs: recovered expired leases", "jobs", recovered)
		}
		j, err := sc.store.ClaimNext(sc.workerID, sc.lease, sc.ClaimTypes...)
		switch {
		case err == nil:
			sc.runOne(ctx, *j)
			continue // immediately look for the next job
		case err == ErrNothingToClaim:
			// idle: wait for a wake-up or the poll tick
		default:
			sc.logger.Warn("jobs: claim", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-sc.wake:
		case <-time.After(sc.poll):
		}
	}
}

// runOne executes a claimed job with heartbeat + cancel polling, then
// finalizes it (complete / retry / fail / cancelled / paused).
func (sc *Scheduler) runOne(ctx context.Context, j Job) {
	sc.mu.Lock()
	sc.cur = j.ID
	sc.mu.Unlock()
	defer func() {
		sc.mu.Lock()
		sc.cur = ""
		sc.mu.Unlock()
	}()

	execCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// heartbeat + cancellation poll while the executor works
	done := make(chan struct{})
	execDone := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(sc.lease / 3)
		defer tick.Stop()
		for {
			select {
			case <-execCtx.Done():
				return
			case <-execDone:
				return
			case <-tick.C:
			}
			fresh, err := sc.store.GetJob(j.ID)
			if err != nil {
				continue
			}
			if fresh.CancelRequested {
				cancel() // executor unwinds via ctx / ErrJobStopped
				continue
			}
			if err := sc.store.HeartbeatJob(j.ID, sc.lease); err != nil {
				sc.logger.Warn("jobs: heartbeat", "job", j.ID, "err", err)
			}
		}
	}()

	sc.logger.Info("jobs: executing", "job", j.ID, "type", j.Type, "attempt", j.Attempts)
	execErr := sc.execute(execCtx, j)
	close(execDone)
	<-done

	final, err := sc.store.GetJob(j.ID)
	if err != nil {
		sc.logger.Error("jobs: reload after execute", "job", j.ID, "err", err)
		return
	}
	switch {
	case final.CancelRequested:
		sc.store.Cancelled(j.ID)
		sc.logger.Info("jobs: cancelled", "job", j.ID)
	case execErr == ErrJobStopped:
		sc.store.Paused(j.ID)
	case execErr != nil:
		if ctx.Err() != nil {
			// process is shutting down: keep the job requeueable, do not
			// burn an attempt on shutdown
			sc.store.Requeue(j.ID)
			return
		}
		if final.Attempts < final.MaxAttempts {
			sc.store.Requeue(j.ID)
			sc.logger.Warn("jobs: failed, will retry", "job", j.ID, "err", execErr,
				"attempt", final.Attempts, "max", final.MaxAttempts)
			return
		}
		sc.store.Fail(j.ID, execErr.Error())
		sc.logger.Warn("jobs: failed permanently", "job", j.ID, "err", execErr)
	default:
		sc.store.Complete(j.ID)
		sc.logger.Info("jobs: completed", "job", j.ID)
	}
}

// execute invokes the executor, mapping a panics to errors so one bad job
// cannot take the scheduler down.
func (sc *Scheduler) execute(ctx context.Context, j Job) (err error) {
	if sc.executor == nil {
		return fmt.Errorf("jobs: no executor registered for %s", j.Type)
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("jobs: executor panic: %v", r)
		}
	}()
	return sc.executor.Execute(ctx, j, sc.store)
}
