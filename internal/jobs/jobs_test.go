package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/db"
)

func tempStore(t *testing.T) *Store {
	t.Helper()
	dir, err := os.MkdirTemp("", "pagent-jobs-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 10; i++ {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	path := filepath.Join(dir, "search.db")
	if err := db.Migrate(path); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestCreateJobDuplicateSubmit(t *testing.T) {
	s := tempStore(t)
	j1, err := s.CreateJob("document.reindex", P1, nil, "reindex:sel1", 3, []string{"/a", "/b"})
	if err != nil {
		t.Fatal(err)
	}
	if j1.ProgressTotal != 2 {
		t.Fatalf("total=%d", j1.ProgressTotal)
	}
	j2, err := s.CreateJob("document.reindex", P1, nil, "reindex:sel1", 3, []string{"/a", "/b"})
	if err != nil {
		t.Fatal(err)
	}
	if j1.ID != j2.ID {
		t.Fatalf("duplicate submit created %s vs %s", j1.ID, j2.ID)
	}
	// after completion the same key may be submitted again (no unique index)
	if err := s.Complete(j1.ID); err != nil {
		t.Fatal(err)
	}
	j3, err := s.CreateJob("document.reindex", P1, nil, "reindex:sel1", 3, []string{"/a"})
	if err != nil {
		t.Fatalf("resubmit after completion blocked: %v", err)
	}
	if j3.ID == j1.ID {
		t.Fatal("resubmit returned the completed job")
	}
}

func TestTwoWorkersNeverShareJobOrItem(t *testing.T) {
	s := tempStore(t)
	j, _ := s.CreateJob("t", P1, nil, "", 3, []string{"a", "b", "c"})

	// worker A claims; worker B must get nothing while the lease is fresh
	gotA, err := s.ClaimNext("wA", time.Minute)
	if err != nil || gotA.ID != j.ID {
		t.Fatalf("A claim: %v", err)
	}
	if _, err := s.ClaimNext("wB", time.Minute); err != ErrNothingToClaim {
		t.Fatalf("B claimed a freshly leased job: %v", err)
	}
	// items: A and B alternate claims, never the same item
	seen := map[string]string{}
	workers := []string{"wA", "wB", "wA", "wB", "wA"}
	for i, w := range workers {
		it, err := s.ClaimItem(j.ID, w, time.Minute)
		if errors.Is(err, ErrNotFound) {
			if i != 3 {
				t.Fatalf("exhausted at claim %d, want 3 items then exhaustion", i)
			}
			break
		}
		if err != nil {
			t.Fatalf("claim item for %s: %v", w, err)
		}
		if prev, dup := seen[it.ID]; dup {
			t.Fatalf("item %s claimed twice (%s and %s)", it.ID, prev, w)
		}
		seen[it.ID] = w
		s.FinishItem(it.ID, StatusCompleted, "", nil, "")
	}
	if len(seen) != 3 {
		t.Fatalf("completed %d distinct items", len(seen))
	}
	j, _ = s.GetJob(j.ID)
	if j.ProgressDone != 3 || j.ProgressTotal != 3 {
		t.Fatalf("progress %d/%d", j.ProgressDone, j.ProgressTotal)
	}
}

func TestPriorityOrdering(t *testing.T) {
	s := tempStore(t)
	s.CreateJob("t", P2, nil, "", 3, nil) // created first
	s.CreateJob("t", P0, nil, "", 3, nil) // created later
	got, err := s.ClaimNext("w", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got.Priority != P0 {
		t.Fatalf("claimed P%d first, want P0", got.Priority)
	}
}

func TestLeaseRecoveryAfterCrash(t *testing.T) {
	s := tempStore(t)
	j, _ := s.CreateJob("t", P1, nil, "", 3, []string{"a", "b"})
	claimed, _ := s.ClaimNext("dead-worker", time.Minute)
	it, _ := s.ClaimItem(claimed.ID, "dead-worker", time.Minute)
	s.FinishItem(it.ID, StatusCompleted, "", nil, "")

	// simulate crash: no heartbeat, lease expires
	doneKey := it.Key
	time.Sleep(1100 * time.Millisecond)
	s.db.SetMaxOpenConns(1) // no-op; keep linters calm
	// force-expire by rewriting lease_until into the past
	if _, err := s.db.Exec("UPDATE ai_jobs SET lease_until=? WHERE job_id=?", time.Now().Unix()-10, j.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE ai_job_items SET lease_until=? WHERE status=?", time.Now().Unix()-10, StatusRunning); err != nil {
		t.Fatal(err)
	}
	n, err := s.RecoverExpired()
	if err != nil || n != 1 {
		t.Fatalf("recovered %d: %v", n, err)
	}
	// a new worker picks it up; completed item "a" stays done
	again, err := s.ClaimNext("w2", time.Minute)
	if err != nil || again.ID != j.ID {
		t.Fatalf("re-claim: %v", err)
	}
	it2, err := s.ClaimItem(j.ID, "w2", time.Minute)
	if err != nil {
		t.Fatalf("resume item: %v", err)
	}
	// claim order is by (created_at, random item id): the surviving item is
	// whichever was not finished before the crash
	if it2.Key == doneKey {
		t.Fatalf("re-claimed the finished item %s", doneKey)
	}
}

func TestCancelRunningJob(t *testing.T) {
	s := tempStore(t)
	j, _ := s.CreateJob("t", P1, nil, "", 3, []string{"a", "b"})
	s.ClaimNext("w", time.Minute)
	s.ClaimItem(j.ID, "w", time.Minute)
	if err := s.RequestCancel(j.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimItem(j.ID, "w", time.Minute); err != ErrJobStopped {
		t.Fatalf("claim after cancel: %v", err)
	}
	if err := s.Cancelled(j.ID); err != nil {
		t.Fatal(err)
	}
	j, _ = s.GetJob(j.ID)
	if j.Status != StatusCancelled {
		t.Fatalf("status %s", j.Status)
	}
	// retry a cancelled job returns items to runnable
	if err := s.Requeue(j.ID); err != nil {
		t.Fatal(err)
	}
	j, _ = s.GetJob(j.ID)
	if j.Status != StatusPending || j.CancelRequested {
		t.Fatalf("after requeue: %s cancel=%v", j.Status, j.CancelRequested)
	}
}

func TestRetryThenFail(t *testing.T) {
	s := tempStore(t)
	j, _ := s.CreateJob("t", P1, nil, "", 2, []string{"a"})
	s.ClaimNext("w", time.Minute)
	if err := s.Requeue(j.ID); err != nil { // attempt 1 failed, retry
		t.Fatal(err)
	}
	again, _ := s.ClaimNext("w", time.Minute)
	if again.Attempts != 2 {
		t.Fatalf("attempts=%d", again.Attempts)
	}
	if err := s.Fail(j.ID, "boom"); err != nil {
		t.Fatal(err)
	}
	j, _ = s.GetJob(j.ID)
	if j.Status != StatusFailed || j.ErrorMessage != "boom" {
		t.Fatalf("final: %s %q", j.Status, j.ErrorMessage)
	}
	// a failed job must not be claimable
	if _, err := s.ClaimNext("w", time.Minute); err != ErrNothingToClaim {
		t.Fatalf("failed job claimable: %v", err)
	}
}

func TestSchedulerEndToEnd(t *testing.T) {
	s := tempStore(t)
	var mu sync.Mutex
	processed := map[string]int{}
	exec := ExecutorFunc(func(ctx context.Context, j Job, st *Store) error {
		for {
			it, err := st.ClaimItem(j.ID, "sched", time.Minute)
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if it.Key == "bad" {
				st.FinishItem(it.ID, StatusFailed, "", nil, "mock failure")
				continue // a failing item must not stop the others
			}
			mu.Lock()
			processed[it.Key]++
			mu.Unlock()
			st.FinishItem(it.ID, StatusCompleted, "done", nil, "")
		}
	})
	sc := NewScheduler(s, exec, nil)
	sc.poll = 50 * time.Millisecond
	sc.lease = 30 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	go sc.Run(ctx)

	j, err := s.CreateJob("t", P1, nil, "e2e", 3, []string{"a", "bad", "c"})
	if err != nil {
		t.Fatal(err)
	}
	sc.Notify()
	deadline := time.Now().Add(5 * time.Second)
	var done *Job
	for time.Now().Before(deadline) {
		g, err := s.GetJob(j.ID)
		if err != nil {
			t.Fatal(err)
		}
		if g.Status == StatusCompleted {
			done = g

			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if done == nil {
		t.Fatal("job never completed")
	}
	if done.ProgressDone != 2 || done.ProgressTotal != 3 {
		t.Fatalf("progress %d/%d (failed item must not count as done)", done.ProgressDone, done.ProgressTotal)
	}
	mu.Lock()
	defer mu.Unlock()
	if processed["a"] != 1 || processed["c"] != 1 {
		t.Fatalf("processed: %v", processed)
	}
	if _, ok := processed["bad"]; ok {
		t.Fatal("failed item was counted as processed")
	}
	if len(processed) != 2 {
		t.Fatalf("scheduler reprocessed items: %v", processed)
	}
}

func TestJobHistory(t *testing.T) {
	s := tempStore(t)
	j, _ := s.CreateJob("t", P1, nil, "hist", 3, []string{"a"})
	s.ClaimNext("w", time.Minute)
	s.Complete(j.ID)
	evs, err := s.Events(j.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) < 2 { // created + completed
		t.Fatalf("events: %d", len(evs))
	}
	list, err := s.ListJobs(StatusCompleted, 0)
	if err != nil || len(list) != 1 || list[0].ID != j.ID {
		t.Fatalf("history list: %v", err)
	}
	items, err := s.Items(j.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("items: %v", err)
	}
}
