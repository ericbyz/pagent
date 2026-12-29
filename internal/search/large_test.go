package search

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/library"
)

func TestLargeDirectory(t *testing.T) {
	const root = "/Volume1/test-large-remote"
	var requests atomic.Int32
	var stall atomic.Bool
	entered := make(chan struct{})
	page := strings.TrimSuffix(strings.Repeat(`{"name":"item","path":"`+root+`/item","size":4096},`, 2000), ",")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stall.Load() {
			close(entered)
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
				t.Error("request was not cancelled")
			}
			return
		}
		q := r.URL.Query()
		if q.Get("limit") != "2000" || q.Get("start") != strconv.Itoa(int(requests.Add(1)-1)*2000) {
			t.Errorf("wrong page %v", q)
		}
		fmt.Fprintf(w, `{"code":true,"data":{"total":100000,"data":[%s]}}`, page)
	}))
	defer srv.Close()
	dir := t.TempDir()
	lib := filepath.Join(dir, "library.json")
	saveRoots(t, lib, root)
	ix := New(filepath.Join(dir, "index.db"), filepath.Join(dir, "embed.json"), lib, nil)
	session := filepath.Join(dir, "session.json")
	if err := library.SaveSession(session, library.Session{Base: srv.URL, Cookie: "TMSESSNAME=test"}); err != nil {
		t.Fatal(err)
	}
	ix.SetSessionPath(session)
	defer ix.Stop()
	if _, next, err := ix.FolderPage(context.Background(), root, 0); err != nil || next != 2000 || requests.Load() != 1 {
		t.Fatal(next, err)
	}
	st, done, err := ix.openStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertFiles([]FileRow{{Path: root + "/prior.txt", Name: "prior.txt", Kind: KindDocument}}); err != nil {
		t.Fatal(err)
	}
	done()
	wait := func(phase string) Progress {
		t.Helper()
		// Under -race the 50 pages may take more than 10s in total.
		// Keep the stall timeout, refreshing it only on actual progress.
		var listed int
		for until := time.Now().Add(10 * time.Second); time.Now().Before(until); {
			p := ix.snapshot()
			if phase == "complete" && p.Listed > listed {
				listed = p.Listed
				until = time.Now().Add(10 * time.Second)
			}
			if p.Phase == phase {
				return p
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("want %s, got %+v %v", phase, ix.snapshot(), ix.LastErr.Load())
		return Progress{}
	}
	start := func() {
		requests.Store(0)
		if err := ix.StartFolders([]string{root}); err != nil {
			t.Fatal(err)
		}
	}
	start()
	p := wait("waiting")
	if p.Listed != 2000 || p.DirectoryTotal != 100000 || requests.Load() != 1 || ix.Decide(p.DecisionID+1, "skip") {
		t.Fatal(p)
	}
	if !ix.Decide(p.DecisionID, "skip") {
		t.Fatal("decision rejected")
	}
	if wait("complete").Excluded != 1 || requests.Load() != 1 || ix.Status().Files != 1 {
		t.Fatal("skip requested another page or pruned old index")
	}
	start()
	p = wait("waiting")
	ix.Stop()
	wait("stopped")
	start()
	if ix.Decide(p.DecisionID, "continue") {
		t.Fatal("accepted stale decision")
	}
	p = wait("waiting")
	ix.Decide(p.DecisionID, "slow")
	if !wait("discovering").Slow {
		t.Fatal("slow not applied")
	}
	ix.Stop()
	wait("stopped")
	start()
	p = wait("waiting")
	ix.Decide(p.DecisionID, "continue")
	if p = wait("complete"); p.Listed != 100000 || p.Total != 0 || requests.Load() != 50 {
		t.Fatalf("%+v requests=%d", p, requests.Load())
	}
	stall.Store(true)
	start()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("request never started")
	}
	ix.Stop()
	wait("stopped")
}
