// Package jobs implements the persistent Job Scheduler (V2 M03): durable
// queue, per-item checkpoints, leases with heartbeats, crash recovery,
// cancellation and history. One SQLite-backed store shared with the rest of
// the index database; a single-process scheduler drives registered
// executors. See docs/architecture-v2.md §4.
package jobs

import "errors"

// Job statuses (V2 §5.2).
const (
	StatusPending   = "PENDING"
	StatusRunning   = "RUNNING"
	StatusCompleted = "COMPLETED"
	StatusFailed    = "FAILED"
	StatusCancelled = "CANCELLED"
	StatusPaused    = "PAUSED"
)

// Priorities (V2 §5.4). P0 covers interactive paths that bypass the queue;
// the scheduler still orders P0 before P2 when both are queued.
const (
	P0 = 0 // interactive
	P1 = 1 // post-upload basics, normal indexing
	P2 = 2 // full rebuilds, history analysis, video
)

// Sentinel errors.
var (
	ErrNotFound = errors.New("jobs: not found")
	// ErrNothingToClaim is returned by ClaimNext when the queue is empty.
	ErrNothingToClaim = errors.New("jobs: nothing to claim")
	// ErrJobPausedOrCancelled is returned to executors between items when
	// the job was cancelled or paused meanwhile.
	ErrJobStopped = errors.New("jobs: job stopped")
)

// Job is one schedulable unit of work.
type Job struct {
	ID              string
	Type            string
	Priority        int
	Status          string
	IdempotencyKey  string
	Payload         []byte // opaque executor payload (JSON by convention)
	ProgressTotal   int
	ProgressDone    int
	Attempts        int
	MaxAttempts     int
	CancelRequested bool
	ErrorMessage    string
	CreatedAt       int64
	UpdatedAt       int64
	StartedAt       int64
	CompletedAt     int64
}

// Item is one unit inside a job (V2 §5.3): a file for reindex, a stage
// step for video. state changes are durable, so a crash resumes at the
// item, not the job.
type Item struct {
	ID           string
	JobID        string
	Key          string
	SourcePath   string
	Stage        string
	Status       string
	Attempts     int
	Checkpoint   []byte
	WorkerID     string
	LeaseUntil   int64
	ErrorMessage string
	CreatedAt    int64
	UpdatedAt    int64
}

// Event is one durable log line for a job (history/audit).
type Event struct {
	ID        string
	JobID     string
	ItemID    string
	Type      string
	Message   string
	Details   []byte
	CreatedAt int64
}
