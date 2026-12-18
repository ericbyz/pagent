package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/db"
	"github.com/ericbyz/pagent/internal/jobs"
)

func wireJobs(t *testing.T, s *Server) *jobs.Store {
	t.Helper()
	dir, err := os.MkdirTemp("", "pagent-jobsapi")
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
	js, err := jobs.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { js.Close() })
	s.SetJobs(js)
	return js
}

// Q-2: every new jobs route answers 401 without credentials.
func TestJobsRequireAuth(t *testing.T) {
	ts := newTestServer(t) // plain client: no session
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/jobs"},
		{"GET", "/api/jobs/job_x"},
		{"POST", "/api/jobs"},
		{"POST", "/api/jobs/job_x/cancel"},
		{"POST", "/api/jobs/job_x/retry"},
		{"POST", "/api/jobs/job_x/pause"},
		{"POST", "/api/jobs/job_x/resume"},
	} {
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		// DefaultClient on purpose (ts.Client() auto-authenticates)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s: status %d, want 401", tc.method, tc.path, resp.StatusCode)
		}
	}
}

func authedPut(t *testing.T, ts *httptest.Server, path, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// authed flows against a jobs store (search nil): list/get/pause/resume,
// plus validation rejections (Q-2).
func TestJobsLifecycleAPI(t *testing.T) {
	ts, s := newAuthedTestServer(t)
	js := wireJobs(t, s)

	j, err := js.CreateJob("document.reindex", jobs.P2, nil, "api:t1", 3,
		[]string{"/a", "/b"})
	if err != nil {
		t.Fatal(err)
	}

	// create endpoint validation: unknown type → 400; empty paths → 400
	resp := authedPut(t, ts, "/api/jobs", `{"type":"video.analyze","paths":["/x"]}`)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown type: %d %s", resp.StatusCode, body)
	}
	resp = authedPut(t, ts, "/api/jobs", `{"type":"document.reindex","paths":[]}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty paths: %d", resp.StatusCode)
	}
	// search nil → 503 before any state change
	resp = authedPut(t, ts, "/api/jobs", `{"type":"document.reindex","paths":["/x"]}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("create with nil search: %d", resp.StatusCode)
	}

	// list + get
	resp, err = ts.Client().Get(ts.URL + "/api/jobs")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Jobs []jobs.Job `json:"jobs"`
	}
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list.Jobs) != 1 || list.Jobs[0].ID != j.ID {
		t.Fatalf("list: %+v", list)
	}
	resp, err = ts.Client().Get(ts.URL + "/api/jobs/" + j.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Job    jobs.Job     `json:"job"`
		Items  []jobs.Item  `json:"items"`
		Events []jobs.Event `json:"events"`
	}
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if got.Job.ID != j.ID || len(got.Items) != 2 || len(got.Events) == 0 {
		t.Fatalf("get: job=%v items=%d events=%d", got.Job.ID, len(got.Items), len(got.Events))
	}
	// unknown id → 404
	resp, _ = ts.Client().Get(ts.URL + "/api/jobs/nope")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown job: %d", resp.StatusCode)
	}

	// pause a queued job → resume it
	resp = authedPut(t, ts, "/api/jobs/"+j.ID+"/pause", `{}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("pause: %d", resp.StatusCode)
	}
	resp = authedPut(t, ts, "/api/jobs/"+j.ID+"/resume", `{}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("resume: %d", resp.StatusCode)
	}

	// cancel a queued job; then cancel is no longer allowed
	resp = authedPut(t, ts, "/api/jobs/"+j.ID+"/cancel", `{}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("cancel: %d", resp.StatusCode)
	}
	// a cancelled job with no running indexer stays RUNNING-flagged until
	// a scheduler/executor finalizes it; pause must now be refused
	resp = authedPut(t, ts, "/api/jobs/"+j.ID+"/pause", `{}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("pause after cancel flag: %d", resp.StatusCode)
	}

	// failed job: retry must requeue (V2 FAILED→RETRY→PENDING)
	if err := js.Fail(j.ID, "boom"); err != nil {
		t.Fatal(err)
	}
	resp = authedPut(t, ts, "/api/jobs/"+j.ID+"/retry", `{}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("retry: %d", resp.StatusCode)
	}
	fresh, err := js.GetJob(j.ID)
	if err != nil || fresh.Status != jobs.StatusPending {
		t.Fatalf("after retry: %s %v", fresh.Status, err)
	}
	// completed jobs are not retryable — a fresh run goes through reindex
	if err := js.Complete(j.ID); err != nil {
		t.Fatal(err)
	}
	resp = authedPut(t, ts, "/api/jobs/"+j.ID+"/retry", `{}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("retry completed: %d, want 409", resp.StatusCode)
	}
}
