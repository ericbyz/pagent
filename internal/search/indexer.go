package search

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"

	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ericbyz/pagent/internal/ai"
	"github.com/ericbyz/pagent/internal/embedcfg"
	"github.com/ericbyz/pagent/internal/jobs"
	"github.com/ericbyz/pagent/internal/library"
	"github.com/ericbyz/pagent/internal/media"
	"github.com/ericbyz/pagent/internal/model"
	"github.com/ericbyz/pagent/internal/tosbridge"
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
// document whose text needs extraction. ".docx"/".pptx"/".xlsx"/".epub"
// are zip containers whose text officeText() extracts; ".ts" stays
// TypeScript so camera MPEG-TS uses ".mts"/".m2ts".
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
	.docx document    .pptx document   .xlsx document   .epub document
	.srt document     .ass document    .vtt document    .sub document
	.eml document     .rst document    .tex document    .nfo document
	.mp3 audio   .wav audio   .flac audio  .m4a audio  .aac audio  .ogg audio  .opus audio  .wma audio
	.amr audio   .aiff audio  .aif audio   .m4b audio  .mka audio
	.mp4 video   .mkv video   .avi video   .mov video  .webm video .wmv video  .flv video  .m4v video
	.3gp video   .mts video   .m2ts video  .ogv video  .vob video  .f4v video  .rm video   .rmvb video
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
	maxTextBytes = 1 << 20  // embed the first 1 MiB of a plain-text file
	maxTextScan  = 16 << 20 // plain-text files up to 16 MiB get partial indexing
	maxPDFBytes  = 64 << 20 // text-based PDFs up to 64 MiB
	// zip-based office/epub containers: raw size cap and extracted-text cap.
	// Compression means a small-looking docx can unpack a lot of text, so the
	// extraction result is capped instead of the file size alone.
	maxOfficeBytes = 64 << 20
	maxOfficeText  = 2 << 20
	// TODO(settings): maxTextBytes / maxTextScan / maxOfficeText and the
	// media duration cap in local_media.py should become user-facing limits
	// on the settings page instead of compile-time constants.
	chunkSize    = 480 // characters per chunk
	chunkOverlap = 64
	embedBatch   = 16
)

// Indexer owns the chunk store, the embedding client and background scans.
type Indexer struct {
	storePath   string
	cfgPath     atomic.Value // string: embed.cfg.json
	libraryPath atomic.Value // string: library.json (selected shared folders)

	cancel                   context.CancelFunc
	progress                 Progress
	decision                 chan string
	started                  time.Time
	processing               time.Time
	sampled                  time.Duration
	completedWork, totalWork int64
	mu                       sync.Mutex // serialises cfg swaps + reindex
	running                  atomic.Bool
	Scans                    atomic.Int64 // completed scan runs (test synchronization)

	sessionPath atomic.Value // string: tos.session.json (delegated login)

	submitMu sync.Mutex  // serialize selection, durable job creation and dispatch
	jobStore *jobs.Store // V2 job persistence (nil = in-memory only)
	jobID    string      // current run's job id (jobStore != nil), under mu

	spaces      *SpaceStore  // V2 index spaces (nil = legacy-only mode)
	writeTarget atomic.Value // string: space id receiving chunk_embeddings writes

	// mediaSink persists structured worker results (V2 M04); nil = skip
	mediaSink func(path, kind string, size, mtime int64, res media.Result)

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
	ix.sessionPath.Store("")
	ix.LastErr.Store("")
	ix.LastRun.Store(time.Time{})
	return ix
}

// SetSessionPath points the indexer at the delegated TOS session file
// (captured from the browser when the user opens the library page).
func (ix *Indexer) SetSessionPath(path string) { ix.sessionPath.Store(path) }

// sessionClient builds a TOS client acting as the delegated user.
func (ix *Indexer) sessionClient() (*tosbridge.Client, error) {
	s, err := library.LoadSession(ix.sessionPath.Load().(string))
	if err != nil || s.Cookie == "" || s.Base == "" {
		return nil, errors.New("no delegated TOS session")
	}
	return tosbridge.NewCookieClient(s.Base, s.Cookie)
}

// Roots reads the currently selected library folders.
func (ix *Indexer) Roots() []string {
	r, err := library.Load(ix.libraryPath.Load().(string))
	if err != nil {
		return nil
	}
	return r.Paths
}

// SetSpaces attaches the V2 space store (nil = legacy-only mode: writes
// and reads stay on the pre-V2 tables).
func (ix *Indexer) SetSpaces(ss *SpaceStore) { ix.spaces = ss }

// SpacesStore exposes the space store to the API layer.
func (ix *Indexer) SpacesStore() *SpaceStore { return ix.spaces }

// StartSpaceBuild redirects chunk_embeddings writes to the given space and
// reindexes the current roots into it. Queries keep serving the bound
// space until Activate flips the binding (V2-1).
func (ix *Indexer) StartSpaceBuild(id string) error {
	if ix.spaces == nil {
		return errors.New("space store not available")
	}
	sp, err := ix.spaces.Space(id)
	if err != nil {
		return err
	}
	if sp.Status != SpaceBuilding {
		return fmt.Errorf("space %s is %s, want building", id, sp.Status)
	}
	roots := ix.Roots()
	if len(roots) == 0 {
		return errors.New("没有资料库根目录")
	}
	cfg, ok := ix.Config()
	if !ok || (sp.ModelID != cfg.Model && sp.ModelID != "remote:"+cfg.Model) {
		return errors.New("索引空间和当前向量模型不匹配，请先检查模型设置")
	}
	if err := ix.validateSelection(roots, MediaOptions{}); err != nil {
		return err
	}
	return ix.startTarget(context.Background(), roots, true, MediaOptions{}, id)
}

// PrepareSpace creates (or resurrects) the space for the given embedding
// configuration. Local pinned models carry their manifest identity;
// anything else is a remote model whose dimensions backfill on first write.
func (ix *Indexer) PrepareSpace(cfg embedcfg.Config) (*Space, error) {
	if ix.spaces == nil {
		return nil, errors.New("space store not available")
	}
	var m *model.Manifest
	for _, pin := range ai.PinnedLocalEmbedders() {
		if pin.ModelID == cfg.Model {
			m = pin
			break
		}
	}
	if m == nil {
		m = &model.Manifest{
			ModelID: "remote:" + cfg.Model, Provider: "openai-compat", Backend: "remote",
			Capabilities: []string{CapabilityDocument}, Dimensions: 0,
		}
	}
	return ix.spaces.CreateSpace(m)
}

// Store opens a short-lived handle for queries (indexer holds its own).
func (ix *Indexer) openStore() (*Store, func(), error) {
	cfg, _ := ix.Config()
	return ix.storeFor(cfg)
}

// Pin each reader and scanner to the model used for its vectors, even if
// settings change during a request. Never store endpoint secrets in SQLite.
func (ix *Indexer) storeFor(cfg embedcfg.Config) (*Store, func(), error) {
	st, err := Open(ix.storePath)
	if err != nil {
		return nil, nil, err
	}
	st.modelName = cfg.Model
	st.model = fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimRight(cfg.BaseURL, "/")+"\x00"+cfg.Model)))
	// V2 routing: reads come from the bound space when it is a NEW
	// (chunk_embeddings-backed) one; legacy bindings keep the old scan.
	// Writes go to the explicit build target, else to the bound active
	// space so incremental reindexes keep it fresh.
	if ix.spaces != nil {
		if bound, _ := ix.spaces.BoundSpace(); bound != nil && !strings.HasPrefix(bound.ID, "legacy:") {
			st.readSpace = bound.ID
			if bound.Status == SpaceActive {
				st.writeSpace = bound.ID
			}
		}
		if wt, ok := ix.writeTarget.Load().(string); ok && wt != "" {
			st.writeSpace = wt
		}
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
		if d.Index >= 0 && d.Index < len(vecs) {
			vecs[d.Index] = v
		}
	}
	for i, v := range vecs {
		if len(v) == 0 {
			return nil, fmt.Errorf("embeddings: missing vector %d", i)
		}
	}
	return vecs, nil
}

// Query embeds the question and searches the store.
func (ix *Indexer) Query(ctx context.Context, q string, limit int) ([]Hit, error) {
	return ix.QueryIn(ctx, q, limit, "", "")
}

var ErrLibraryRoot = errors.New("共享文件夹未加入资料库")

func (ix *Indexer) libraryRoots(root string) ([]string, error) {
	roots := ix.Roots()
	if root == "" {
		return roots, nil
	}
	for _, r := range roots {
		if r == root {
			return []string{r}, nil
		}
	}
	return nil, ErrLibraryRoot
}

func (ix *Indexer) Browse(root, kind, q string, limit, offset int) ([]FileRow, map[string]int, int, error) {
	roots, err := ix.libraryRoots(root)
	if err != nil {
		return nil, nil, 0, err
	}
	st, done, err := ix.openStore()
	if err != nil {
		return nil, nil, 0, err
	}
	defer done()
	files, err := st.ListFiles(roots, kind, q, limit, offset)
	if err != nil {
		return nil, nil, 0, err
	}
	filter, args := libraryFilter(roots, "", q)
	counts, err := st.countByKind(filter, args...)
	total := counts[kind]
	if kind == "" {
		for _, n := range counts {
			total += n
		}
	}
	return files, counts, total, err
}

func (ix *Indexer) QueryIn(ctx context.Context, q string, limit int, root, kind string) ([]Hit, error) {
	hits, _, err := ix.QueryWithStatus(ctx, q, limit, root, kind)
	return hits, err
}

// QueryWithStatus reports when an embedding failure limited the search
// to filenames and indexed text, including when they yield no hits.
func (ix *Indexer) QueryWithStatus(ctx context.Context, q string, limit int, root, kind string) ([]Hit, bool, error) {
	roots, err := ix.libraryRoots(root)
	if err != nil {
		return nil, false, err
	}
	cfg, ok := ix.Config()
	var vector []float32
	var degraded bool
	if ok {
		timeout, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		vecs, err := Embed(timeout, cfg, []string{q})
		if err == nil {
			vector = vecs[0]
		} else {
			degraded = true
		}
	}
	st, done, err := ix.storeFor(cfg)
	if err != nil {
		return nil, false, err
	}
	defer done()
	hits, err := st.hybridIn(ctx, vector, q, limit, roots, kind)
	if err == nil && len(hits) > 0 {
		paths := make([]string, len(hits))
		for i := range hits {
			paths[i] = hits[i].Path
		}
		labels, e := st.indexLabels(paths)
		if e != nil {
			return nil, false, e
		}
		for i := range hits {
			hits[i].Index = labels[hits[i].Path]
		}
	}
	return hits, degraded, err
}

// Config returns the current embedding config; ok=false when unset.
func (ix *Indexer) Config() (embedcfg.Config, bool) {
	cfg, err := embedcfg.Load(ix.cfgPath.Load().(string))
	return cfg, err == nil && cfg.Valid()
}

// Status is the API view of the indexer state.
type Status struct {
	MediaModels []MediaModel   `json:"media_models"`
	MediaGate   MediaGate      `json:"media_gate"`
	Progress    Progress       `json:"progress"`
	Files       int            `json:"files"`
	Chunks      int            `json:"chunks"`
	Running     bool           `json:"running"`
	LastErr     string         `json:"last_error"`
	Roots       []string       `json:"roots"`
	Kinds       map[string]int `json:"kinds"`
	MediaReady  bool           `json:"media_ready"`
	ModelOK     bool           `json:"model_configured"`
}

// Status reports current counters plus the library shape.
func (ix *Indexer) Status() Status {
	_, modelOK := ix.Config()
	out := Status{MediaModels: mediaModels(), MediaGate: mediaGate(),
		Progress: ix.snapshot(),
		Roots:    ix.Roots(),
		LastErr:  ix.LastErr.Load().(string),
		Running:  ix.running.Load(),
		ModelOK:  modelOK, MediaReady: ix.MediaReady(),
	}
	st, done, err := ix.openStore()
	if err == nil {
		defer done()
		if n, err := st.Count(); err == nil {
			ix.Chunks.Store(int64(n))
			out.Chunks = n
		}
		if kinds, err := st.countByKind(""); err == nil {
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

// Indexed gates delegated reads on both current share selection and an
// exact, current index record. Never forward an arbitrary path to TOS.
func (ix *Indexer) Indexed(path string) bool {
	if filepath.ToSlash(filepath.Clean(path)) != filepath.ToSlash(path) || !within(path, ix.Roots()) {
		return false
	}
	st, done, err := ix.openStore()
	if err != nil {
		return false
	}
	defer done()
	var found int
	return st.db.QueryRow("SELECT 1 FROM files WHERE path=? AND "+indexedFile, path).Scan(&found) == nil
}

// ListFiles is the library browser query.
func (ix *Indexer) ListFiles(kind, q string, limit, offset int) ([]FileRow, error) {
	st, done, err := ix.openStore()
	if err != nil {
		return nil, err
	}
	defer done()
	return st.ListFiles(ix.Roots(), kind, q, limit, offset)
}

// CountByKind powers the filter badges.
func (ix *Indexer) CountByKind() (map[string]int, error) {
	st, done, err := ix.openStore()
	if err != nil {
		return nil, err
	}
	defer done()
	filter, args := libraryFilter(ix.Roots(), "", "")
	return st.countByKind(filter, args...)
}

// CountFiles is the filtered manifest total for the library pager.
func (ix *Indexer) CountFiles(kind, q string) (int, error) {
	st, done, err := ix.openStore()
	if err != nil {
		return 0, err
	}
	defer done()
	return st.CountFiles(ix.Roots(), kind, q)
}

// Configure never starts a scan, including after a model switch.
func (ix *Indexer) Configure(cfg embedcfg.Config) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if err := embedcfg.Save(ix.cfgPath.Load().(string), cfg); err != nil {
		return err
	}
	if ix.cancel != nil {
		ix.progress.Phase = "stopping"
		ix.cancel()
	}
	return nil
}

func (ix *Indexer) Stop() {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.cancel != nil {
		ix.progress.Phase = "stopping"
		ix.cancel()
	}
	// keep the durable job row consistent with the in-memory stop
	if ix.jobStore != nil && ix.jobID != "" {
		if err := ix.jobStore.RequestCancel(ix.jobID); err != nil {
			ix.logger.Warn("jobs: request cancel", "job", ix.jobID, "err", err)
		}
	}
}

// pdfText extracts the text layer of a text-based PDF; scanned PDFs and
// malformed files yield "" (the file is still listed in the manifest).
func pdfText(path string) string {
	defer func() { _ = recover() }() // the extractor panics on some malformed files
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return pdfTextData(data)
}

// pdfTextData is pdfText for in-memory content (TOS API reads).
func pdfTextData(data []byte) (txt string) {
	defer func() { _ = recover() }()
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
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

// officeExts are zip-based document containers that officeText() reads.
var officeExts = map[string]bool{
	".docx": true, ".pptx": true, ".xlsx": true, ".epub": true,
}

func isOfficeExt(path string) bool {
	return officeExts[strings.ToLower(filepath.Ext(path))]
}

// xmlText strips markup from one container part and appends the character
// data to buf, breaking after block elements so chunks keep sentence
// boundaries. Strict mode is off so EPUB HTML entities (&nbsp; ...) decode;
// malformed parts yield whatever parsed before the error, never a failure.
// xlsx shared-string cells (<c t="s"><v>N</v></c>) carry only an index into
// sharedStrings.xml, which officeText already includes, so their <v> text is
// skipped to keep raw cell numbers out of the index.
func xmlText(buf *bytes.Buffer, data []byte) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	dec.AutoClose = xml.HTMLAutoClose
	dec.Entity = xml.HTMLEntity
	breaker := func(local string) {
		switch strings.ToLower(local) {
		case "p", "div", "br", "hr", "li", "tr", "title",
			"h1", "h2", "h3", "h4", "h5", "h6":
			buf.WriteString("\n")
		}
	}
	skip := 0 // nesting depth inside an xlsx shared-string <c> cell
	for {
		tok, err := dec.Token()
		if err != nil {
			return
		}
		switch t := tok.(type) {
		case xml.CharData:
			if skip == 0 {
				buf.Write(t)
			}
		case xml.StartElement:
			if skip > 0 {
				skip++
				continue
			}
			if strings.EqualFold(t.Name.Local, "c") {
				for _, a := range t.Attr {
					if strings.EqualFold(a.Name.Local, "t") && a.Value == "s" {
						skip = 1
					}
				}
			}
			if skip == 0 {
				breaker(t.Name.Local)
			}
		case xml.EndElement:
			if skip > 0 {
				skip--
				continue
			}
			breaker(t.Name.Local)
		}
	}
}

// officeText pulls the text of one zip-based document (OOXML or EPUB): it
// keeps only the content parts of the container, strips markup and caps the
// result at maxOfficeText. Encrypted or malformed archives return "".
func officeText(ext string, data []byte) string {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ""
	}
	keep := func(name string) bool {
		l := strings.ToLower(name)
		switch strings.ToLower(ext) {
		case ".docx":
			return l == "word/document.xml" || l == "word/footnotes.xml" ||
				l == "word/endnotes.xml" || l == "word/comments.xml"
		case ".pptx":
			return (strings.HasPrefix(l, "ppt/slides/") ||
				strings.HasPrefix(l, "ppt/notesslides/")) &&
				strings.HasSuffix(l, ".xml") && !strings.Contains(l, "_rels/")
		case ".xlsx":
			return l == "xl/sharedstrings.xml" ||
				(strings.HasPrefix(l, "xl/worksheets/") && strings.HasSuffix(l, ".xml"))
		case ".epub":
			return !strings.HasPrefix(l, "meta-inf/") &&
				(strings.HasSuffix(l, ".xhtml") || strings.HasSuffix(l, ".html") ||
					strings.HasSuffix(l, ".htm"))
		}
		return false
	}
	var buf bytes.Buffer
	for _, f := range zr.File {
		if !keep(f.Name) || f.UncompressedSize64 > uint64(maxOfficeText) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		part, err := io.ReadAll(io.LimitReader(rc, maxOfficeText+1))
		rc.Close()
		if err != nil || len(part) > maxOfficeText {
			continue
		}
		xmlText(&buf, part)
		if buf.Len() > maxOfficeText {
			buf.Truncate(maxOfficeText)
			break
		}
	}
	return buf.String()
}

// fileChunks extracts the embeddable text of one local file: document bodies
// (plain text or PDF text layer) or the bare name for media kinds.
func fileChunks(ctx context.Context, path, kind, name string, size int64, client *tosbridge.Client) ([]string, error) {
	read := func(limit int64) ([]byte, error) {
		if client != nil {
			return client.FMReadContext(ctx, path, limit)
		}
		return os.ReadFile(path)
	}
	var chunks []string
	switch {
	case kind == KindDocument && strings.ToLower(filepath.Ext(path)) == ".pdf":
		if size <= maxPDFBytes {
			data, err := read(maxPDFBytes)
			if err != nil {
				return nil, err
			}
			if txt := pdfTextData(data); txt != "" {
				chunks = chunkText(txt)
			}
		}
	case kind == KindDocument && isOfficeExt(path):
		if size <= maxOfficeBytes {
			data, err := read(maxOfficeBytes)
			if err != nil {
				return nil, err
			}
			if txt := officeText(filepath.Ext(path), data); txt != "" {
				chunks = chunkText(txt)
			}
		}
	case kind == KindDocument:
		// plain text: embed the first maxTextBytes even when the file is
		// larger, so multi-megabyte books stay searchable instead of being
		// reduced to their file name.
		if size <= maxTextScan {
			var stream io.ReadCloser
			var err error
			if client != nil {
				stream, err = client.OpenFile(ctx, path)
			} else {
				stream, err = os.Open(path)
			}
			if err != nil {
				return nil, err
			}
			defer stream.Close()
			data, err := io.ReadAll(io.LimitReader(stream, maxTextBytes))
			if err != nil {
				return nil, err
			}
			chunks = chunkText(string(data))
		}
	default: // audio / video / image: name-level match only, for now
		chunks = []string{strings.TrimSuffix(name, filepath.Ext(name))}
	}
	return chunks, nil
}

// indexOne writes the manifest row and, when a model is configured, the
// content vectors for one file.
func indexOne(ctx context.Context, st *Store, cfg embedcfg.Config, modelOK bool,
	path, name, kind string, size, mt int64, chunks []string, media *string, profile string, advance func(int)) error {
	if err := st.UpsertFiles([]FileRow{{
		Path: path, Name: name, Kind: kind, Size: size, MTime: mt,
	}}); err != nil {
		return err
	}
	if !modelOK {
		return nil
	}
	if len(chunks) == 0 {
		return st.DeletePaths([]string{path})
	}
	batch := make([]Chunk, 0, len(chunks))
	for start := 0; start < len(chunks); start += embedBatch {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		end := min(start+embedBatch, len(chunks))
		vecs, err := Embed(ctx, cfg, chunks[start:end])
		if err != nil {
			return err
		}

		advance(end)
		for i, v := range vecs {
			batch = append(batch, Chunk{
				Path: path, MTime: mt, Pos: start + i,
				Text: chunks[start+i], Vec: v,
			})
		}
	}
	return st.writeIndex(batch, media, profile)
}

// skipFMName mirrors the local walk's skip rules for TOS listings.
func skipFMName(name string) bool {
	return strings.HasPrefix(name, ".") || name == "#recycle" || name == "@tmp"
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
