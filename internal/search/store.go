// Package search implements the NAS semantic index: chunk embedded text
// files, store vectors in SQLite, and answer cosine-similarity queries.
// Brute-force cosine over float32 blobs is deliberately simple — at NAS
// personal scale (tens of thousands of chunks) a query stays well under a
// second without any native vector extension.
package search

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"math"

	_ "modernc.org/sqlite" // pure-Go driver (CGO_ENABLED=0 builds)
)

// Store is the SQLite-backed chunk index.
type Store struct {
	db *sql.DB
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
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if len(chunks) > 0 {
		if _, err := tx.Exec("DELETE FROM chunks WHERE path = ?", chunks[0].Path); err != nil {
			return err
		}
		for _, c := range chunks {
			if _, err := tx.Exec(
				"INSERT INTO chunks(path, mtime, pos, text, vec) VALUES(?,?,?,?,?)",
				c.Path, c.MTime, c.Pos, c.Text, vecBlob(c.Vec),
			); err != nil {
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

// ListFiles answers the library browser: kind filter ("", = all), name
// substring, newest first.
func (s *Store) ListFiles(kind, q string, limit, offset int) ([]FileRow, error) {
	sql := "SELECT path, name, kind, size, mtime FROM files WHERE 1=1"
	args := []any{}
	if kind != "" {
		sql += " AND kind = ?"
		args = append(args, kind)
	}
	if q != "" {
		sql += " AND name LIKE ?"
		args = append(args, "%"+q+"%")
	}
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

// CountByKind returns the manifest size per kind.
func (s *Store) CountByKind() (map[string]int, error) {
	rows, err := s.db.Query("SELECT kind, COUNT(*) FROM files GROUP BY kind")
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
func (s *Store) CountFiles(kind, q string) (int, error) {
	sql := "SELECT COUNT(*) FROM files WHERE 1=1"
	args := []any{}
	if kind != "" {
		sql += " AND kind = ?"
		args = append(args, kind)
	}
	if q != "" {
		sql += " AND name LIKE ?"
		args = append(args, "%"+q+"%")
	}
	var n int
	err := s.db.QueryRow(sql, args...).Scan(&n)
	return n, err
}

// KnownMtimes returns path → (mtime, chunk count) for incremental scans.
func (s *Store) KnownMtimes() (map[string]int64, error) {
	rows, err := s.db.Query("SELECT path, mtime, COUNT(*) FROM chunks GROUP BY path")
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
	var n int
	err := s.db.QueryRow("SELECT COUNT(*) FROM chunks").Scan(&n)
	return n, err
}

// Hit is one search result.
type Hit struct {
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
	rows, err := s.db.Query("SELECT path, mtime, text, vec FROM chunks")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type scored struct {
		path, text string
		mtime      int64
		score      float64
	}
	var top []scored
	qn := vecNorm(q)
	for rows.Next() {
		var (
			sc    scored
			mtime int64
			blob  []byte
		)
		if err := rows.Scan(&sc.path, &mtime, &sc.text, &blob); err != nil {
			return nil, err
		}
		v := blobVec(blob)
		if len(v) != len(q) {
			continue // dimension drift after a model change; reindex fixes it
		}
		d := dot(q, v) / (qn * vecNorm(v))
		sc.mtime, sc.score = mtime, float64(d)
		top = append(top, sc)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// partial insertion sort keeps k best
	for i := 1; i < len(top); i++ {
		for j := i; j > 0 && top[j].score > top[j-1].score; j-- {
			top[j], top[j-1] = top[j-1], top[j]
		}
	}
	if len(top) > k {
		top = top[:k]
	}
	out := make([]Hit, 0, len(top))
	for _, t := range top {
		out = append(out, Hit{Path: t.path, Score: t.score, Text: t.text, MTime: t.mtime})
	}
	return out, nil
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
