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
	db    *sql.DB
	model string // legacy per-file tag: hex(sha256(baseURL + 0x00 + model))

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
	} {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &Store{db: db}, nil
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
	Path  string `json:"path"`
	Name  string `json:"name"`
	Kind  string `json:"kind"` // document | audio | video | image | other
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"` // unix seconds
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
	return out, rows.Err()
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

// KnownMtimes returns path → (mtime, chunk count) for incremental scans.
func (s *Store) KnownMtimes(media bool) (map[string]int64, error) {
	query := "SELECT path, mtime, COUNT(*) FROM chunks JOIN file_models USING(path) WHERE model=?"
	if media {
		query += ` AND NOT EXISTS (SELECT 1 FROM files f WHERE f.path=chunks.path AND f.kind IN ('audio','image','video')
   AND NOT EXISTS (SELECT 1 FROM media_text m WHERE m.path=f.path AND m.mtime=chunks.mtime))`
	}
	rows, err := s.db.Query(query+" GROUP BY path", s.model)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var p string
		var mt int64
		var n int
		if err := rows.Scan(&p, &mt, &n); err != nil {
			return nil, err
		}
		out[p] = mt
	}
	return out, rows.Err()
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
	Part  int     `json:"part,omitempty"`
	Match string  `json:"match,omitempty"`
	Path  string  `json:"path"`
	Score float64 `json:"score"`
	Text  string  `json:"text"`
	MTime int64   `json:"mtime"`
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
	var top []Hit
	add := func(h Hit) {
		if len(top) == k && h.Score <= top[k-1].Score {
			return
		}
		if !allowed(h.Path) {
			return
		}
		for i, v := range top {
			if v.Path == h.Path {
				if v.Score >= h.Score {
					return
				}
				top = append(top[:i], top[i+1:]...)
				break
			}
		}
		i := sort.Search(len(top), func(i int) bool { return top[i].Score < h.Score })
		top = append(top, Hit{})
		copy(top[i+1:], top[i:])
		top[i] = h
		if len(top) > k {
			top = top[:k]
		}
	}
	needle := strings.ToLower(strings.TrimSpace(query))
	phrase := compactPhrase(needle)
	normalize := strings.ContainsFunc(phrase, func(r rune) bool { return unicode.Is(unicode.Han, r) }) && len([]rune(phrase)) >= 4
	if needle != "" {
		rows, err := s.db.QueryContext(ctx, "SELECT path,name,mtime FROM files WHERE "+indexedFile+" AND instr(lower(name),?)>0 ORDER BY mtime DESC", needle)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			h := Hit{Match: "filename", Score: 0.9}
			if err := rows.Scan(&h.Path, &h.Text, &h.MTime); err != nil {
				rows.Close()
				return nil, err
			}
			add(h)
			if len(top) == k {
				break
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	// Vector source routing (V2-2: spaces never mix). readSpace is set
	// only for NEW (chunk_embeddings-backed) spaces; legacy spaces keep
	// the chunks+file_models scan with the per-file model tag filter.
	// Both sources yield (path, mtime, pos, text, vector-or-NULL); the
	// scoring/fusion below is source-agnostic.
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
		exact := needle != "" && strings.Contains(strings.ToLower(h.Text), needle)
		if !exact && normalize {
			exact = strings.Contains(compactPhrase(h.Text), phrase)
		}
		if len(blob) == 4*len(q) && qn > 0 {
			v := blobVec(blob)
			if vn := vecNorm(v); vn > 0 {
				h.Score = dot(q, v) / (qn * vn)
			}
		}
		if exact {
			h.Score = 0.95 + 0.05*max(0, h.Score)
			h.Match = "keyword"
		} else {
			if qn == 0 || len(blob) != 4*len(q) {
				continue
			}
			h.Match = "semantic"
			if needle != "" {
				h.Score *= 0.89
			}
		}
		add(h)
	}
	return top, rows.Err()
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
