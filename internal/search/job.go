package search

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ericbyz/pagent/internal/tosbridge"
)

type MediaOptions struct {
	Enabled bool `json:"media"`
	LowCPU  bool `json:"low_cpu"`
	Refresh bool `json:"refresh_media"`
}

type MediaStep struct {
	started time.Time
	Elapsed int64  `json:"elapsed"`
	Stage   string `json:"stage"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
}
type Progress struct {
	Step       MediaStep `json:"media_step"`
	LowCPU     bool      `json:"low_cpu"`
	MediaEmpty int       `json:"media_empty"`

	Media          bool     `json:"media"`
	MediaDone      int      `json:"media_done"`
	LastFailure    string   `json:"last_failure"`
	Parts          int      `json:"parts"`
	PartsDone      int      `json:"parts_done"`
	Listed         int      `json:"listed"`
	DirectoryTotal int      `json:"directory_total"`
	DirectoryDone  int      `json:"directory_done"`
	DirectoryETA   int64    `json:"directory_eta"`
	Excluded       int      `json:"excluded"`
	DecisionID     int64    `json:"decision_id"`
	Slow           bool     `json:"slow"`
	Phase          string   `json:"phase"`
	Paths          []string `json:"paths"`
	Total          int      `json:"total"`
	Done           int      `json:"done"`
	Skipped        int      `json:"skipped"`
	Failed         int      `json:"failed"`
	Current        string   `json:"current"`
	Elapsed        int64    `json:"elapsed"`
	ETA            int64    `json:"eta"`
}

func (ix *Indexer) snapshot() Progress {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	p := ix.progress
	if !p.Step.started.IsZero() {
		p.Step.Elapsed = int64(time.Since(p.Step.started).Seconds())
	}
	if p.Phase == "" {
		p.Phase = "idle"
	}
	if ix.running.Load() {
		p.Elapsed = int64(time.Since(ix.started).Seconds())
	}
	p.ETA = -1
	// Use completed work only. A slow in-flight file must not inflate the
	// average time of every remaining file.
	if p.Phase == "indexing" && ix.completedWork >= 8 && ix.sampled >= time.Second {
		p.ETA = max(int64(1), int64(ix.sampled.Seconds()*float64(ix.totalWork-ix.completedWork)/float64(ix.completedWork)+0.5))
	}
	return p
}

func within(path string, roots []string) bool {
	for _, root := range roots {
		rel, err := filepath.Rel(root, path)
		if err == nil && filepath.IsLocal(rel) {
			return true
		}
	}
	return false
}

func (ix *Indexer) allowedFolder(path string) bool {
	if path == "" || path == "/" || filepath.ToSlash(filepath.Clean(path)) != filepath.ToSlash(path) || !within(path, ix.Roots()) {
		return false
	}
	for p := path; filepath.Dir(p) != p; p = filepath.Dir(p) {
		if info, err := os.Lstat(p); err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
			return false
		}
	}
	return true
}

const pageSize = 2000
const largeFolder = 10000

type directory struct {
	path   string
	local  []os.DirEntry
	client *tosbridge.Client
}

func (ix *Indexer) openDirectory(dir string, client *tosbridge.Client) (directory, error) {
	if client == nil {
		entries, err := os.ReadDir(dir)
		if err == nil {
			return directory{path: dir, local: entries}, nil
		}
		c, e := ix.sessionClient()
		if e != nil {
			return directory{}, err
		}
		client = c
	}
	return directory{path: dir, client: client}, nil
}

// Keep at most one remote page in memory. Count raw entries before filtering.
func (d directory) page(ctx context.Context, offset int, foldersOnly bool) (rows []tosbridge.FMEntry, next, total int, err error) {
	if d.client != nil {
		rows, total, err = d.client.FMPage(ctx, d.path, offset, pageSize)
		if err != nil {
			return
		}
		next = offset + len(rows)
		filtered := rows[:0]
		for _, e := range rows {
			if e.Hidden || skipFMName(e.Name) || skipDirs[e.Name] || filepath.Base(e.Name) != e.Name || filepath.ToSlash(filepath.Join(d.path, e.Name)) != e.Path {
				continue
			}
			if !foldersOnly || e.IsDir {
				filtered = append(filtered, e)
			}
		}
		rows = filtered
		return
	}
	total = len(d.local)
	if offset > total {
		return nil, 0, total, errors.New("目录内容已变化，请重新打开")
	}
	next = min(total, offset+pageSize)
	for _, item := range d.local[offset:next] {
		if ctx.Err() != nil {
			return nil, 0, 0, ctx.Err()
		}
		name := item.Name()
		if item.Type()&os.ModeSymlink != 0 || skipFMName(name) || skipDirs[name] {
			continue
		}
		if !item.IsDir() && (foldersOnly || classify(filepath.Ext(name)) == "") {
			continue
		}
		e := tosbridge.FMEntry{Name: name, Path: filepath.Join(d.path, name), IsDir: item.IsDir()}
		if !e.IsDir {
			info, statErr := item.Info()
			if statErr != nil {
				return nil, 0, 0, statErr
			}
			if !info.Mode().IsRegular() {
				continue
			}
			e.Size = info.Size()
			e.MTime = info.ModTime().Unix()
		}
		rows = append(rows, e)
	}
	return
}

func (ix *Indexer) FolderPage(ctx context.Context, dir string, offset int) ([]string, int, error) {
	if offset < 0 || offset > 1<<30 || !ix.allowedFolder(dir) {
		return nil, 0, errors.New("请选择资料库范围内的文件夹")
	}
	d, err := ix.openDirectory(dir, nil)
	if err != nil {
		return nil, 0, err
	}
	rows, next, total, err := d.page(ctx, offset, true)
	if err != nil {
		return nil, 0, err
	}
	folders := []string{}
	for _, e := range rows {
		folders = append(folders, e.Path)
	}
	if next >= total {
		next = 0
	}
	return folders, next, nil
}

func (ix *Indexer) Decide(id int64, action string) bool {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.progress.Phase != "waiting" || id != ix.progress.DecisionID || ix.decision == nil {
		return false
	}
	if action != "skip" && action != "slow" && action != "continue" {
		return false
	}
	ix.decision <- action
	ix.decision = nil
	return true
}

func (ix *Indexer) ask(ctx context.Context) (string, error) {
	ch := make(chan string, 1)
	ix.mu.Lock()
	if ctx.Err() != nil {
		ix.mu.Unlock()
		return "", ctx.Err()
	}
	ix.progress.Phase = "waiting"
	ix.progress.DecisionID = time.Now().UnixMicro()
	ix.decision = ch
	ix.mu.Unlock()
	var action string
	select {
	case <-ctx.Done():
	case action = <-ch:
	}
	ix.mu.Lock()
	ix.decision = nil
	if ctx.Err() == nil {
		ix.progress.Phase = "discovering"
	}
	ix.mu.Unlock()
	return action, ctx.Err()
}

func pace(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (ix *Indexer) StartFolders(paths []string) error {
	return ix.StartIndex(paths, false)
}
func (ix *Indexer) StartIndex(paths []string, media bool) error {
	return ix.StartWithMedia(paths, MediaOptions{Enabled: media})
}
func (ix *Indexer) StartWithMedia(paths []string, opts MediaOptions) error {
	if err := ix.validateSelection(paths, opts); err != nil {
		return err
	}
	return ix.start(context.Background(), paths, true, opts)
}

func (ix *Indexer) validateSelection(paths []string, opts MediaOptions) error {
	if opts.Enabled && !ix.MediaReady() {
		return errors.New("请检查本地媒体组件、运行依赖和本机向量模型")
	}
	if len(paths) == 0 || len(paths) > 128 {
		return errors.New("请选择 1 到 128 个文件夹")
	}
	for i, path := range paths {
		if !ix.allowedFolder(path) {
			return errors.New("文件夹不在资料库范围内")
		}
		for _, other := range paths[:i] {
			if within(path, []string{other}) || within(other, []string{path}) {
				return errors.New("请勿同时选择父目录和子目录")
			}
		}
	}
	return nil
}

func (ix *Indexer) begin(ctx context.Context, paths []string, async bool) error {
	return ix.start(ctx, paths, async, MediaOptions{})
}
func (ix *Indexer) start(ctx context.Context, paths []string, async bool, opts MediaOptions) error {
	return ix.startTarget(ctx, paths, async, opts, "")
}

func (ix *Indexer) startTarget(ctx context.Context, paths []string, async bool, opts MediaOptions, target string) error {
	ix.submitMu.Lock()
	defer ix.submitMu.Unlock()
	tr, existing, err := ix.beginJob(paths, opts) // nil without a job store
	if err != nil {
		return err
	}
	if existing {
		return errors.New("已有相同范围的索引任务在排队或运行中")
	}
	if err := ix.startWith(ctx, paths, async, opts, tr, target); err != nil {
		tr.finish(ctx, err)
		return err
	}
	return nil
}

// startWith is the run entry with an optional job tracker (V2 M03); tr
// may be nil, which keeps the legacy in-memory-only behavior.
func (ix *Indexer) startWith(ctx context.Context, paths []string, async bool, opts MediaOptions, tr *jobTracker, target string) error {
	ix.mu.Lock()
	if ix.running.Load() {
		ix.mu.Unlock()
		return errors.New("已有索引任务运行中")
	}
	ctx, cancel := context.WithCancel(ctx)
	ix.cancel = cancel
	ix.started = time.Now()
	// A refused concurrent build must never redirect the active scan.
	ix.writeTarget.Store(target)
	ix.running.Store(true)
	ix.LastErr.Store("")
	ix.progress = Progress{Phase: "discovering", LowCPU: opts.LowCPU, Media: opts.Enabled, Paths: append([]string(nil), paths...)}
	if tr != nil {
		ix.jobID = tr.id
	} else {
		ix.jobID = ""
	}
	ix.mu.Unlock()
	run := func() {
		err := ix.process(ctx, paths, opts, tr)
		ix.mu.Lock()
		p := ix.progress
		ix.mu.Unlock()
		itemFailure := err == nil && p.Failed > 0
		if itemFailure {
			err = fmt.Errorf("已检查 %d 个文件，其中 %d 个处理失败", p.Done, p.Failed)
		}
		tr.finish(ctx, err)
		// space build epilogue: release the write target and record the
		// outcome so Activate can gate on coverage (V2-1)
		if wt, ok := ix.writeTarget.Load().(string); ok && wt != "" {
			ix.writeTarget.Store("")
			if ix.spaces != nil {
				if err != nil || ctx.Err() != nil {
					_ = ix.spaces.MarkSpaceError(wt, "build stopped or failed")
				} else {
					_ = ix.spaces.MarkSpaceDone(wt)
				}
			}
		}
		ix.mu.Lock()
		defer ix.mu.Unlock()
		ix.progress.Current = ""
		ix.progress.Step = MediaStep{}
		ix.progress.Elapsed = int64(time.Since(ix.started).Seconds())
		switch {
		case ctx.Err() != nil:
			ix.progress.Phase = "stopped"
		case err != nil:
			ix.progress.Phase = "failed"
			if itemFailure && p.Done > p.Failed {
				ix.progress.Phase = "partial"
			}
			ix.LastErr.Store(err.Error())
		default:
			ix.progress.Phase = "complete"
		}
		cancel()
		ix.cancel = nil
		ix.jobID = ""
		ix.running.Store(false)
		ix.LastRun.Store(time.Now())
		ix.Scans.Add(1)
	}
	if async {
		go run()
	} else {
		run()
	}
	return nil
}

type taskFile struct {
	FileRow
	client *tosbridge.Client
}

// Estimate unknown text sizes in chunks. Replace estimates with the actual
// chunk count immediately after extraction, including for compressed PDFs.
func (f taskFile) work(modelOK bool) int64 {
	if !modelOK || f.Kind != KindDocument {
		return 1
	}
	if strings.EqualFold(filepath.Ext(f.Path), ".pdf") || isOfficeExt(f.Path) {
		return 1 // extracted size unknown before reading
	}
	sz := f.Size
	if sz > maxTextBytes {
		sz = maxTextBytes // only the first MiB is embedded
	}
	const typicalBytes = 3 * (chunkSize - chunkOverlap)
	return max(int64(1), (sz+typicalBytes-1)/typicalBytes)
}

func (ix *Indexer) process(ctx context.Context, paths []string, opts MediaOptions, tr *jobTracker) error {
	media := opts.Enabled
	cfg, modelOK := ix.Config()
	if media && (!modelOK || !mediaAvailable(cfg.BaseURL)) {
		return errors.New("本地媒体索引不可用")
	}
	st, closeStore, err := ix.storeFor(cfg)
	if err != nil {
		return err
	}
	defer closeStore()
	var profiles map[string]string
	if media {
		profiles = mediaProfiles()
	}
	known, err := st.savedIndexes()
	if err != nil {
		return err
	}
	existing, err := st.KnownFilePaths()
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	var queue []taskFile
	var excluded []string
	slow := false
	var walk func(string, *tosbridge.Client, int) error
	walk = func(dir string, c *tosbridge.Client, depth int) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if depth > 64 {
			return fmt.Errorf("目录层级过深: %s", dir)
		}
		ix.mu.Lock()
		ix.progress.Current = dir
		ix.progress.DirectoryTotal = 0
		ix.progress.DirectoryDone = 0
		ix.progress.DirectoryETA = -1
		ix.mu.Unlock()
		d, err := ix.openDirectory(dir, c)
		if err != nil {
			return err
		}
		var children []string
		started := time.Now()
		lastTotal := -1
		for offset := 0; ; {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			rows, next, total, err := d.page(ctx, offset, false)
			if err != nil {
				return err
			}
			if lastTotal >= 0 && lastTotal != total {
				return fmt.Errorf("目录内容已变化，请重新索引: %s", dir)
			}
			lastTotal = total
			ix.mu.Lock()
			ix.progress.DirectoryTotal = total
			ix.progress.DirectoryDone = next
			ix.progress.Listed += next - offset
			if offset > 0 {
				ix.progress.DirectoryETA = int64(time.Since(started).Seconds()*float64(total-next)/float64(offset) + 0.5)
			}
			ix.mu.Unlock()
			if offset == 0 && total >= largeFolder {
				action, err := ix.ask(ctx)
				if err != nil {
					return err
				}
				if action == "skip" {
					excluded = append(excluded, dir)
					ix.mu.Lock()
					ix.progress.Excluded++
					ix.mu.Unlock()
					return nil
				}
				if action == "slow" {
					slow = true
					ix.mu.Lock()
					ix.progress.Slow = true
					ix.mu.Unlock()
				}
			}
			if offset == 0 {
				started = time.Now()
			}
			for _, e := range rows {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if e.IsDir {
					children = append(children, e.Path)
					continue
				}
				kind := classify(filepath.Ext(e.Name))
				if kind == "" || e.Size <= 0 || seen[e.Path] {
					continue
				}
				seen[e.Path] = true
				ix.mu.Lock()
				ix.progress.Total++
				saved, ok := known[e.Path]
				mediaOK := !media || kind == KindDocument || (!opts.Refresh && saved.canReuseMedia(profiles[kind]))
				if ok && saved.matches(e.MTime, e.Size, kind) && saved.embedded && mediaOK {
					ix.progress.Skipped++
					ix.progress.Done++
				} else {
					queue = append(queue, taskFile{FileRow{Path: e.Path, Name: e.Name, Kind: kind, Size: e.Size, MTime: e.MTime}, d.client})
				}
				ix.mu.Unlock()
			}
			if next >= total {
				break
			}
			offset = next
			if d.client != nil || slow {
				delay := 100 * time.Millisecond
				if slow {
					delay = time.Second
				}
				if err := pace(ctx, delay); err != nil {
					return err
				}
			}
		}
		for _, child := range children {
			if err := walk(child, d.client, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	for _, p := range paths {
		if err := walk(p, nil, 0); err != nil {
			return err
		}
	}
	sort.SliceStable(queue, func(i, j int) bool { return queue[i].Size < queue[j].Size })
	tr.discovered(queue)
	var total int64
	for _, f := range queue {
		total += f.work(modelOK)
	}
	ix.mu.Lock()
	ix.totalWork, ix.completedWork = total, 0
	if ctx.Err() == nil {
		ix.progress.Phase = "indexing"
	}
	ix.processing = time.Now()
	ix.sampled = 0
	ix.mu.Unlock()
	for _, f := range queue {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		tr.beat()
		ix.mu.Lock()
		ix.progress.Current = f.Path
		ix.progress.Parts, ix.progress.PartsDone = 0, 0
		ix.mu.Unlock()
		var chunks []string
		var readErr error
		var transcript *string
		if modelOK {
			if f.client == nil {
				real, e := filepath.EvalSymlinks(f.Path)
				if e != nil || !within(real, paths) {
					readErr = errors.New("路径已改变")
				}
			}
			if readErr == nil {
				if slow {
					if err := pace(ctx, 100*time.Millisecond); err != nil {
						return err
					}
				}
				chunks, readErr = fileChunks(ctx, f.Path, f.Kind, f.Name, f.Size, f.client)
				if media && f.Kind != KindDocument && readErr == nil {
					saved := known[f.Path]
					var text string
					if !opts.Refresh && saved.matches(f.MTime, f.Size, f.Kind) && saved.canReuseMedia(profiles[f.Kind]) {
						// Embedding model changed. Reuse only the matching local
						// transcript, never the old model's vectors.
						readErr = st.db.QueryRow("SELECT text FROM media_text WHERE path=? AND mtime=?", f.Path, f.MTime).Scan(&text)
					} else {
						res, err := ix.extractMedia(ctx, f, opts.LowCPU)
						readErr = err
						if err == nil {
							text = res.Text()
							if ix.mediaSink != nil {
								ix.mediaSink(f.Path, f.Kind, f.Size, f.MTime, res)
							}
						}
					}
					if readErr == nil {
						transcript = &text
						if text != "" {
							chunks = append(chunks, chunkText(text)...)
						}
					}
				}
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		ix.mu.Lock()
		ix.totalWork += int64(max(1, len(chunks))) - f.work(modelOK)
		ix.progress.Parts = len(chunks)
		ix.mu.Unlock()
		advance := func(n int) {
			ix.mu.Lock()
			ix.completedWork += int64(n - ix.progress.PartsDone)
			ix.progress.PartsDone = n
			ix.sampled = time.Since(ix.processing)
			ix.mu.Unlock()
		}
		if err := indexOne(ctx, st, cfg, modelOK && readErr == nil, f.Path, f.Name, f.Kind, f.Size, f.MTime, chunks, transcript, profiles[f.Kind], advance); err != nil {
			return err
		}
		ix.mu.Lock()
		ix.progress.Done++
		ix.sampled = time.Since(ix.processing)
		if len(chunks) == 0 {
			ix.completedWork++
		}
		if readErr != nil {
			ix.progress.Failed++
			ix.progress.LastFailure = f.Name + " · " + readErr.Error()
			tr.itemFailed(f.Path, readErr)
		} else if transcript != nil {
			ix.progress.MediaDone++
			if *transcript == "" {
				ix.progress.MediaEmpty++
			}
		}
		if readErr == nil {
			if transcript != nil {
				tr.itemDone(f.Path, "media")
			} else {
				tr.itemDone(f.Path, "indexed")
			}
		}
		ix.mu.Unlock()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// A partial job must never prune other library folders.
	var gone []string
	for path := range existing {
		if !seen[path] && within(path, paths) && !within(path, excluded) {
			gone = append(gone, path)
		}
	}
	if err := st.DeletePaths(gone); err != nil {
		return err
	}
	return st.DeleteFilePaths(gone)
}
