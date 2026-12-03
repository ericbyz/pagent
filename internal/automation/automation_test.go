package automation

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auto.json")
	st := NewStore(path)
	in := []Task{{ID: "t1", Name: "disk check", IntervalM: 60, Prompt: "check disk", Enabled: true, LastText: "42 GiB free"}}
	if err := st.Save(in); err != nil {
		t.Fatalf("Save: %v", err)
	}
	out, err := st.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(out) != 1 || out[0].Name != "disk check" || out[0].LastText != "42 GiB free" {
		t.Fatalf("round trip: %+v", out)
	}
}

func TestLoadMissingReturnsEmpty(t *testing.T) {
	st := NewStore(filepath.Join(t.TempDir(), "missing.json"))
	out, err := st.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("out = %+v, want empty", out)
	}
}

func TestValidate(t *testing.T) {
	ok := Task{Name: "n", IntervalM: 30, Prompt: "p"}
	if err := Validate(ok); err != nil {
		t.Errorf("valid task rejected: %v", err)
	}
	for _, bad := range []Task{
		{Name: "", IntervalM: 30, Prompt: "p"},
		{Name: "n", IntervalM: 0, Prompt: "p"},
		{Name: "n", IntervalM: -5, Prompt: "p"},
		{Name: "n", IntervalM: 30, Prompt: ""},
	} {
		if err := Validate(bad); err == nil {
			t.Errorf("Validate(%+v) should fail", bad)
		}
	}
}

func TestSchedulerRunsDueTask(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auto.json")
	st := NewStore(path)
	if err := st.Save([]Task{{ID: "t1", Name: "greet", IntervalM: 1, Prompt: "say hi", Enabled: true}}); err != nil {
		t.Fatal(err)
	}

	ran := make(chan string, 1)
	run := func(ctx context.Context, prompt string) (string, error) {
		ran <- prompt
		return "done", nil
	}

	sched := NewScheduler(st, run)
	// force a due LastRun far in the past
	tasks, _ := st.Load()
	tasks[0].LastRun = time.Now().Add(-time.Hour).Format(time.RFC3339)
	_ = st.Save(tasks)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sched.Start(ctx)

	select {
	case got := <-ran:
		if got != "say hi" {
			t.Errorf("prompt = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler did not run the task")
	}

	deadline := time.After(2 * time.Second)
	for {
		tasks, _ = st.Load()
		if tasks[0].LastText == "done" && tasks[0].LastRun != "" {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("result not persisted: %+v", tasks[0])
		case <-time.After(100 * time.Millisecond):
		}
	}
}
