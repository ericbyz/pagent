// Package search implements the NAS semantic index: chunk embedded text
// files, store vectors in SQLite, and answer cosine-similarity queries.
// Brute-force cosine over float32 blobs is deliberately simple — at NAS
// personal scale (tens of thousands of chunks) a query stays well under a
// second without any native vector extension.
package search

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	_ "modernc.org/sqlite" // pure-Go driver (CGO_ENABLED=0 builds)
)

// Store is the SQLite-backed chunk index.
type Store struct {
	db        *sql.DB
	modelName string // display name only, never the embedding endpoint or credentials
	model     string // legacy per-file tag: hex(sha256(baseURL + 0x00 + model))

	// V2 space routing (architecture-v2.md §6). writeSpace receives
	// chunk_embeddings rows on every write ("" = legacy-only mode, old
	// tables only). readSpace switches the vector scan: "" keeps the
	// legacy chunks+file_models scan; a space id scans chunk_embeddings.
	writeSpace string
	readSpace  string
}

// Open opens (creating if needed) the index database and ensures the schema.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// WAL keeps background indexing from blocking queries; busy_timeout
	// makes short overlaps (a scan closing while a query opens) wait
	// instead of failing with SQLITE_BUSY.
	for _, stmt := range []string{
		"PRAGMA busy_timeout=5000",
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
		`CREATE TABLE IF NOT EXISTS chunks (
			id     INTEGER PRIMARY KEY,
			path   TEXT NOT NULL,
			mtime  INTEGER NOT NULL,
			pos    INTEGER NOT NULL,
			text   TEXT NOT NULL,
			vec    BLOB NOT NULL
		)`,
		"CREATE INDEX IF NOT EXISTS idx_chunks_path ON chunks(path)",
		"CREATE TABLE IF NOT EXISTS media_text (path TEXT PRIMARY KEY, mtime INTEGER NOT NULL, text TEXT NOT NULL)",
		"CREATE TRIGGER IF NOT EXISTS cleanup_media AFTER DELETE ON chunks BEGIN DELETE FROM media_text WHERE path=OLD.path; END",
		"CREATE TABLE IF NOT EXISTS file_models (path TEXT PRIMARY KEY, model TEXT NOT NULL)",
		"CREATE TRIGGER IF NOT EXISTS cleanup_file_model AFTER DELETE ON chunks BEGIN DELETE FROM file_models WHERE path=OLD.path; END",
		// Additional provenance is committed with the vectors. Old libraries
		// keep working without a destructive migration or a full rescan.
		`CREATE TABLE IF NOT EXISTS file_index_details (
			path TEXT PRIMARY KEY, model_name TEXT NOT NULL,
			file_size INTEGER NOT NULL, parts INTEGER NOT NULL,
			media_profile TEXT NOT NULL
		)`,
		`CREATE TRIGGER IF NOT EXISTS cleanup_index_details AFTER DELETE ON file_models
			BEGIN DELETE FROM file_index_details WHERE path=OLD.path; END`,
		// library manifest: every recognized file in the selected folders,
		// including media that has no text content to embed yet
		`CREATE TABLE IF NOT EXISTS files (
			path  TEXT PRIMARY KEY,
			name  TEXT NOT NULL,
			kind  TEXT NOT NULL,
			size  INTEGER NOT NULL,
			mtime INTEGER NOT NULL
		)`,
		"CREATE INDEX IF NOT EXISTS idx_files_kind ON files(kind)",
		// V2 index spaces (mirror of migration 004 — IF NOT EXISTS keeps
		// test stores and pre-migration databases self-sufficient)
		`CREATE TABLE IF NOT EXISTS ai_index_spaces (
			space_id   TEXT PRIMARY KEY,
			space_type TEXT NOT NULL,
			model_id   TEXT NOT NULL,
			model_fingerprint TEXT NOT NULL,
			dimensions INTEGER NOT NULL,
			metric     TEXT NOT NULL DEFAULT 'cosine',
			normalization TEXT,
			preprocessing_version TEXT,
			status     TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			completed_at INTEGER,
			UNIQUE(space_type, model_fingerprint)
		)`,
		`CREATE TABLE IF NOT EXISTS ai_index_bindings (
			capability TEXT PRIMARY KEY,
			space_id   TEXT NOT NULL,
			updated_at INTEGER NOT NULL,
			FOREIGN KEY(space_id) REFERENCES ai_index_spaces(space_id)
		)`,
		`CREATE TABLE IF NOT EXISTS chunk_embeddings (
			path      TEXT NOT NULL,
			mtime     INTEGER NOT NULL,
			pos       INTEGER NOT NULL,
			space_id  TEXT NOT NULL,
			dimensions INTEGER NOT NULL,
			vector    BLOB NOT NULL,
			created_at INTEGER NOT NULL,
			PRIMARY KEY(path, mtime, pos, space_id),
			FOREIGN KEY(space_id) REFERENCES ai_index_spaces(space_id)
		)`,
		"CREATE INDEX IF NOT EXISTS idx_chunk_embeddings_space ON chunk_embeddings(space_id)",
		`CREATE TABLE IF NOT EXISTS file_index_state (
			path      TEXT PRIMARY KEY,
			file_size INTEGER,
			mtime     INTEGER,
			content_hash TEXT,
			extractor_version TEXT,
			chunker_version TEXT,
			updated_at INTEGER NOT NULL
		)`,
		// FTS5 trigram keyword channel (OPT-1): CJK substring search
		// without a word segmenter; external-content so chunks.text stays
		// the single authority. Sync triggers keep it fresh; the boot
		// backfill covers databases indexed before this table existed.
		`CREATE VIRTUAL TABLE IF NOT EXISTS chunks_fts USING fts5(
			text, content='chunks', content_rowid='id', tokenize='trigram'
		)`,
		`CREATE TRIGGER IF NOT EXISTS chunks_fts_ai AFTER INSERT ON chunks BEGIN
			INSERT INTO chunks_fts(rowid, text) VALUES (new.id, new.text);
		END`,
		`CREATE TRIGGER IF NOT EXISTS chunks_fts_ad AFTER DELETE ON chunks BEGIN
			INSERT INTO chunks_fts(chunks_fts, rowid, text) VALUES ('delete', old.id, old.text);
		END`,
		`CREATE TRIGGER IF NOT EXISTS chunks_fts_au AFTER UPDATE ON chunks BEGIN
			INSERT INTO chunks_fts(chunks_fts, rowid, text) VALUES ('delete', old.id, old.text);
			INSERT INTO chunks_fts(rowid, text) VALUES (new.id, new.text);
		END`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			return nil, err
		}
	}
	st := &Store{db: db}
	st.backfillFTS()
	return st, nil
}

// backfillFTS fills the trigram index for chunks written before it
// existed (databases indexed by older binaries). Counting both sides is
// cheap; a mismatch rebuilds the whole index once.
func (s *Store) backfillFTS() {
	var fts, chunks int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM chunks_fts").Scan(&fts); err != nil {
		return // fts5 unavailable (old sqlite) — keyword falls back to scan
	}
	if err := s.db.QueryRow("SELECT COUNT(*) FROM chunks").Scan(&chunks); err != nil {
		return
	}
	if fts == chunks {
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec("INSERT INTO chunks_fts(chunks_fts) VALUES('delete-all')"); err != nil {
		return
	}
	if _, err := tx.Exec("INSERT INTO chunks_fts(rowid, text) SELECT id, text FROM chunks"); err != nil {
		return
	}
	tx.Commit() //nolint:errcheck
}

// Close releases the database.
func (s *Store) Close() error { return s.db.Close() }

// vecBlob round-trips a float32 vector through little-endian bytes.
func vecBlob(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return b
}

func blobVec(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}

// Chunk is one indexed piece of a file.
type Chunk struct {
	Path  string
	MTime int64
	Pos   int
	Text  string
	Vec   []float32
}

// UpsertPath replaces every chunk of one file in a single transaction.
func (s *Store) UpsertPath(chunks []Chunk) error {
	return s.replacePath(chunks, nil)
}

func (s *Store) replacePath(chunks []Chunk, media *string) error {
	return s.writeIndex(chunks, media, "")
}

func (s *Store) writeIndex(chunks []Chunk, media *string, profile string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if len(chunks) > 0 {
		if _, err := tx.Exec("DELETE FROM chunks WHERE path = ?", chunks[0].Path); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT OR REPLACE INTO file_models(path,model) VALUES(?,?)", chunks[0].Path, s.model); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO file_index_details(path,model_name,file_size,parts,media_profile)
			SELECT path,?,size,?,? FROM files WHERE path=? AND mtime=?`,
			s.modelName, len(chunks), profile, chunks[0].Path, chunks[0].MTime); err != nil {
			return err
		}
		if media != nil {
			if _, err := tx.Exec("INSERT OR REPLACE INTO media_text(path,mtime,text) VALUES(?,?,?)", chunks[0].Path, chunks[0].MTime, *media); err != nil {
				return err
			}
		}
		for _, c := range chunks {
			if _, err := tx.Exec(
				"INSERT INTO chunks(path, mtime, pos, text, vec) VALUES(?,?,?,?,?)",
				c.Path, c.MTime, c.Pos, c.Text, vecBlob(c.Vec),
			); err != nil {
				return err
			}
		}
		// V2 dual-write: the space store receives the same vectors tagged
		// with the write target. The legacy copy stays untouched — old
		// readers (and the fallback path) keep working until a space is
		// verified and activated (V2-1).
		if s.writeSpace != "" {
			for _, c := range chunks {
				if _, err := tx.Exec(`INSERT OR REPLACE INTO chunk_embeddings
					(path,mtime,pos,space_id,dimensions,vector,created_at)
					VALUES(?,?,?,?,?,?,strftime('%s','now'))`,
					c.Path, c.MTime, c.Pos, s.writeSpace, len(c.Vec), vecBlob(c.Vec),
				); err != nil {
					return err
				}
			}
			// first write backfills an unknown (remote-model) dimension
			if _, err := tx.Exec(`UPDATE ai_index_spaces SET dimensions=?
				WHERE space_id=? AND dimensions=0`, len(chunks[0].Vec), s.writeSpace); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// DeletePaths removes chunks for paths that vanished from the tree.
func (s *Store) DeletePaths(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	for _, p := range paths {
		if _, err := tx.Exec("DELETE FROM chunks WHERE path = ?", p); err != nil {
			return err
		}
		// stale vectors in every space: rebuilds re-create what they need
		if _, err := tx.Exec("DELETE FROM chunk_embeddings WHERE path = ?", p); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO file_index_state(path,updated_at)
			VALUES(?,strftime('%s','now'))
			ON CONFLICT(path) DO UPDATE SET updated_at=excluded.updated_at`, p); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// FileRow is one library manifest entry.
type FileRow struct {
	Path  string     `json:"path"`
	Name  string     `json:"name"`
	Kind  string     `json:"kind"` // document | audio | video | image | other
	Size  int64      `json:"size"`
	MTime int64      `json:"mtime"` // unix seconds
	Index *FileIndex `json:"index,omitempty"`
}

// UpsertFiles replaces the manifest rows in one transaction.
func (s *Store) UpsertFiles(rows []FileRow) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	for _, r := range rows {
		// TOS timestamps have second precision. A size change in the same
		// second must invalidate even legacy vectors before updating files.
		var size int64
		err := tx.QueryRow("SELECT size FROM files WHERE path=? AND mtime=?", r.Path, r.MTime).Scan(&size)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if err == nil && size != r.Size {
			for _, table := range []string{"chunks", "chunk_embeddings"} {
				if _, err := tx.Exec("DELETE FROM "+table+" WHERE path=?", r.Path); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(
			`INSERT INTO files(path, name, kind, size, mtime) VALUES(?,?,?,?,?)
			 ON CONFLICT(path) DO UPDATE SET name=excluded.name, kind=excluded.kind,
			   size=excluded.size, mtime=excluded.mtime`,
			r.Path, r.Name, r.Kind, r.Size, r.MTime,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteFilePaths removes manifest rows for files that vanished.
func (s *Store) DeleteFilePaths(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	for _, p := range paths {
		if _, err := tx.Exec("DELETE FROM files WHERE path = ?", p); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// KnownFilePaths returns every path in the manifest.
func (s *Store) KnownFilePaths() (map[string]bool, error) {
	rows, err := s.db.Query("SELECT path FROM files")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out[p] = true
	}
	return out, rows.Err()
}

// A scan may register a file before the first successful embedding, or
// update its mtime before its replacement chunks are committed.
const indexedFile = `EXISTS (SELECT 1 FROM chunks c WHERE c.path=files.path AND c.mtime=files.mtime)`

func libraryFilter(roots []string, kind, q string) (string, []any) {
	var args []any
	var prefixes []string
	for _, root := range roots {
		prefix := strings.TrimRight(filepath.Clean(root), string(filepath.Separator)) + string(filepath.Separator)
		if strings.HasPrefix(root, "/") {
			prefix = filepath.ToSlash(prefix)
		}
		prefixes = append(prefixes, "instr(path, ?) = 1")
		args = append(args, prefix)
	}
	if len(prefixes) == 0 {
		return " WHERE 0", nil
	}
	filter := " WHERE " + indexedFile + " AND (" + strings.Join(prefixes, " OR ") + ")"
	if kind != "" {
		filter += " AND kind=?"
		args = append(args, kind)
	}
	if q != "" {
		filter += " AND instr(lower(name),lower(?))>0"
		args = append(args, q)
	}
	return filter, args
}

func (s *Store) ListFiles(roots []string, kind, q string, limit, offset int) ([]FileRow, error) {
	filter, args := libraryFilter(roots, kind, q)
	sql := "SELECT path, name, kind, size, mtime FROM files" + filter
	sql += " ORDER BY mtime DESC, path LIMIT ? OFFSET ?"
	args = append(args, limit, offset)
	rows, err := s.db.Query(sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FileRow{}
	for rows.Next() {
		var r FileRow
		if err := rows.Scan(&r.Path, &r.Name, &r.Kind, &r.Size, &r.MTime); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	paths := make([]string, len(out))
	for i := range out {
		paths[i] = out[i].Path
	}
	labels, err := s.indexLabels(paths)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Index = labels[out[i].Path]
	}
	return out, nil
}

// countByKind supports both scan statistics and the filtered browser.
func (s *Store) countByKind(filter string, args ...any) (map[string]int, error) {
	rows, err := s.db.Query("SELECT kind, COUNT(*) FROM files"+filter+" GROUP BY kind", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

// CountFiles is the total for the same filter ListFiles uses, so the UI can
// render a pager over big libraries.
func (s *Store) CountFiles(roots []string, kind, q string) (int, error) {
	filter, args := libraryFilter(roots, kind, q)
	sql := "SELECT COUNT(*) FROM files" + filter
	var n int
	err := s.db.QueryRow(sql, args...).Scan(&n)
	return n, err
}

// Count reports the number of indexed chunks.
func (s *Store) Count() (int, error) {
	// route with the reader: space reads count per-space coverage, legacy
	// reads count model-tagged chunks
	if s.readSpace != "" {
		var n int
		err := s.db.QueryRow(
			"SELECT COUNT(DISTINCT path) FROM chunk_embeddings WHERE space_id=?",
			s.readSpace).Scan(&n)
		return n, err
	}
	var n int
	err := s.db.QueryRow("SELECT COUNT(*) FROM chunks JOIN file_models USING(path) WHERE model=?", s.model).Scan(&n)
	return n, err
}

// Hit is one search result.
type Hit struct {
	Index *FileIndex `json:"index,omitempty"`
	Part  int        `json:"part,omitempty"`
	Match string     `json:"match,omitempty"`
	Path  string     `json:"path"`
	Score float64    `json:"score"`
	Text  string     `json:"text"`
	MTime int64      `json:"mtime"`
}

// ErrNoIndex is returned when the index has no chunks yet.
var ErrNoIndex = errors.New("index is empty")

// Search answers a query vector with the top-k cosine matches.
func (s *Store) Search(q []float32, k int) ([]Hit, error) {
	n, err := s.Count()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrNoIndex
	}
	return s.hybrid(context.Background(), q, "", k, nil)
}

func compactPhrase(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPunct(r) || unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}

// hybrid keeps one best passage per file and at most k candidates in memory.
// Exact content matches outrank filenames, then semantic-only candidates.
func (s *Store) hybrid(ctx context.Context, q []float32, query string, k int, roots []string) ([]Hit, error) {
	return s.hybridIn(ctx, q, query, k, roots, "")
}

// rrfK is the reciprocal-rank-fusion constant (V2 §7.2): a file's fused
// score is Σ 1/(rrfK+rank) across channels — rank fusion never mixes
// cosine values across spaces or with bm25 scores directly.
const rrfK = 60

// hybridIn fuses three channels per file: filename substring, keyword
// (exact/normalized substring plus FTS5 trigram matches), and semantic
// cosine over the routed vector source. Channels are ranked independently
// and merged with RRF; labels report the strongest contributing channel.
func (s *Store) hybridIn(ctx context.Context, q []float32, query string, k int, roots []string, kind string) ([]Hit, error) {
	if k <= 0 {
		return nil, nil
	}
	allowed := func(path string) bool {
		if kind != "" && classify(filepath.Ext(path)) != kind {
			return false
		}
		if query == "" {
			return true
		}
		for _, root := range roots {
			rel, err := filepath.Rel(root, path)
			if err == nil && filepath.IsLocal(rel) {
				return true
			}
		}
		return false
	}

	needle := strings.ToLower(strings.TrimSpace(query))
	phrase := compactPhrase(needle)
	normalize := strings.ContainsFunc(phrase, func(r rune) bool { return unicode.Is(unicode.Han, r) }) && len([]rune(phrase)) >= 4

	// per-channel, per-file best hit, ordered best-first
	type channel struct {
		name  string
		order []string
		best  map[string]Hit
	}
	newChannel := func(name string) *channel {
		return &channel{name: name, best: map[string]Hit{}}
	}
	put := func(c *channel, h Hit) {
		if !allowed(h.Path) {
			return
		}
		if prev, ok := c.best[h.Path]; ok {
			if prev.Score >= h.Score {
				return
			}
			c.best[h.Path] = h // improve the best hit, keep one order entry
			return
		}
		c.best[h.Path] = h
		c.order = append(c.order, h.Path)
	}

	// ---- channel: filename ----
	fname := newChannel("filename")
	if needle != "" {
		rows, err := s.db.QueryContext(ctx,
			"SELECT path,name,mtime FROM files WHERE "+indexedFile+
				" AND instr(lower(name),?)>0 ORDER BY mtime DESC LIMIT 200", needle)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var h Hit
			h.Match = "filename"
			h.Score = 1 // rank-based fusion; field value unused for ordering
			if err := rows.Scan(&h.Path, &h.Text, &h.MTime); err != nil {
				rows.Close()
				return nil, err
			}
			put(fname, h)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	// ---- channels: keyword + semantic over the routed vector source ----
	kw := newChannel("keyword")
	sem := newChannel("semantic")
	validE := ""
	validLegacy := ""
	if query != "" {
		validE = " AND NOT EXISTS (SELECT 1 FROM files f WHERE f.path=e.path AND f.mtime<>e.mtime)"
		validLegacy = " WHERE NOT EXISTS (SELECT 1 FROM files f WHERE f.path=chunks.path AND f.mtime<>chunks.mtime)"
	}
	var chunkSQL string
	var args []any
	if s.readSpace != "" {
		chunkSQL = `SELECT e.path,e.mtime,e.pos,c.text,e.vector
			FROM chunk_embeddings e
			JOIN chunks c ON c.path=e.path AND c.mtime=e.mtime AND c.pos=e.pos
			WHERE e.space_id=?` + validE
		args = []any{s.readSpace}
	} else {
		chunkSQL = "SELECT path,mtime,pos,text,CASE WHEN model=? THEN vec END FROM chunks LEFT JOIN file_models USING(path)" + validLegacy
		args = []any{s.model}
	}
	rows, err := s.db.QueryContext(ctx, chunkSQL, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	qn := vecNorm(q)
	for rows.Next() {
		var h Hit
		var blob []byte
		if err := rows.Scan(&h.Path, &h.MTime, &h.Part, &h.Text, &blob); err != nil {
			return nil, err
		}
		h.Part++
		cosine := 0.0
		if len(blob) == 4*len(q) && qn > 0 {
			v := blobVec(blob)
			if vn := vecNorm(v); vn > 0 {
				cosine = dot(q, v) / (qn * vn)
			}
		}
		exact := needle != "" && strings.Contains(strings.ToLower(h.Text), needle)
		if !exact && normalize {
			exact = strings.Contains(compactPhrase(h.Text), phrase)
		}
		h.Score = cosine
		if exact {
			put(kw, h) // keyword channel: substring/normalized hits
		}
		if qn > 0 && len(blob) == 4*len(q) {
			put(sem, h) // semantic channel: everything with a usable vector
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// ---- channel: FTS5 trigram (CJK substring without segmenter) ----
	if needle != "" && len([]rune(needle)) >= 3 {
		match := `"` + strings.ReplaceAll(needle, `"`, `""`) + `"`
		ftsRows, err := s.db.QueryContext(ctx,
			`SELECT c.path, c.mtime, c.pos, c.text FROM chunks_fts f
			 JOIN chunks c ON c.id=f.rowid
			 WHERE chunks_fts MATCH ? ORDER BY bm25(chunks_fts) LIMIT 200`, match)
		if err == nil {
			for ftsRows.Next() {
				var h Hit
				h.Match = "keyword"
				h.Score = 1
				if err := ftsRows.Scan(&h.Path, &h.MTime, &h.Part, &h.Text); err != nil {
					ftsRows.Close()
					return nil, err
				}
				h.Part++
				put(kw, h)
			}
			ftsRows.Close()
			// FTS is an enhancement, not a hard dependency: a failure here
			// (old sqlite, corrupted index) degrades to the scan channels
			_ = ftsRows.Err()
		}
	}

	// ---- RRF fusion ----
	type fused struct {
		hit  Hit
		name string // strongest channel (smallest rank wins ties by order)
	}
	fusedBy := map[string]*fused{}
	channels := []*channel{kw, sem, fname}
	// order holds one entry per file after put()'s dedup; rank by the best
	// score so RRF ranks reflect channel quality rather than scan order
	for _, c := range channels {
		order := c.order
		sort.SliceStable(order, func(i, j int) bool {
			return c.best[order[i]].Score > c.best[order[j]].Score
		})
		c.order = order
	}
	for _, c := range channels {
		for rank, path := range c.order {
			contribution := 1.0 / float64(rrfK+rank+1)
			f, ok := fusedBy[path]
			if !ok {
				h := c.best[path]
				h.Score = contribution
				f = &fused{hit: h, name: c.name}
				fusedBy[path] = f
				continue
			}
			f.hit.Score += contribution
		}
	}
	// label: report the channel with the best (smallest) rank per file;
	// keyword > semantic > filename for equal ranks (search intent first)
	priority := map[string]int{"keyword": 0, "semantic": 1, "filename": 2}
	labels := map[string]string{}
	bestRank := map[string]int{}
	for _, c := range channels {
		for rank, path := range c.order {
			if prev, seen := bestRank[path]; !seen || rank < prev || (rank == prev && priority[c.name] < priority[labels[path]]) {
				bestRank[path] = rank
				labels[path] = c.name
			}
		}
	}
	out := make([]Hit, 0, k)
	for path, f := range fusedBy {
		if !allowed(path) {
			continue
		}
		h := f.hit
		if name, ok := labels[path]; ok {
			h.Match = name
		} else {
			h.Match = f.name
		}
		out = append(out, h)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if len(out) > k {
		out = out[:k]
	}
	return out, rows.Err()
}

func dot(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

func vecNorm(v []float32) float64 {
	var s float64
	for _, f := range v {
		s += float64(f) * float64(f)
	}
	return math.Sqrt(s)
}
