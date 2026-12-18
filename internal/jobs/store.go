package jobs

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver (CGO_ENABLED=0 builds)
)

// Store is the SQLite-backed job repository. All claim/lease transitions
// run inside transactions so two workers can never take the same job or
// item (V2 §5.4).
type Store struct {
	db *sql.DB
}

// Open connects to the job store (same database file as the registry and
// the chunk index; the schema must have been migrated first).
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // serialize writers; SQLite is single-writer anyway
	for _, pragma := range []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL"} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &Store{db: db}, nil
}

// Close releases the database.
func (s *Store) Close() error { return s.db.Close() }

func newID(prefix string) string {
	b := make([]byte, 8)
	rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}

func now() int64 { return time.Now().Unix() }

// activeStatuses lists the statuses that make an idempotency key "taken".
var activeStatuses = []string{StatusPending, StatusRunning, StatusPaused}

// CreateJob inserts a job with its items in one transaction. When a job
// with the same idempotency key is still active, that existing job is
// returned instead (duplicate submit protection, V2 acceptance "相同任务
// 不会重复执行"). items are item keys (paths); stage defaults empty.
func (s *Store) CreateJob(jobType string, priority int, payload []byte,
	idempotencyKey string, maxAttempts int, items []string) (*Job, error) {
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	if len(payload) == 0 {
		payload = []byte("{}") // payload_json is NOT NULL
	}
	if idempotencyKey != "" {
		if j, err := s.ActiveJobByKey(idempotencyKey); err == nil {
			return j, nil
		} else if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	j := &Job{
		ID: newID("job"), Type: jobType, Priority: priority,
		Status: StatusPending, IdempotencyKey: idempotencyKey,
		Payload: payload, MaxAttempts: maxAttempts,
		ProgressTotal: len(items), CreatedAt: now(), UpdatedAt: now(),
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO ai_jobs
		(job_id,job_type,priority,status,idempotency_key,payload_json,progress_total,attempts,max_attempts,cancel_requested,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		j.ID, j.Type, j.Priority, j.Status, j.IdempotencyKey, j.Payload,
		j.ProgressTotal, 0, maxAttempts, 0, j.CreatedAt, j.UpdatedAt); err != nil {
		return nil, err
	}
	for _, key := range items {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO ai_job_items
			(item_id,job_id,item_key,source_path,stage,status,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?)`,
			newID("itm"), j.ID, key, key, "", StatusPending, j.CreatedAt, j.UpdatedAt); err != nil {
			return nil, err
		}
	}
	if err := s.insertEventTx(tx, j.ID, "", "job_created", jobType, nil); err != nil {
		return nil, err
	}
	return j, tx.Commit()
}

// ActiveJobByKey returns the active (pending/running/paused) job for a key.
func (s *Store) ActiveJobByKey(key string) (*Job, error) {
	return scanJob(s.db.QueryRow(`SELECT `+jobCols+` FROM ai_jobs
		WHERE idempotency_key=? AND status IN (?,?,?)
		ORDER BY created_at DESC LIMIT 1`,
		key, StatusPending, StatusRunning, StatusPaused))
}

// GetJob returns one job.
func (s *Store) GetJob(id string) (*Job, error) {
	return scanJob(s.db.QueryRow("SELECT "+jobCols+" FROM ai_jobs WHERE job_id=?", id))
}

// ListJobs returns jobs newest first, optionally filtered by status.
func (s *Store) ListJobs(status string, limit int) ([]Job, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := "SELECT " + jobCols + " FROM ai_jobs"
	args := []any{}
	if status != "" {
		q += " WHERE status=?"
		args = append(args, status)
	}
	q += " ORDER BY created_at DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJobRows(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	return out, rows.Err()
}

// Items returns the items of one job (status/order preserved for display).
func (s *Store) Items(jobID string) ([]Item, error) {
	rows, err := s.db.Query(`SELECT `+itemCols+` FROM ai_job_items
		WHERE job_id=? ORDER BY created_at, item_id`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		it, err := scanItemRows(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

// Events returns the event log of one job, oldest first.
func (s *Store) Events(jobID string, limit int) ([]Event, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT event_id,job_id,IFNULL(item_id,''),event_type,
		IFNULL(message,''),IFNULL(details_json,x''),created_at
		FROM ai_job_events WHERE job_id=? ORDER BY created_at, event_id LIMIT ?`,
		jobID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.JobID, &e.ItemID, &e.Type, &e.Message, &e.Details, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ClaimNext claims the highest-priority runnable job for workerID: PENDING
// jobs first, then RUNNING jobs whose lease expired (crash recovery, V2
// §5.4). Ordered by (priority, created_at) — the P0-before-P2 guarantee.
// The lease is refreshed by HeartbeatJob while the executor runs. Types
// restrict the claim to job types this scheduler executes (a driver-
// managed type like document.reindex must not be stolen); empty = all.
func (s *Store) ClaimNext(workerID string, lease time.Duration, types ...string) (*Job, error) {
	until := now() + int64(lease.Seconds())
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	typeFilter := ""
	args := []any{}
	for _, t := range types {
		typeFilter += "?,"
		args = append(args, t)
	}
	if len(types) > 0 {
		typeFilter = " AND job_type IN (" + typeFilter[:len(typeFilter)-1] + ")"
	} else {
		args = nil
	}
	var id string
	err = tx.QueryRow(`SELECT job_id FROM ai_jobs
		WHERE ((status=? AND attempts<max_attempts AND cancel_requested=0)
		   OR (status=? AND lease_until IS NOT NULL AND lease_until<? AND attempts<max_attempts))`+typeFilter+`
		ORDER BY priority, created_at LIMIT 1`,
		append([]any{StatusPending, StatusRunning, now()}, args...)...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNothingToClaim
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE ai_jobs SET status=?, attempts=attempts+1,
		lease_until=?, worker_id=?, started_at=COALESCE(started_at,?), updated_at=?
		WHERE job_id=?`,
		StatusRunning, until, workerID, now(), now(), id); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetJob(id)
}

// ClaimItem claims the next runnable item of a job for workerID. Returns
// ErrJobStopped when the job was cancelled/paused/failed meanwhile, and
// ErrNotFound when no runnable item remains. Expired-lease items (crashed
// worker) are re-claimable.
func (s *Store) ClaimItem(jobID, workerID string, lease time.Duration) (*Item, error) {
	until := now() + int64(lease.Seconds())
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var status string
	var cancel int
	err = tx.QueryRow("SELECT status, cancel_requested FROM ai_jobs WHERE job_id=?", jobID).Scan(&status, &cancel)
	if err != nil {
		return nil, err
	}
	if status != StatusRunning || cancel != 0 {
		return nil, ErrJobStopped
	}
	var id string
	err = tx.QueryRow(`SELECT item_id FROM ai_job_items
		WHERE job_id=? AND (status=? OR (status=? AND lease_until IS NOT NULL AND lease_until<?))
		ORDER BY created_at, item_id LIMIT 1`,
		jobID, StatusPending, StatusRunning, now()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE ai_job_items SET status=?, attempts=attempts+1,
		lease_until=?, worker_id=?, updated_at=? WHERE item_id=?`,
		StatusRunning, until, workerID, now(), id); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetItem(id)
}

// GetItem returns one item.
func (s *Store) GetItem(id string) (*Item, error) {
	return scanItem(s.db.QueryRow("SELECT "+itemCols+" FROM ai_job_items WHERE item_id=?", id))
}

// FinishItem marks an item terminal. stage/checkpoint persist the resume
// point (V2 §5.3 断点记录).
func (s *Store) FinishItem(id, status, stage string, checkpoint []byte, errMsg string) error {
	if _, err := s.db.Exec(`UPDATE ai_job_items SET status=?, stage=?, checkpoint_json=?,
		error_message=?, lease_until=NULL, worker_id=NULL, updated_at=? WHERE item_id=?`,
		status, stage, checkpoint, errMsg, now(), id); err != nil {
		return err
	}
	// progress counters: done counts successfully processed items only —
	// failures stay visible through item states and events
	_, err := s.db.Exec(`UPDATE ai_jobs SET
		progress_done=(SELECT COUNT(*) FROM ai_job_items WHERE job_id=ai_jobs.job_id AND status=?),
		updated_at=? WHERE job_id=(SELECT job_id FROM ai_job_items WHERE item_id=?)`,
		StatusCompleted, now(),
		id)
	return err
}

// HeartbeatJob extends the lease of a running job (and its claimed items).
func (s *Store) HeartbeatJob(jobID string, lease time.Duration) error {
	until := now() + int64(lease.Seconds())
	_, err := s.db.Exec(`UPDATE ai_jobs SET lease_until=?, updated_at=? WHERE job_id=? AND status=?`,
		until, now(), jobID, StatusRunning)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE ai_job_items SET lease_until=? WHERE job_id=? AND status=? AND worker_id IS NOT NULL`,
		until, jobID, StatusRunning)
	return err
}

// RequestCancel flags a job for cancellation. The scheduler/executor polls
// the flag between items and unwinds; running items finish their current
// unit of work.
func (s *Store) RequestCancel(jobID string) error {
	res, err := s.db.Exec(`UPDATE ai_jobs SET cancel_requested=1, updated_at=? WHERE job_id=?
		AND status IN (?,?,?)`, now(), jobID, StatusPending, StatusRunning, StatusPaused)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("jobs: %s: not cancellable", jobID)
	}
	return s.appendEvent(jobID, "", "cancel_requested", "", nil)
}

// Cancelled finalizes a cancelled job. Non-terminal items return to
// PENDING so a later retry resumes where the cancellation hit.
func (s *Store) Cancelled(jobID string) error {
	return s.finalize(jobID, StatusCancelled, "cancelled")
}

// Paused marks a running job paused (executor checkpointed cleanly).
func (s *Store) Paused(jobID string) error {
	return s.finalize(jobID, StatusPaused, "paused")
}

// Complete marks a job completed (all items terminal).
func (s *Store) Complete(jobID string) error {
	return s.finalize(jobID, StatusCompleted, "")
}

// Fail marks a job failed after exhausting attempts; items keep their
// states for diagnosis.
func (s *Store) Fail(jobID, msg string) error {
	if _, err := s.db.Exec(`UPDATE ai_jobs SET status=?, error_message=?, lease_until=NULL,
		worker_id=NULL, updated_at=? WHERE job_id=?`, StatusFailed, msg, now(), jobID); err != nil {
		return err
	}
	return s.appendEvent(jobID, "", "job_failed", msg, nil)
}

// Requeue returns a job to the runnable pool: the scheduler's retry path
// (RUNNING + executor error → PENDING, V2 FAILED→RETRY→PENDING), and
// resume of paused/cancelled/failed jobs. Lease state is cleared so any
// worker may claim it again.
func (s *Store) Requeue(jobID string) error {
	res, err := s.db.Exec(`UPDATE ai_jobs SET status=?, cancel_requested=0, error_message=NULL,
		lease_until=NULL, worker_id=NULL, updated_at=? WHERE job_id=? AND status IN (?,?,?,?)`,
		StatusPending, now(), jobID, StatusFailed, StatusCancelled, StatusPaused, StatusRunning)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("jobs: %s: not requeueable", jobID)
	}
	// unfinished items (including failed ones) become runnable again;
	// completed items stay done
	_, err = s.db.Exec(`UPDATE ai_job_items SET status=?, lease_until=NULL, worker_id=NULL, updated_at=?
		WHERE job_id=? AND status IN (?,?,?,?)`,
		StatusPending, now(), jobID, StatusRunning, StatusCancelled, StatusPaused, StatusFailed)
	if err != nil {
		return err
	}
	return s.appendEvent(jobID, "", "job_requeued", "", nil)
}

// RecoverExpired requeues jobs and items whose worker died (lease expired,
// V2 §5.4 租约过期恢复). Called at boot and periodically by the scheduler.
// Returns the number of requeued jobs; jobs past max_attempts fail instead.
func (s *Store) RecoverExpired() (int, error) {
	n := now()
	// items claimed by a dead worker become runnable again
	if _, err := s.db.Exec(`UPDATE ai_job_items SET status=?, lease_until=NULL, worker_id=NULL, updated_at=?
		WHERE status=? AND lease_until IS NOT NULL AND lease_until<?`,
		StatusPending, n, StatusRunning, n); err != nil {
		return 0, err
	}
	// jobs with retries left go back to the queue
	res, err := s.db.Exec(`UPDATE ai_jobs SET status=?, lease_until=NULL, worker_id=NULL, updated_at=?
		WHERE status=? AND lease_until IS NOT NULL AND lease_until<? AND attempts<max_attempts`,
		StatusPending, n, StatusRunning, n)
	if err != nil {
		return 0, err
	}
	requeued, _ := res.RowsAffected()
	// exhausted ones fail honestly
	if _, err := s.db.Exec(`UPDATE ai_jobs SET status=?, error_message=?, lease_until=NULL, worker_id=NULL, updated_at=?
		WHERE status=? AND lease_until IS NOT NULL AND lease_until<?`,
		StatusFailed, "worker lease expired (retries exhausted)", n, StatusRunning, n); err != nil {
		return int(requeued), err
	}
	return int(requeued), nil
}

func (s *Store) finalize(jobID, status, msg string) error {
	_, err := s.db.Exec(`UPDATE ai_jobs SET status=?, error_message=?, lease_until=NULL,
		worker_id=NULL, completed_at=?, updated_at=? WHERE job_id=?`,
		status, msg, now(), now(), jobID)
	if err != nil {
		return err
	}
	if msg != "" {
		// return non-terminal items so retry can resume
		_, err = s.db.Exec(`UPDATE ai_job_items SET status=?, lease_until=NULL, worker_id=NULL, updated_at=?
			WHERE job_id=? AND status=?`, StatusPending, now(), jobID, StatusRunning)
		if err != nil {
			return err
		}
	}
	return s.appendEvent(jobID, "", "job_"+status, msg, nil)
}

func (s *Store) appendEvent(jobID, itemID, typ, msg string, details []byte) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.insertEventTx(tx, jobID, itemID, typ, msg, details); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) insertEventTx(tx *sql.Tx, jobID, itemID, typ, msg string, details []byte) error {
	var itemAny any
	if itemID != "" {
		itemAny = itemID
	}
	_, err := tx.Exec(`INSERT INTO ai_job_events
		(event_id,job_id,item_id,event_type,message,details_json,created_at)
		VALUES(?,?,?,?,?,?,?)`,
		newID("evt"), jobID, itemAny, typ, msg, details, now())
	return err
}

// AddItems registers additional item keys for a job (discovered files),
// keeping progress_total in sync. Existing keys are left untouched.
func (s *Store) AddItems(jobID string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	n := now()
	for _, key := range keys {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO ai_job_items
			(item_id,job_id,item_key,source_path,stage,status,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?)`,
			newID("itm"), jobID, key, key, "", StatusPending, n, n); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE ai_jobs SET
		progress_total=(SELECT COUNT(*) FROM ai_job_items WHERE job_id=?), updated_at=? WHERE job_id=?`,
		jobID, n, jobID); err != nil {
		return err
	}
	return tx.Commit()
}

// ItemByKey resolves one item of a job by its key (typically the path).
func (s *Store) ItemByKey(jobID, key string) (*Item, error) {
	return scanItem(s.db.QueryRow(
		"SELECT "+itemCols+" FROM ai_job_items WHERE job_id=? AND item_key=?", jobID, key))
}

// ClaimJobByID puts one known job into RUNNING under workerID — used to
// resume an interrupted job under its original identity (same history,
// same items) instead of creating a duplicate.
func (s *Store) ClaimJobByID(jobID, workerID string, lease time.Duration) (*Job, error) {
	until := now() + int64(lease.Seconds())
	res, err := s.db.Exec(`UPDATE ai_jobs SET status=?, attempts=attempts+1,
		lease_until=?, worker_id=?, started_at=COALESCE(started_at,?), updated_at=?
		WHERE job_id=? AND status=? AND cancel_requested=0`,
		StatusRunning, until, workerID, now(), now(), jobID, StatusPending)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, fmt.Errorf("jobs: %s: not resumable", jobID)
	}
	return s.GetJob(jobID)
}

// JobsByType lists jobs of one type regardless of status (boot recovery
// scans this).
func (s *Store) JobsByType(jobType string) ([]Job, error) {
	rows, err := s.db.Query("SELECT "+jobCols+" FROM ai_jobs WHERE job_type=? ORDER BY created_at DESC", jobType)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJobRows(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	return out, rows.Err()
}

// PendingItemKeys returns the runnable item keys of a job (resume input).
func (s *Store) PendingItemKeys(jobID string) ([]string, error) {
	rows, err := s.db.Query(
		"SELECT item_key FROM ai_job_items WHERE job_id=? AND status=? ORDER BY created_at, item_id",
		jobID, StatusPending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// CancelPendingItems closes still-runnable items of a job (run finished:
// they were superseded by the fresh pass). Returns affected rows.
func (s *Store) CancelPendingItems(jobID, stage string) (int64, error) {
	res, err := s.db.Exec(`UPDATE ai_job_items SET status=?, stage=?, lease_until=NULL,
		worker_id=NULL, updated_at=? WHERE job_id=? AND status=?`,
		StatusCancelled, stage, now(), jobID, StatusPending)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PauseQueued holds a not-yet-running job ( ClaimNext skips PAUSED).
func (s *Store) PauseQueued(jobID string) error {
	res, err := s.db.Exec(`UPDATE ai_jobs SET status=?, updated_at=? WHERE job_id=? AND status=?`,
		StatusPaused, now(), jobID, StatusPending)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("jobs: %s: not pausable", jobID)
	}
	return s.appendEvent(jobID, "", "job_paused", "", nil)
}
