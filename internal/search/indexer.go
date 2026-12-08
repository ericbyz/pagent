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
	"github.com/ericbyz/pagent/internal/library"
	"github.com/ledongthuc/pdf"
)

// File kinds shown in the library. documents carry extractable text (plain
// text formats + text-based PDFs); audio/video/image are listed and matched
// by file name until a local ASR/vision model adds content extraction.
const (
	KindDocument = "document"
	KindAudio    = "audio"
	KindVideo    = "video"
	KindImage    = "image"
	KindOther    = "other"
)

// kindExts maps the recognized extensions to a kind (two-column table:
// ext then kind). Extensions not listed are never indexed; ".pdf" is a
// document whose text needs extraction.
const kindExts = `
	.md document      .txt document    .log document    .csv document
	.json document    .yaml document   .yml document    .toml document
	.ini document     .conf document   .sh document     .bat document
	.ps1 document     .py document     .go document     .js document
	.ts document      .tsx document    .jsx document    .vue document
	.html document    .css document    .sql document    .java document
	.c document       .h document      .cpp document    .hpp document
	.rs document      .php document    .rb document     .swift document
	.kt document      .cs document     .xml document    .pdf document
	.mp3 audio   .wav audio   .flac audio  .m4a audio  .aac audio  .ogg audio  .opus audio  .wma audio
	.mp4 video   .mkv video   .avi video   .mov video  .webm video .wmv video  .flv video  .m4v video
	.jpg image   .jpeg image  .png image   .gif image  .webp image .bmp image  .heic image .heif image
	.tiff image  .tif image
`

// classify returns the library kind for an extension ("" = not indexed).
func classify(ext string) string {
	lower := "." + strings.ToLower(strings.TrimPrefix(ext, "."))
	fields := strings.Fields(kindExts)
	for i := 0; i+1 < len(fields); i += 2 {
		if fields[i] == lower {
			return fields[i+1]
		}
	}
	return ""
}

// skipDirs are never walked.
var skipDirs = map[string]bool{
	".git": true, "node_modules": true, "__pycache__": true,
	"venv": true, ".venv": true, "dist": true, "target": true,
	"@tmp": true, ".trash": true, "#recycle": true, ".snapshot": true,
}

const (
	maxTextBytes = 1 << 20  // skip text files over 1 MiB
	maxPDFBytes  = 64 << 20 // text-based PDFs up to 64 MiB
	chunkSize    = 1200     // characters per chunk
	chunkOverlap = 200
	embedBatch   = 16
)

// Indexer owns the chunk store, the embedding client and background scans.
type Indexer struct {
	storePath   string
	cfgPath     atomic.Value // string: embed.cfg.json
	libraryPath atomic.Value // string: library.json (selected shared folders)

	mu      sync.Mutex // serialises cfg swaps + reindex
	running atomic.Bool
	Scans   atomic.Int64 // completed scan runs (test synchronization)

	logger *slog.Logger

	// status
	Files   atomic.Int64
	Chunks  atomic.Int64
	LastRun atomic.Value // time.Time
	LastErr atomic.Value // string
}

// New builds an indexer over the shared folders selected in libraryPath.
func New(storePath, cfgPath, libraryPath string, logger *slog.Logger) *Indexer {
	if logger == nil {
		logger = slog.Default()
	}
	ix := &Indexer{
		storePath: storePath,
		logger:    logger,
	}
	ix.cfgPath.Store(cfgPath)
	ix.libraryPath.Store(libraryPath)
	ix.LastErr.Store("")
	ix.LastRun.Store(time.Time{})
	return ix
}

// Roots reads the currently selected library folders.
func (ix *Indexer) Roots() []string {
	r, err := library.Load(ix.libraryPath.Load().(string))
	if err != nil {
		return nil
	}
	return r.Paths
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
		return nil, fmt.Errorf("no embedding model configured")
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
	Files   int            `json:"files"`
	Chunks  int            `json:"chunks"`
	Running bool           `json:"running"`
	LastErr string         `json:"last_error"`
	Roots   []string       `json:"roots"`
	Kinds   map[string]int `json:"kinds"`
	ModelOK bool           `json:"model_configured"`
}

// Status reports current counters plus the library shape.
func (ix *Indexer) Status() Status {
	_, modelOK := ix.Config()
	out := Status{
		Roots:   ix.Roots(),
		LastErr: ix.LastErr.Load().(string),
		Running: ix.running.Load(),
		ModelOK: modelOK,
	}
	st, done, err := ix.openStore()
	if err == nil {
		defer done()
		if n, err := st.Count(); err == nil {
			ix.Chunks.Store(int64(n))
			out.Chunks = n
		}
		if kinds, err := st.CountByKind(); err == nil {
			out.Kinds = kinds
			total := 0
			for _, n := range kinds {
				total += n
			}
			ix.Files.Store(int64(total))
			out.Files = total
		}
	}
	if out.Kinds == nil {
		out.Kinds = map[string]int{}
	}
	return out
}

// ListFiles is the library browser query.
func (ix *Indexer) ListFiles(kind, q string, limit, offset int) ([]FileRow, error) {
	st, done, err := ix.openStore()
	if err != nil {
		return nil, err
	}
	defer done()
	return st.ListFiles(kind, q, limit, offset)
}

// CountByKind powers the filter badges.
func (ix *Indexer) CountByKind() (map[string]int, error) {
	st, done, err := ix.openStore()
	if err != nil {
		return nil, err
	}
	defer done()
	return st.CountByKind()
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

// scan walks the selected folders. The manifest (files table) is always
// refreshed — the library browser works before any embedding model is
// configured — while content vectors are only written when one is set.
func (ix *Indexer) scan(ctx context.Context) {
	if !ix.running.CompareAndSwap(false, true) {
		return
	}
	defer ix.running.Store(false)

	roots := ix.Roots()
	if len(roots) == 0 {
		ix.LastRun.Store(time.Now())
		ix.Scans.Add(1)
		return
	}
	cfg, modelOK := ix.Config()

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
	knownFiles, err := st.KnownFilePaths()
	if err != nil {
		ix.LastErr.Store(err.Error())
		return
	}
	seen := map[string]bool{} // paths seen this run
	files := int64(0)
	fail := func(err error) {
		ix.LastErr.Store(err.Error())
		ix.LastRun.Store(time.Now())
		ix.Scans.Add(1)
	}

	var rootErrs []string
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if path == root {
					// the user picked this folder but the service cannot
					// read it — surface instead of silently indexing zero
					rootErrs = append(rootErrs, fmt.Sprintf("%s: %v", root, err))
				}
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
			kind := classify(filepath.Ext(path))
			if kind == "" || strings.HasPrefix(d.Name(), ".") {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.Size() == 0 {
				return nil
			}
			mt := info.ModTime().Unix()
			seen[path] = true
			files++
			if old, ok := known[path]; ok && old == mt {
				return nil // unchanged
			}

			// manifest row: every recognized file, any kind
			row := FileRow{Path: path, Name: d.Name(), Kind: kind, Size: info.Size(), MTime: mt}
			// content to embed: text/pdf bodies, media file names
			var chunks []string
			switch {
			case kind == KindDocument && strings.ToLower(filepath.Ext(path)) == ".pdf":
				if info.Size() <= maxPDFBytes {
					if txt := pdfText(path); txt != "" {
						chunks = chunkText(txt)
					}
				}
			case kind == KindDocument:
				if info.Size() <= maxTextBytes {
					data, err := os.ReadFile(path)
					if err == nil {
						chunks = chunkText(string(data))
					}
				}
			default: // audio / video / image: name-level match only, for now
				chunks = []string{strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))}
			}
			if err := st.UpsertFiles([]FileRow{row}); err != nil {
				return err
			}
			if !modelOK {
				return nil
			}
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
			fail(err)
			return
		}
	}

	// drop entries whose files disappeared
	var gone []string
	for p := range known {
		if !seen[p] {
			gone = append(gone, p)
		}
	}
	if err := st.DeletePaths(gone); err != nil {
		fail(err)
		return
	}
	var goneFiles []string
	for p := range knownFiles {
		if !seen[p] {
			goneFiles = append(goneFiles, p)
		}
	}
	if err := st.DeleteFilePaths(goneFiles); err != nil {
		fail(err)
		return
	}

	if n, err := st.Count(); err == nil {
		ix.Chunks.Store(int64(n))
	}
	ix.Files.Store(files)
	if len(rootErrs) > 0 && files == 0 {
		ix.LastErr.Store("cannot read selected folders: " + strings.Join(rootErrs, "; "))
	} else {
		ix.LastErr.Store("")
	}
	ix.LastRun.Store(time.Now())
	ix.Scans.Add(1)
}

// pdfText extracts the text layer of a text-based PDF; scanned PDFs and
// malformed files yield "" (the file is still listed in the manifest).
func pdfText(path string) string {
	defer func() { _ = recover() }() // the extractor panics on some malformed files
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	r, err := pdf.NewReader(f, info.Size())
	if err != nil {
		return ""
	}
	var buf bytes.Buffer
	for i := 1; i <= r.NumPage(); i++ {
		p := r.Page(i)
		if p.V.IsNull() {
			continue
		}
		txt, err := p.GetPlainText(nil)
		if err != nil {
			continue
		}
		buf.WriteString(txt)
		buf.WriteString("\n")
		if buf.Len() > 8<<20 {
			break // sanity cap: far beyond any useful chunking
		}
	}
	return buf.String()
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
