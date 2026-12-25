package search

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ericbyz/pagent/internal/db"
	"github.com/ericbyz/pagent/internal/jobs"
	"github.com/ericbyz/pagent/internal/library"
	"github.com/ericbyz/pagent/internal/tosbridge"
)

func TestDelegatedTextPrefix(t *testing.T) {
	payload := strings.Repeat("x", maxTextBytes) + "DO_NOT_INDEX"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(payload)) }))
	defer srv.Close()
	c, err := tosbridge.NewCookieClient(srv.URL, "TMSESSNAME=x")
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := fileChunks(context.Background(), "/Volume1/share/text.txt", KindDocument, "text.txt", int64(len(payload)), c)
	if err != nil || len(chunks) < 2 || strings.Contains(strings.Join(chunks, ""), "DO_NOT_INDEX") {
		t.Fatalf("chunks=%d err=%v", len(chunks), err)
	}
}

func TestLibraryFailureStateAndScope(t *testing.T) {
	for _, partial := range []bool{false, true} {
		tmp := t.TempDir()
		lib := filepath.Join(tmp, "library.json")
		saveRoots(t, lib, "/Volume1/share")
		store := filepath.Join(tmp, "search.db")
		if err := db.Migrate(store); err != nil {
			t.Fatal(err)
		}
		js, err := jobs.Open(store)
		if err != nil {
			t.Fatal(err)
		}
		defer js.Close()
		cfg := filepath.Join(tmp, "embed.json")
		emb := stubEmbeddings()
		defer emb.Close()
		if err := os.WriteFile(cfg, []byte(mustJSON(map[string]string{"base_url": emb.URL, "model": "stub"})), 0600); err != nil {
			t.Fatal(err)
		}
		fm := fakeTOSFiles(t)
		defer fm.Close()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/list") {
				rows := []map[string]any{{"name": "bad.txt", "path": "/Volume1/share/bad.txt", "f_type": "file", "size": 42, "m_time_stamp": 1796700000}}
				if partial {
					rows = append(rows, map[string]any{"name": "notes.md", "path": "/Volume1/share/notes.md", "f_type": "file", "size": 42, "m_time_stamp": 1796700000})
				}
				w.Write([]byte(mustJSON(map[string]any{"code": true, "data": map[string]any{"total": len(rows), "data": rows}})))
				return
			}
			if strings.HasSuffix(r.URL.Query().Get("paths"), "bad.txt") {
				http.Error(w, "no file", 404)
				return
			}
			fm.Config.Handler.ServeHTTP(w, r)
		}))
		defer server.Close()
		sess := filepath.Join(tmp, "tos.session.json")
		if err := library.SaveSession(sess, library.Session{Cookie: "TMSESSNAME=x", Base: server.URL}); err != nil {
			t.Fatal(err)
		}
		ix := New(store, cfg, lib, nil)
		ix.SetJobStore(js)
		ix.SetSessionPath(sess)
		if _, err := ix.SubmitReindex([]string{"/Volume1/other"}, MediaOptions{}); err == nil {
			t.Fatal("unselected folder accepted")
		}
		if err := ix.begin(context.Background(), ix.Roots(), false); err != nil {
			t.Fatal(err)
		}
		want := "failed"
		if partial {
			want = "partial"
		}
		p := ix.Status().Progress
		if p.Phase != want || p.Failed != 1 {
			t.Fatalf("%+v last error %v", p, ix.LastErr.Load())
		}
		runs, err := js.JobsByType(ReindexJobType)
		if err != nil || len(runs) != 1 || runs[0].Status != jobs.StatusFailed {
			t.Fatalf("%+v %v", runs, err)
		}
	}
}

func TestMediaPreviewHistoryRespectsSelection(t *testing.T) {
	tmp := t.TempDir()
	lib := filepath.Join(tmp, "library.json")
	saveRoots(t, lib, "/Volume1/share")
	store := filepath.Join(tmp, "search.db")
	if err := db.Migrate(store); err != nil {
		t.Fatal(err)
	}
	js, err := jobs.Open(store)
	if err != nil {
		t.Fatal(err)
	}
	defer js.Close()
	ix := New(store, filepath.Join(tmp, "embed.json"), lib, nil)
	ix.SetJobStore(js)
	const path = "/Volume1/share/scan.tif"
	st, err := Open(store)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.UpsertFiles([]FileRow{{Path: path, Kind: KindImage, Name: "scan.tif", MTime: 1}}); err != nil {
		t.Fatal(err)
	}
	chunks := []Chunk{{Path: path, MTime: 1, Text: "scan", Vec: []float32{1}}}
	if err := st.UpsertPath(chunks); err != nil {
		t.Fatal(err)
	}
	if _, err := ix.MediaText(path); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unprocessed file %v", err)
	}
	tr, _, err := ix.beginJob(ix.Roots(), MediaOptions{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	tr.discovered([]taskFile{{FileRow: FileRow{Path: path}}})
	tr.itemFailed(path, errors.New("sensitive decoder message"))
	tr.finish(context.Background(), errors.New("failed"))
	if _, err := ix.MediaText(path); !errors.Is(err, ErrMediaFailed) {
		t.Fatalf("failed file %v", err)
	}
	empty := ""
	if err := st.replacePath(chunks, &empty); err != nil {
		t.Fatal(err)
	}
	if text, err := ix.MediaText(path); err != nil || text != "" {
		t.Fatalf("empty result %q %v", text, err)
	}
	pending, _, err := ix.beginJob(ix.Roots(), MediaOptions{})
	if err != nil {
		t.Fatal(err)
	}
	saveRoots(t, lib, "/Volume1/other")
	if _, err := ix.MediaText(path); !errors.Is(err, ErrNotIndexed) {
		t.Fatalf("revoked file %v", err)
	}
	if n := ix.ResumeInterrupted(); n != 0 {
		t.Fatal("resumed revoked selection")
	}
	if j, err := js.GetJob(pending.id); err != nil || j.Status != jobs.StatusFailed {
		t.Fatalf("revoked job %v %v", j, err)
	}
}
