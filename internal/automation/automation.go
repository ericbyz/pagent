// Package automation runs scheduled agent prompts. Tasks persist as JSON in
// DataDir; execution spawns a short-lived pi child in its own session and
// records the final assistant reply as the run result.
package automation

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"time"
)

// Task is one scheduled prompt.
type Task struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IntervalM int    `json:"interval_m"` // interval in minutes
	Prompt    string `json:"prompt"`
	Enabled   bool   `json:"enabled"`
	LastRun   string `json:"last_run,omitempty"` // RFC3339, zero = never
	LastText  string `json:"last_text,omitempty"`
}

// Store persists tasks as a single JSON file.
type Store struct {
	mu   sync.Mutex
	path string
}

func NewStore(path string) *Store { return &Store{path: path} }

func (s *Store) Load() ([]Task, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return []Task{}, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Task
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) Save(tasks []Task) error {
	data, err := json.MarshalIndent(tasks, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Runner executes one task: spawn a throwaway pi child, run the prompt,
// collect the final assistant text.
type Runner func(ctx context.Context, prompt string) (string, error)

// Scheduler ticks every minute and runs due enabled tasks.
type Scheduler struct {
	store  *Store
	run    Runner
	ticker *time.Ticker
	Cancel context.CancelFunc
}

func NewScheduler(store *Store, run Runner) *Scheduler {
	return &Scheduler{store: store, run: run}
}

// Start launches the background loop; stop via the returned Cancel.
func (s *Scheduler) Start(ctx context.Context) {
	runCtx, cancel := context.WithCancel(ctx)
	s.Cancel = cancel
	go func() {
		s.tick(runCtx) // run due tasks immediately (e.g. after a NAS reboot)
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-t.C:
				s.tick(runCtx)
			}
		}
	}()
}

func (s *Scheduler) tick(ctx context.Context) {
	tasks, err := s.store.Load()
	if err != nil {
		return
	}
	changed := false
	now := time.Now()
	for i := range tasks {
		t := &tasks[i]
		if !t.Enabled || t.IntervalM <= 0 {
			continue
		}
		if t.LastRun != "" {
			last, err := time.Parse(time.RFC3339, t.LastRun)
			if err == nil && now.Sub(last) < time.Duration(t.IntervalM)*time.Minute {
				continue
			}
		}
		text, err := s.run(ctx, t.Prompt)
		t.LastRun = now.Format(time.RFC3339)
		if err != nil {
			t.LastText = "error: " + err.Error()
		} else {
			t.LastText = text
		}
		changed = true
	}
	if changed {
		_ = s.store.Save(tasks)
	}
}

// Validate checks a task before persisting.
func Validate(t Task) error {
	if t.Name == "" {
		return errors.New("missing name")
	}
	if t.IntervalM <= 0 {
		return errors.New("interval_m must be positive")
	}
	if t.Prompt == "" {
		return errors.New("missing prompt")
	}
	return nil
}
