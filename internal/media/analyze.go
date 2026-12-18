package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/ericbyz/pagent/internal/jobs"
)

// AnalyzeJobType is the standalone (re)analysis job: run the worker for
// one media file and record annotations — no embedding, no index rewrite.
// This is the "模型失败可以独立重试" path (V2 §10 Phase 3).
const AnalyzeJobType = "media.analyze"

// SubmitAnalyze queues one media.analyze job for a path. Idempotent while
// an analyze for the same path is active; already-current annotations are
// simply re-recorded (history retained).
func SubmitAnalyze(js *jobs.Store, path, kind, name string, size, mtime int64, lowCPU bool) (string, error) {
	if js == nil {
		return "", errors.New("media: job store not available")
	}
	if !Available() {
		return "", errors.New("本地媒体识别不可用")
	}
	payload, _ := json.Marshal(analyzePayload{
		Path: path, Kind: kind, Name: name, Size: size, MTime: mtime, LowCPU: lowCPU,
	})
	key := AnalyzeJobType + ":" + fingerprintKey(path, mtime)
	return createAnalyzeJob(js, key, payload)
}

func createAnalyzeJob(js *jobs.Store, key string, payload []byte) (string, error) {
	if j, err := js.ActiveJobByKey(key); err == nil {
		return j.ID, nil
	}
	j, err := js.CreateJob(AnalyzeJobType, jobs.P1, payload, key, 3, []string{payloadPath(payload)})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

func fingerprintKey(path string, mtime int64) string {
	h := sha256.New()
	h.Write([]byte(path))
	h.Write([]byte{0})
	fmt.Fprintf(h, "%d", mtime)
	return hex.EncodeToString(h.Sum(nil))
}

type analyzePayload struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	MTime  int64  `json:"mtime"`
	LowCPU bool   `json:"low_cpu"`
}

func payloadPath(data []byte) string {
	var p analyzePayload
	json.Unmarshal(data, &p)
	return p.Path
}

// Analyzer executes media.analyze jobs against the worker and records
// annotations. Implements jobs.Executor; claimed via the scheduler's
// type whitelist (reindex stays indexer-driven).
type Analyzer struct {
	Store *Store
	// StageDir is the writable scratch directory for private copies.
	StageDir string
	Logger   *slog.Logger

	mu    sync.Once
	ident ModelIdentity
}

func (a *Analyzer) identity() ModelIdentity {
	a.mu.Do(func() { a.ident = Fingerprints() })
	return a.ident
}

// Execute implements jobs.Executor. One item per job (the file).
func (a *Analyzer) Execute(ctx context.Context, j jobs.Job, s *jobs.Store) error {
	var p analyzePayload
	if err := json.Unmarshal(j.Payload, &p); err != nil || p.Path == "" {
		return fmt.Errorf("media: bad analyze payload: %v", err)
	}
	for {
		it, err := s.ClaimItem(j.ID, "media-analyzer", 2*time.Minute)
		if errors.Is(err, jobs.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := a.runOne(ctx, j.ID, p, s, it.ID); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// record the failure on the item; the job completes with it
			// marked FAILED so retry targets exactly this file
			if ferr := s.FinishItem(it.ID, jobs.StatusFailed, "", nil, err.Error()); ferr != nil {
				a.log("finish item", ferr)
			}
			return err
		}
	}
}

func (a *Analyzer) runOne(ctx context.Context, jobID string, p analyzePayload, s *jobs.Store, itemID string) error {
	// heartbeat while the worker runs (45-minute cap)
	hbCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-tick.C:
				_ = s.HeartbeatJob(jobID, 2*time.Minute) // best-effort
			}
		}
	}()

	if _, err := os.Stat(p.Path); err != nil {
		return fmt.Errorf("media: file gone: %w", err)
	}
	res, err := Extract(hbCtx, ExtractOptions{
		Kind: p.Kind, Path: p.Path, Name: p.Name, Size: p.Size,
		StageDir: a.StageDir, LowCPU: p.LowCPU,
	}, nil)
	if err != nil {
		return err
	}
	if err := a.Store.Record(p.Path, p.Kind, p.Size, p.MTime, res, a.identity()); err != nil {
		return err
	}
	return s.FinishItem(itemID, jobs.StatusCompleted, "analyzed", nil, "")
}

func (a *Analyzer) log(what string, err error) {
	if a.Logger != nil {
		a.Logger.Warn("media: "+what, "err", err)
	}
}
