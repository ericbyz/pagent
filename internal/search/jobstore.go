// jobstore persists the indexer's runs in the V2 job scheduler tables
// (ai_jobs / ai_job_items). The indexer keeps driving its own loop — the
// tracker records items, checkpoints and history so a restart resumes at
// the interrupted file instead of starting over (V2 M03, phase 2:
// document.reindex only; further job types move onto the generic
// scheduler in phase 3). See docs/architecture-v2.md §4.
package search

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/ericbyz/pagent/internal/jobs"
	"github.com/ericbyz/pagent/internal/media"
)

// ReindexJobType is the only job type in phase 2.
const ReindexJobType = "document.reindex"

// SetJobStore attaches the persistent job store (nil = in-memory only).
func (ix *Indexer) SetJobStore(js *jobs.Store) { ix.jobStore = js }

// reindexPayload round-trips the start options so an interrupted job can
// be resumed without re-deriving them.
type reindexPayload struct {
	Paths   []string `json:"paths"`
	Media   bool     `json:"media"`
	LowCPU  bool     `json:"low_cpu"`
	Refresh bool     `json:"refresh_media"`
}

func reindexKey(paths []string, opts MediaOptions) string {
	h := sha256.New()
	for _, p := range paths {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	if opts.Enabled {
		h.Write([]byte("m1"))
	}
	if opts.LowCPU {
		h.Write([]byte("l1"))
	}
	if opts.Refresh {
		h.Write([]byte("r1"))
	}
	return ReindexJobType + ":" + hex.EncodeToString(h.Sum(nil))
}

// jobTracker mirrors one indexer run into the job store. All methods are
// nil-receiver-safe: without a store the indexer behaves exactly as before.
type jobTracker struct {
	ix      *Indexer
	store   *jobs.Store
	id      string
	lease   time.Duration
	lastCut time.Time
}

// beginJob creates the job row for a new run. When the same selection is
// already active it returns the existing tracker with existing=true, so
// the caller can refuse politely instead of piling up duplicate rows.
func (ix *Indexer) beginJob(paths []string, opts MediaOptions) (*jobTracker, bool, error) {
	if ix.jobStore == nil {
		return nil, false, nil
	}
	if j, err := ix.jobStore.ActiveJobByKey(reindexKey(paths, opts)); err == nil {
		return &jobTracker{ix: ix, store: ix.jobStore, id: j.ID, lease: 2 * time.Minute}, true, nil
	}
	data, _ := json.Marshal(reindexPayload{Paths: paths, Media: opts.Enabled,
		LowCPU: opts.LowCPU, Refresh: opts.Refresh})
	j, err := ix.jobStore.CreateJob(ReindexJobType, jobs.P1, data,
		reindexKey(paths, opts), 3, nil)
	if err != nil {
		return nil, false, err
	}
	return &jobTracker{ix: ix, store: ix.jobStore, id: j.ID, lease: 2 * time.Minute}, false, nil
}

// SubmitReindex starts a tracked reindex and returns its job id (used by
// POST /api/jobs).
func (ix *Indexer) SubmitReindex(paths []string, opts MediaOptions) (string, error) {
	ix.submitMu.Lock()
	defer ix.submitMu.Unlock()
	if ix.jobStore == nil {
		return "", errors.New("job store not available")
	}
	if err := ix.validateSelection(paths, opts); err != nil {
		return "", err
	}
	ix.mu.Lock()
	running := ix.running.Load()
	ix.mu.Unlock()
	if running {
		return "", errors.New("已有索引任务运行中")
	}
	tr, existing, err := ix.beginJob(paths, opts)
	if err != nil {
		return "", err
	}
	if existing {
		return tr.id, errors.New("已有相同范围的索引任务在排队或运行中")
	}
	if err := ix.startWith(context.Background(), paths, true, opts, tr, ""); err != nil {
		tr.finish(context.Background(), err)
		return tr.id, err
	}
	return tr.id, nil
}

// discovered registers the work queue as items (once, after directory
// discovery) and caches the item id per path.
func (t *jobTracker) discovered(queue []taskFile) {
	if t == nil || len(queue) == 0 {
		return
	}
	keys := make([]string, len(queue))
	for i, f := range queue {
		keys[i] = f.Path
	}
	if err := t.store.AddItems(t.id, keys); err != nil {
		t.log("add items", err)
	}
}

// beat refreshes the lease at most once per minute (files can legitimately
// take much longer than the lease itself — media extraction is 45 min).
func (t *jobTracker) beat() {
	if t == nil {
		return
	}
	if time.Since(t.lastCut) < time.Minute {
		return
	}
	t.lastCut = time.Now()
	if err := t.store.HeartbeatJob(t.id, t.lease); err != nil {
		t.log("heartbeat", err)
	}
}

func (t *jobTracker) itemDone(path, stage string) {
	if t == nil {
		return
	}
	if it, err := t.store.ItemByKey(t.id, path); err == nil {
		if err := t.store.FinishItem(it.ID, jobs.StatusCompleted, stage, nil, ""); err != nil {
			t.log("finish item", err)
		}
	}
}

func (t *jobTracker) itemFailed(path string, reason error) {
	if t == nil {
		return
	}
	it, getErr := t.store.ItemByKey(t.id, path)
	if getErr != nil {
		return
	}
	if ferr := t.store.FinishItem(it.ID, jobs.StatusFailed, "", nil, reason.Error()); ferr != nil {
		t.log("fail item", ferr)
	}
}

// finish finalizes the job row to match the run outcome. Remaining
// PENDING items are closed as superseded: the finished run re-checked
// every discovered file, so anything still pending was not needed.
func (t *jobTracker) finish(ctx context.Context, systemic error) {
	if t == nil {
		return
	}
	switch {
	case ctx.Err() != nil:
		t.store.Cancelled(t.id)
	case systemic != nil:
		t.store.Fail(t.id, systemic.Error())
	default:
		if _, err := t.store.CancelPendingItems(t.id, "superseded"); err != nil {
			t.log("close pending", err)
		}
		t.store.Complete(t.id)
	}
}

func (t *jobTracker) log(what string, err error) {
	if t != nil && t.ix != nil && t.ix.logger != nil {
		t.ix.logger.Warn("jobs: "+what, "job", t.id, "err", err)
	}
}

// ResumeInterrupted reclaims reindex jobs interrupted by a restart or
// requeued after a failure: expired leases are recovered, then every
// PENDING job of the type is resumed under its original identity with its
// remaining items. Safe to call at every boot; runs resume in the
// background like user-triggered scans. Returns resumed job count.
func (ix *Indexer) ResumeInterrupted() int {
	ix.submitMu.Lock()
	defer ix.submitMu.Unlock()
	if ix.jobStore == nil {
		return 0
	}
	if _, err := ix.jobStore.RecoverExpired(); err != nil {
		ix.logger.Warn("jobs: recover", "err", err)
	}
	js, err := ix.jobStore.JobsByType(ReindexJobType)
	if err != nil {
		ix.logger.Warn("jobs: list", "err", err)
		return 0
	}
	resumed := 0
	for _, j := range js {
		if j.Status != jobs.StatusPending {
			continue
		}
		if ix.running.Load() {
			break // one indexer run at a time; the job stays claimable
		}
		var p reindexPayload
		if err := json.Unmarshal(j.Payload, &p); err != nil || len(p.Paths) == 0 {
			ix.jobStore.Fail(j.ID, "resume: unreadable payload")
			continue
		}
		opts := MediaOptions{Enabled: p.Media, LowCPU: p.LowCPU, Refresh: p.Refresh}
		if err := ix.validateSelection(p.Paths, opts); err != nil {
			ix.jobStore.Fail(j.ID, err.Error())
			continue
		}
		claimed, err := ix.jobStore.ClaimJobByID(j.ID, "resume", 2*time.Minute)
		if err != nil {
			continue // someone else took it / no longer resumable
		}
		tr := &jobTracker{ix: ix, store: ix.jobStore, id: claimed.ID, lease: 2 * time.Minute}
		if err := ix.startWith(context.Background(), p.Paths, true, opts, tr, ""); err != nil {
			// start refused (busy etc.) — give the job back
			ix.jobStore.Requeue(j.ID)
			continue
		}
		resumed++
	}
	if resumed > 0 {
		ix.logger.Info("jobs: resumed interrupted reindex jobs", "count", resumed)
	}
	return resumed
}

// RetryJob requeues a finished reindex job and resumes it under its
// original identity (used by POST /api/jobs/{id}/retry).
func (ix *Indexer) RetryJob(jobID string) error {
	if ix.jobStore == nil {
		return errors.New("job store not available")
	}
	if err := ix.jobStore.Requeue(jobID); err != nil {
		return err
	}
	return nil
}

// SetMediaSink attaches the annotation recorder (nil = annotations are
// dropped; indexing still works exactly as before).
func (ix *Indexer) SetMediaSink(fn func(path, kind string, size, mtime int64, res media.Result)) {
	ix.mediaSink = fn
}
