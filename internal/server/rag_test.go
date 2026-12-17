package server

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/config"
	"github.com/ericbyz/pagent/internal/library"
	"github.com/ericbyz/pagent/internal/modelcfg"
	"github.com/ericbyz/pagent/internal/search"
)

// Opt in on an installed device. Only artificial documents enter the test index.
func TestDeviceRAG(t *testing.T) {
	app := os.Getenv("PAGENT_RAG_TEST_INSTALL")
	if app == "" {
		t.Skip("requires an installed device and one paid chat call")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "share")
	check(os.Mkdir(root, 0700))
	for name, body := range map[string]string{
		"蓝杉.md":  "蓝杉计划的灾难恢复规则规定，每晚制作一份异地副本，保存 37 天后自动清除。",
		"财务.txt": "财务报销必须提供发票，单笔上限为 580 元。",
		"相册.txt": "旅行照片按照拍摄年份和月份分组归档。",
	} {
		check(os.WriteFile(filepath.Join(root, name), []byte(body), 0600))
	}
	lib := filepath.Join(dir, "library.json")
	check(library.Save(lib, library.Roots{Paths: []string{root}}))
	ix := search.New(filepath.Join(dir, "search.db"), filepath.Join(app, "data/embed.cfg.json"), lib, nil)
	if err := ix.StartFolders(ix.Roots()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	for ix.Scans.Load() == 0 && ctx.Err() == nil {
		time.Sleep(100 * time.Millisecond)
	}
	if s := ix.Status(); s.Chunks != 3 {
		t.Fatalf("index: %+v", s)
	}
	for _, c := range []struct{ q, file, match string }{
		{"蓝杉.md", "蓝杉.md", "filename"},
		{"单笔上限", "财务.txt", "keyword"},
		{"如何按日期整理影像", "相册.txt", "semantic"},
		{"备份保留多久", "蓝杉.md", "semantic"},
	} {
		hits, err := ix.Query(ctx, c.q, 3)
		check(err)
		if len(hits) == 0 || filepath.Base(hits[0].Path) != c.file || hits[0].Match != c.match {
			t.Errorf("%s: %+v", c.q, hits)
		}
	}
	srv := New(config.Config{DataDir: dir, PolicyPreset: "read-only"}, nil, fstest.MapFS{}, nil, nil)
	srv.SetSearch(ix)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	cfg, err := modelcfg.Load(filepath.Join(app, "data/models.cfg.json"))
	check(err)
	sess, err := agent.Spawn(agent.SpawnOptions{
		PiPath: filepath.Join(app, "pi/pi"), BridgePath: filepath.Join(app, "bridge/index.js"),
		SessionsDir: dir, WorkDir: dir, HostURL: ts.URL, AgentDir: filepath.Join(app, "data/pi-home"),
		Model: cfg.DefaultModelID(), NoSession: true, DataDir: dir,
	}, slog.Default())
	check(err)
	defer sess.Close()
	answer, err := sess.PromptAndWait(ctx, "仅用 pagent_search 检索知识库，蓝杉计划的异地备份会保留多久？请引用来源。", 60*time.Second)
	check(err)
	t.Log(answer)
	for _, want := range []string{"37", "[1]", filepath.Join(root, "蓝杉.md")} {
		if !strings.Contains(answer, want) {
			t.Errorf("missing %s", want)
		}
	}
}

// Opt in to query only the public poetry corpus with the configured agent.
func TestPoemLookup(t *testing.T) {
	app := os.Getenv("PAGENT_POEM_TEST_INSTALL")
	if app == "" {
		t.Skip("requires the public corpus and a paid chat call")
	}
	dir := t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	root := "/Volume1/public/Pagent-QA-1000-20261216/docs"
	lib := filepath.Join(dir, "library.json")
	check(library.Save(lib, library.Roots{Paths: []string{root}}))
	ix := search.New(filepath.Join(app, "data/search.db"), filepath.Join(app, "data/embed.cfg.json"), lib, nil)
	srv := New(config.Config{DataDir: dir, PolicyPreset: "read-only"}, nil, fstest.MapFS{}, nil, nil)
	srv.SetSearch(ix)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	cfg, err := modelcfg.Load(filepath.Join(app, "data/models.cfg.json"))
	check(err)
	sess, err := agent.Spawn(agent.SpawnOptions{
		PiPath: filepath.Join(app, "pi/pi"), BridgePath: filepath.Join(app, "bridge/index.js"),
		SessionsDir: dir, WorkDir: dir, HostURL: ts.URL, AgentDir: filepath.Join(app, "data/pi-home"),
		Model: cfg.DefaultModelID(), NoSession: true, DataDir: dir,
	}, slog.Default())
	check(err)
	defer sess.Close()
	answer, err := sess.PromptAndWait(ctx, "请帮我查找包含「巖廊罷機務，崇文聊駐輦。」的文件，给出原文与完整路径。", 60*time.Second)
	check(err)
	t.Log(answer)

	if !strings.Contains(answer, filepath.Join(root, "0002-帝京篇十首 二.txt")) || !strings.Contains(answer, "巖廊罷機務") {
		t.Error("quote or file path missing")
	}
}
