package media

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver (CGO_ENABLED=0 builds)
)

// ErrNotFound is returned when an asset does not exist.
var ErrNotFound = errors.New("media: asset not found")

// Tag sources (V2 §8.4): model tags and user tags live side by side but
// only user rows are ever replaced by the user; analysis only writes its
// own source_key rows.
const (
	SourceUser  = "user"
	SourceModel = "model"
)

// ModelIDs name the workers' models in annotations.
const (
	ModelMobileNet = "mobilenet_v2"
	ModelOCR       = "rapidocr"
	ModelASR       = "sensevoice"
)

// Store is the SQLite-backed media repository (Migration 003 tables).
type Store struct {
	db *sql.DB
}

// Open connects to the media store (same database file; schema migrated).
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL"} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &Store{db: db}, nil
}

// Close releases the database.
func (s *Store) Close() error { return s.db.Close() }

func assetID(path string) string {
	sum := sha256.Sum256([]byte(path))
	return "as_" + hex.EncodeToString(sum[:8])
}

func now() int64 { return time.Now().Unix() }

// Asset is the unified registry row.
type Asset struct {
	ID        string `json:"asset_id"`
	Path      string `json:"path"`
	MediaType string `json:"media_type"`
	MimeType  string `json:"mime_type,omitempty"`
	Size      int64  `json:"file_size"`
	MTime     int64  `json:"mtime,omitempty"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

// AnnotationRow couples a stored annotation with its identity.
type AnnotationRow struct {
	ID          string          `json:"annotation_id"`
	AssetID     string          `json:"asset_id"`
	Task        string          `json:"task"`
	ModelID     string          `json:"model_id,omitempty"`
	Fingerprint string          `json:"model_fingerprint,omitempty"`
	Result      json.RawMessage `json:"result"`
	Text        string          `json:"text_content,omitempty"`
	CreatedAt   int64           `json:"created_at"`
}

// ModelIdentity carries the model ids and fingerprints the worker used.
// Fingerprints are content hashes of the deployed model files (computed
// once per process by the caller).
type ModelIdentity struct {
	MobileNet   string // id
	MobileNetFP string
	OCR         string
	OCRFC       string
	ASR         string
	ASRFC       string
}

// Record persists one analysis pass: the asset row (upsert), current
// annotations per task (history retained via is_current), and model-side
// tags. Existing user tags are never touched.
func (s *Store) Record(path, kind string, size, mtime int64, res Result, id ModelIdentity) error {
	if len(res.Annotations) == 0 {
		return nil
	}
	now := now()
	aid := assetID(path)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO media_assets
		(asset_id,path,media_type,mime_type,file_size,mtime,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(path) DO UPDATE SET media_type=excluded.media_type,
			file_size=excluded.file_size, mtime=excluded.mtime, updated_at=excluded.updated_at`,
		aid, path, kind, mimeOf(kind), size, mtime, now, now); err != nil {
		return err
	}
	byTask := map[string]Annotation{}
	for _, a := range res.Annotations {
		prev, ok := byTask[a.Task]
		if !ok || (a.Start >= prev.Start) { // keep the latest frame/segment
			byTask[a.Task] = a
		}
	}
	for task, a := range byTask {
		modelID, fp := modelFor(task, id)
		result, _ := json.Marshal(a)
		text := annotationText(a)
		if _, err := tx.Exec(
			"UPDATE media_annotations SET is_current=0 WHERE asset_id=? AND task=? AND is_current=1",
			aid, task); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO media_annotations
			(annotation_id,asset_id,task,model_id,model_fingerprint,preprocessing_version,result_json,text_content,is_current,created_at)
			VALUES(?,?,?,?,?,?,?,?,1,?)`,
			newID("ann"), aid, task, modelID, fp, "v1", string(result), text, now); err != nil {
			return err
		}
	}
	// model tags: one row per label above threshold
	for _, a := range res.Annotations {
		if a.Task != "image_classification" {
			continue
		}
		for _, l := range a.Labels {
			tagID, err := ensureTagTx(tx, l.Label, now)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT OR IGNORE INTO media_asset_tags
				(asset_id,tag_id,source,source_key,confidence,created_at)
				VALUES(?,?,?,?,?,?)`,
				aid, tagID, SourceModel, ModelMobileNet, l.Confidence, now); err != nil {
				return err
			}
		}
		break // one classification record per pass is enough for tags
	}
	return tx.Commit()
}

// SetUserTags replaces the user-source tags of an asset. Tag names are
// matched case-insensitively against normalized_name; unknown tags are
// created on the fly. Model tags are untouched.
func (s *Store) SetUserTags(path string, tags []string) error {
	aid := assetID(path)
	now := now()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM media_assets WHERE asset_id=?", aid).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		// asset row is created by indexing; user tags on unseen files are
		// refused so the tag list cannot drift from real assets
		return ErrNotFound
	}
	if _, err := tx.Exec(`DELETE FROM media_asset_tags WHERE asset_id=? AND source=?`, aid, SourceUser); err != nil {
		return err
	}
	for _, name := range tags {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		tagID, err := ensureTagTx(tx, name, now)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO media_asset_tags
			(asset_id,tag_id,source,source_key,created_at) VALUES(?,?,?,?,?)`,
			aid, tagID, SourceUser, "web", now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Tag is one attached tag with its origin.
type Tag struct {
	TagID      string  `json:"tag_id"`
	Name       string  `json:"name"`
	Source     string  `json:"source"`
	SourceKey  string  `json:"source_key"`
	Confidence float64 `json:"confidence,omitempty"`
}

// Tags lists the tags of an asset, user first.
func (s *Store) Tags(assetID string) ([]Tag, error) {
	rows, err := s.db.Query(`SELECT t.tag_id, t.name, at.source, at.source_key,
		IFNULL(at.confidence,0) FROM media_asset_tags at
		JOIN media_tags t USING(tag_id) WHERE at.asset_id=?
		ORDER BY CASE at.source WHEN 'user' THEN 0 ELSE 1 END, t.name`, assetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Tag
	for rows.Next() {
		var t Tag
		if err := rows.Scan(&t.TagID, &t.Name, &t.Source, &t.SourceKey, &t.Confidence); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListAssets pages the asset registry.
func (s *Store) ListAssets(kind, q string, limit, offset int) ([]Asset, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	where := " WHERE 1=1"
	args := []any{}
	if kind != "" {
		where += " AND media_type=?"
		args = append(args, kind)
	}
	if q != "" {
		where += " AND instr(path,?)>0"
		args = append(args, q)
	}
	var total int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM media_assets"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.Query(`SELECT asset_id,path,media_type,IFNULL(mime_type,''),
		file_size,IFNULL(mtime,0),created_at,updated_at FROM media_assets`+
		where+" ORDER BY updated_at DESC LIMIT ? OFFSET ?", append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []Asset
	for rows.Next() {
		var a Asset
		if err := rows.Scan(&a.ID, &a.Path, &a.MediaType, &a.MimeType, &a.Size,
			&a.MTime, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}

// CurrentAnnotations returns the current annotation of every task.
func (s *Store) CurrentAnnotations(assetID string) ([]AnnotationRow, error) {
	rows, err := s.db.Query(`SELECT annotation_id,asset_id,task,IFNULL(model_id,''),
		IFNULL(model_fingerprint,''),result_json,IFNULL(text_content,''),created_at
		FROM media_annotations WHERE asset_id=? AND is_current=1 ORDER BY task`, assetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AnnotationRow
	for rows.Next() {
		var a AnnotationRow
		var result []byte
		if err := rows.Scan(&a.ID, &a.AssetID, &a.Task, &a.ModelID, &a.Fingerprint,
			&result, &a.Text, &a.CreatedAt); err != nil {
			return nil, err
		}
		a.Result = json.RawMessage(result)
		out = append(out, a)
	}
	return out, rows.Err()
}

// AssetByPath resolves the stable asset id for a path.
func (s *Store) AssetByPath(path string) (*Asset, error) {
	var a Asset
	err := s.db.QueryRow(`SELECT asset_id,path,media_type,IFNULL(mime_type,''),
		file_size,IFNULL(mtime,0),created_at,updated_at FROM media_assets WHERE path=?`,
		path).Scan(&a.ID, &a.Path, &a.MediaType, &a.MimeType, &a.Size, &a.MTime,
		&a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func ensureTagTx(tx *sql.Tx, name string, now int64) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(name))
	var id string
	err := tx.QueryRow("SELECT tag_id FROM media_tags WHERE normalized_name=?", normalized).Scan(&id)
	if err == nil {
		return id, nil
	}
	if err != sql.ErrNoRows {
		return "", err
	}
	id = newID("tag")
	if _, err := tx.Exec(`INSERT INTO media_tags
		(tag_id,name,normalized_name,created_at) VALUES(?,?,?,?)`,
		id, name, normalized, now); err != nil {
		return "", err
	}
	return id, nil
}

func modelFor(task string, id ModelIdentity) (modelID, fingerprint string) {
	switch task {
	case "image_classification":
		return id.MobileNet, id.MobileNetFP
	case "ocr":
		return id.OCR, id.OCRFC
	case "asr":
		return id.ASR, id.ASRFC
	}
	return "", ""
}

func annotationText(a Annotation) string {
	if a.Text != "" {
		return a.Text
	}
	var b strings.Builder
	for i, l := range a.Labels {
		if i > 0 {
			b.WriteString("、")
		}
		b.WriteString(l.Label)
	}
	return b.String()
}

func mimeOf(kind string) string {
	switch kind {
	case "image":
		return "image/*"
	case "audio":
		return "audio/*"
	case "video":
		return "video/*"
	}
	return ""
}

func newID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}

// Fingerprints hashes the deployed model files once (identity for
// annotations; V2 §6.4 requires model provenance on every result).
func Fingerprints() ModelIdentity {
	id := ModelIdentity{MobileNet: ModelMobileNet, OCR: ModelOCR, ASR: ModelASR}
	id.MobileNetFP = fileFP("mobilenet.onnx")
	id.ASRFC = fileFP("model.int8.onnx", "tokens.txt")
	// active OCR generation: v6 small if present, else v4 under runtime/
	const v4 = "runtime/rapidocr_onnxruntime/models/"
	if fileExists("ocr/rec.onnx") {
		id.OCRFC = fileFP("ocr/det.onnx", "ocr/rec.onnx", "ocr/keys.txt")
	} else {
		id.OCRFC = fileFP(v4+"ch_PP-OCRv4_det_infer.onnx", v4+"ch_PP-OCRv4_rec_infer.onnx")
	}
	return id
}

func fileExists(name string) bool {
	_, err := os.Stat(filepath.Join(workerRoot(), name))
	return err == nil
}

func fileFP(names ...string) string {
	h := sha256.New()
	for _, n := range names {
		f, err := os.Open(filepath.Join(workerRoot(), n))
		if err != nil {
			return "unverified" // missing file: identity unknown, still honest
		}
		if _, err := io.Copy(h, f); err != nil {
			f.Close()
			return "unverified"
		}
		f.Close()
	}
	return hex.EncodeToString(h.Sum(nil))
}

func workerRoot() string { return filepath.Dir(WorkerPath) }

// AssetByID resolves an asset by its stable id.
func (s *Store) AssetByID(id string) (*Asset, error) {
	var a Asset
	err := s.db.QueryRow(`SELECT asset_id,path,media_type,IFNULL(mime_type,''),
		file_size,IFNULL(mtime,0),created_at,updated_at FROM media_assets WHERE asset_id=?`,
		id).Scan(&a.ID, &a.Path, &a.MediaType, &a.MimeType, &a.Size, &a.MTime,
		&a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}
