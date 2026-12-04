package search

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ericbyz/pagent/internal/embedcfg"
)

// textExts are the file extensions worth embedding; binary formats (PDF,
// office docs) need extractors and are out of MVP scope.
var textExts = map[string]bool{}

func init() {
	for _, e := range strings.Fields(
		".md .txt .log .csv .json .yaml .yml .toml .ini .conf .sh .bat .ps1" +
			" .py .go .js .ts .tsx .jsx .vue .html .css .sql .java .c .h .cpp .hpp" +
			" .rs .php .rb .swift .kt .cs .xml",
	) {
		textExts[e] = true
	}
}

// skipDirs are never walked.
var skipDirs = map[string]bool{
	".git": true, "node_modules": true, "__pycache__": true,
	"venv": true, ".venv": true, "dist": true, "target": true,
	"@tmp": true, ".trash": true, "#recycle": true, ".snapshot": true,
}

const (
	maxFileBytes = 1 << 20 // skip files over 1 MiB
	chunkSize    = 1200    // characters per chunk
	chunkOverlap = 200
	embedBatch   = 16
)

// Indexer owns the chunk store, the embedding client and background scans.
type Indexer struct {
	storePath string
	roots     []string // absolute trees to index (read-only use)
	workdir   string

	cfgPath atomic.Value // string
	mu      sync.Mutex   // serialises cfg swaps + reindex
	running atomic.Bool

	logger *slog.Logger

	// status
	Files   atomic.Int64
	Chunks  atomic.Int64
	LastRun atomic.Value // time.Time
	LastErr atomic.Value // string
}

// New builds an indexer over the given trees. cfgPath is the embed.cfg.json
// location; roots must be absolute paths.
func New(storePath, cfgPath, workdir string, roots []string, logger *slog.Logger) *Indexer {
	if logger == nil {
		logger = slog.Default()
	}
	ix := &Indexer{
		storePath: storePath,
		roots:     roots,
		workdir:   workdir,
		logger:    logger,
	}
	ix.cfgPath.Store(cfgPath)
	ix.LastErr.Store("")
	ix.LastRun.Store(time.Time{})
	return ix
}

// Store opens a short-lived handle for queries (indexer holds its own).
func (ix *Indexer) openStore() (*Store, func(), error) {
	st, err := Open(ix.storePath)
	if err != nil {
		return nil, nil, err
	}
	return st, func() { st.Close() }, nil
}

// embedRequest / embedResponse follow the OpenAI-compatible embeddings API.
type embedRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type embedResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float64 `json:"embedding"`
	} `json:"data"`
	Error any `json:"error"`
}

// Embed calls the configured OpenAI-compatible endpoint. base URL may end
// with or without /embeddings.
func Embed(ctx context.Context, cfg embedcfg.Config, inputs []string) ([][]float32, error) {
	url := strings.TrimRight(cfg.BaseURL, "/")
	if !strings.HasSuffix(url, "/embeddings") {
		url += "/embeddings"
	}
	body, _ := json.Marshal(embedRequest{Model: cfg.Model, Input: inputs})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embeddings %s: HTTP %d", url, resp.StatusCode)
	}
	var out embedResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if out.Error != nil {
		return nil, fmt.Errorf("embeddings error: %v", out.Error)
	}
	if len(out.Data) != len(inputs) {
		return nil, fmt.Errorf("embeddings: got %d vectors for %d inputs", len(out.Data), len(inputs))
	}
	vecs := make([][]float32, len(inputs))
	for _, d := range out.Data {
		v := make([]float32, len(d.Embedding))
		for i, f := range d.Embedding {
			v[i] = float32(f)
		}
		if d.Index < len(vecs) {
			vecs[d.Index] = v
		}
	}
	for i, v := range vecs {
		if v == nil {
			return nil, fmt.Errorf("embeddings: missing vector %d", i)
		}
	}
	return vecs, nil
}

// Query embeds the question and searches the store.
func (ix *Indexer) Query(ctx context.Context, q string, limit int) ([]Hit, error) {
	cfg, ok := ix.Config()
	if !ok {
		return nil, fmt.Errorf("no embedding model configured (Settings → 搜索)")
	}
	vecs, err := Embed(ctx, cfg, []string{q})
	if err != nil {
		return nil, err
	}
	st, done, err := ix.openStore()
	if err != nil {
		return nil, err
	}
	defer done()
	return st.Search(vecs[0], limit)
}

// Config returns the current embedding config; ok=false when unset.
func (ix *Indexer) Config() (embedcfg.Config, bool) {
	cfg, err := embedcfg.Load(ix.cfgPath.Load().(string))
	return cfg, err == nil && cfg.Valid()
}

// Status is the API view of the indexer state.
type Status struct {
	Files   int    `json:"files"`
	Chunks  int    `json:"chunks"`
	Running bool   `json:"running"`
	LastErr string `json:"last_error"`
}

// Status reports current counters.
func (ix *Indexer) Status() Status {
	st, done, err := ix.openStore()
	if err == nil {
		defer done()
		if n, err := st.Count(); err == nil {
			ix.Chunks.Store(int64(n))
		}
	}
	return Status{
		Files:   int(ix.Files.Load()),
		Chunks:  int(ix.Chunks.Load()),
		Running: ix.running.Load(),
		LastErr: ix.LastErr.Load().(string),
	}
}

// Reindex kicks a background incremental scan; returns false if one is
// already running.
func (ix *Indexer) Reindex() bool {
	if ix.running.Load() {
		return false
	}
	go ix.scan(context.Background())
	return true
}

// Start launches the first scan shortly after boot and hourly refreshes.
func (ix *Indexer) Start(ctx context.Context) {
	go func() {
		time.Sleep(5 * time.Second)
		if ctx.Err() != nil {
			return
		}
		ix.scan(ctx)
	}()
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				ix.scan(ctx)
			}
		}
	}()
}

// scan walks the trees and embeds what changed.
func (ix *Indexer) scan(ctx context.Context) {
	if !ix.running.CompareAndSwap(false, true) {
		return
	}
	defer ix.running.Store(false)

	cfg, ok := ix.Config()
	if !ok {
		return // not configured yet; API surfaces a hint instead
	}
	st, done, err := ix.openStore()
	if err != nil {
		ix.LastErr.Store(err.Error())
		return
	}
	defer done()

	known, err := st.KnownMtimes()
	if err != nil {
		ix.LastErr.Store(err.Error())
		return
	}
	seen := map[string]bool{}
	files := int64(0)

	roots := append([]string{ix.workdir}, ix.roots...)
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // unreadable entries are skipped, not fatal
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.IsDir() {
				if skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if !textExts[strings.ToLower(filepath.Ext(path))] {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.Size() == 0 || info.Size() > maxFileBytes {
				return nil
			}
			mt := info.ModTime().Unix()
			seen[path] = true
			files++
			if old, ok := known[path]; ok && old == mt {
				return nil // unchanged
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			chunks := chunkText(string(data))
			for start := 0; start < len(chunks); start += embedBatch {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				end := min(start+embedBatch, len(chunks))
				vecs, err := Embed(ctx, cfg, chunks[start:end])
				if err != nil {
					return err
				}
				batch := make([]Chunk, 0, end-start)
				for i, v := range vecs {
					batch = append(batch, Chunk{
						Path: path, MTime: mt, Pos: start + i,
						Text: chunks[start+i], Vec: v,
					})
				}
				if err := st.UpsertPath(batch); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil { // ctx cancelled or embed endpoint failed: stop this run
			ix.LastErr.Store(err.Error())
			ix.LastRun.Store(time.Now())
			return
		}
	}

	// drop chunks whose files disappeared
	var gone []string
	for p := range known {
		if !seen[p] {
			gone = append(gone, p)
		}
	}
	if err := st.DeletePaths(gone); err != nil {
		ix.LastErr.Store(err.Error())
		return
	}

	if n, err := st.Count(); err == nil {
		ix.Chunks.Store(int64(n))
	}
	ix.Files.Store(files)
	ix.LastErr.Store("")
	ix.LastRun.Store(time.Now())
}

// chunkText splits s into overlapping character windows on rune boundaries.
func chunkText(s string) []string {
	runes := []rune(s)
	if len(runes) <= chunkSize {
		return []string{s}
	}
	var out []string
	for start := 0; start < len(runes); start += chunkSize - chunkOverlap {
		end := min(start+chunkSize, len(runes))
		out = append(out, string(runes[start:end]))
		if end == len(runes) {
			break
		}
	}
	return out
}
