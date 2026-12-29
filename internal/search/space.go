// Space repository for Search V2 (V2 M05 / architecture-v2.md §6):
// index spaces keyed by model fingerprint, one active binding per
// capability, per-space vectors in chunk_embeddings. Invariants
// (review §2.3): V2-1 additive migration + verification gates before
// switching, V2-2 fingerprints exclude endpoint/device and vectors from
// different spaces are never cosine-mixed, legacy_unverified is
// read-only.
package search

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ericbyz/pagent/internal/model"
)

// Space statuses. building = reindex filling it (not served); active =
// bound and served; legacy = copied/verified pre-V2 vectors (served);
// legacy_unverified = pre-V2 vectors whose model could not be confirmed
// (never bound, read-only reference); error = build failed.
const (
	SpaceBuilding         = "building"
	SpaceActive           = "active"
	SpaceLegacy           = "legacy"
	SpaceLegacyUnverified = "legacy_unverified"
	SpaceError            = "error"
)

// CapabilityDocument is the only space capability in phase 4a.
const CapabilityDocument = "document_embedding"

// ErrSpaceActive guards deleting the bound space.
var ErrSpaceActive = errors.New("space: cannot delete the active space")

// ErrGate means an activate/verify precondition failed.
type GateError struct{ Msg string }

func (e *GateError) Error() string { return "space: " + e.Msg }

// Space is one row of ai_index_spaces.
type Space struct {
	ID           string `json:"space_id"`
	Type         string `json:"space_type"`
	ModelID      string `json:"model_id"`
	Fingerprint  string `json:"model_fingerprint"`
	Dimensions   int    `json:"dimensions"`
	Status       string `json:"status"`
	Files        int64  `json:"files"`  // distinct paths with vectors
	Chunks       int64  `json:"chunks"` // vector rows
	CreatedAt    int64  `json:"created_at"`
	CompletedAt  int64  `json:"completed_at,omitempty"`
	BoundDefault bool   `json:"bound_default"`
}

// SpaceStore manages ai_index_spaces on the shared database. All methods
// are nil-safe only at the API boundary — internal callers check for nil.
type SpaceStore struct {
	db *sql.DB
}

// OpenSpaces opens the space store on the index database (schema must
// have been migrated). The store keeps its own pooled handle; the indexer
// and the API share one instance.
func OpenSpaces(path string) (*SpaceStore, error) {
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
	return &SpaceStore{db: db}, nil
}

// Close releases the database.
func (ss *SpaceStore) Close() error { return ss.db.Close() }

// LegacySpaceID derives the deterministic space id for a pre-V2
// fingerprint group: the old per-file tag (sha256(baseURL\0model)).
func LegacySpaceID(legacyHash string) string {
	return "legacy:" + legacyHash
}

// EnsureLegacySpace registers a pre-V2 fingerprint group as a space.
// Verified only when the fingerprint's model+endpoint resolves to a
// locally pinned ONNX model whose artifact hash is known (the vectors
// then provably come from that artifact); everything else — including
// remote endpoints whose server-side model cannot be confirmed — is
// legacy_unverified and must never be bound as default (V2-2).
// idempotent; returns the space and whether it is queryable.
func (ss *SpaceStore) EnsureLegacySpace(legacyHash, modelName string, pinned map[string]*model.Manifest) (*Space, bool, error) {
	id := LegacySpaceID(legacyHash)
	status := SpaceLegacyUnverified
	modelID := modelName
	dims := 0
	if ident, pinnedModel := pinned[modelName]; pinnedModel && len(ident.Artifacts) > 0 {
		// local ONNX: the deployed artifact hash pins the geometry, so the
		// historical vectors are provably from this space; dimensions are
		// known from the manifest
		modelID = ident.ModelID
		dims = ident.Dimensions
		status = SpaceLegacy
	} else if strings.HasPrefix(modelName, "http") {
		modelID = "remote:" + modelName
	}
	if _, err := ss.db.Exec(`INSERT OR IGNORE INTO ai_index_spaces
		(space_id,space_type,model_id,model_fingerprint,dimensions,metric,normalization,status,created_at)
		VALUES(?,?,?,?,?,?,?,?,?)`,
		id, CapabilityDocument, modelID, legacyHash, dims, "cosine", "l2", status, time.Now().Unix(),
	); err != nil {
		return nil, false, err
	}
	sp, err := ss.Space(id)
	if err != nil {
		return nil, false, err
	}
	queryable := sp.Status == SpaceLegacy
	return sp, queryable, nil
}

// Space returns one space with live coverage counters.
func (ss *SpaceStore) Space(id string) (*Space, error) {
	row := ss.db.QueryRow(`SELECT s.space_id,s.space_type,s.model_id,s.model_fingerprint,
		s.dimensions,s.status,s.created_at,IFNULL(s.completed_at,0),
		(SELECT COUNT(DISTINCT path) FROM chunk_embeddings WHERE space_id=s.space_id),
		(SELECT COUNT(*) FROM chunk_embeddings WHERE space_id=s.space_id),
		EXISTS(SELECT 1 FROM ai_index_bindings WHERE capability=? AND space_id=s.space_id)
		FROM ai_index_spaces s WHERE s.space_id=?`, CapabilityDocument, id)
	var sp Space
	if err := row.Scan(&sp.ID, &sp.Type, &sp.ModelID, &sp.Fingerprint, &sp.Dimensions,
		&sp.Status, &sp.CreatedAt, &sp.CompletedAt, &sp.Files, &sp.Chunks, &sp.BoundDefault); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("space: %s: %w", id, model.ErrNotFound)
		}
		return nil, err
	}
	return &sp, nil
}

// Spaces lists every space, bound default first.
func (ss *SpaceStore) Spaces() ([]Space, error) {
	rows, err := ss.db.Query(`SELECT s.space_id,s.space_type,s.model_id,s.model_fingerprint,
		s.dimensions,s.status,s.created_at,IFNULL(s.completed_at,0),
		(SELECT COUNT(DISTINCT path) FROM chunk_embeddings WHERE space_id=s.space_id),
		(SELECT COUNT(*) FROM chunk_embeddings WHERE space_id=s.space_id),
		EXISTS(SELECT 1 FROM ai_index_bindings WHERE capability=? AND space_id=s.space_id)
		FROM ai_index_spaces s
		ORDER BY (s.status=?) DESC, s.created_at`, CapabilityDocument, SpaceActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Space
	for rows.Next() {
		var sp Space
		if err := rows.Scan(&sp.ID, &sp.Type, &sp.ModelID, &sp.Fingerprint, &sp.Dimensions,
			&sp.Status, &sp.CreatedAt, &sp.CompletedAt, &sp.Files, &sp.Chunks, &sp.BoundDefault); err != nil {
			return nil, err
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

// CreateSpace registers a building space for the given manifest identity.
func (ss *SpaceStore) CreateSpace(m *model.Manifest) (*Space, error) {
	fp := model.FingerprintFromManifest(m)
	dims := m.Dimensions
	if dims == 0 {
		// remote models: dimensions unknown until the first embed lands;
		// rows self-describe and the first write backfills the column
		dims = 0
	}
	now := time.Now().Unix()
	id := "sp_" + fp[:16]
	if _, err := ss.db.Exec(`INSERT OR IGNORE INTO ai_index_spaces
		(space_id,space_type,model_id,model_fingerprint,dimensions,metric,normalization,preprocessing_version,status,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		id, CapabilityDocument, m.ModelID, fp, dims, "cosine", m.Normalization, "v1", SpaceBuilding, now); err != nil {
		return nil, err
	}
	// a failed build is retryable in place
	if _, err := ss.db.Exec(`UPDATE ai_index_spaces SET status=?
		WHERE space_id=? AND status=?`, SpaceBuilding, id, SpaceError); err != nil {
		return nil, err
	}
	return ss.Space(id)
}

// BindDefault flips the default binding atomically (V2-1: the switch is a
// single transaction; rollback = flip back).
func (ss *SpaceStore) BindDefault(spaceID string) error {
	now := time.Now().Unix()
	tx, err := ss.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO ai_index_bindings(capability,space_id,updated_at)
		VALUES(?,?,?)
		ON CONFLICT(capability) DO UPDATE SET space_id=excluded.space_id, updated_at=excluded.updated_at`,
		CapabilityDocument, spaceID, now); err != nil {
		return err
	}
	return tx.Commit()
}

// BoundSpace returns the currently served space, if any.
func (ss *SpaceStore) BoundSpace() (*Space, error) {
	var id string
	err := ss.db.QueryRow(
		"SELECT space_id FROM ai_index_bindings WHERE capability=?", CapabilityDocument).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ss.Space(id)
}

// VerifyCoverage is the activate gate: every legacy chunk must have a
// vector row in the target space (row-count parity), and the space must
// actually hold vectors. Sampling/byte comparison happens on top by the
// caller when spaces and legacy vectors share a model.
func (ss *SpaceStore) VerifyCoverage(id string) error {
	sp, err := ss.Space(id)
	if err != nil {
		return err
	}
	if sp.Chunks == 0 {
		return &GateError{Msg: "空间还没有任何向量，先执行构建"}
	}
	var missing int
	if err := ss.db.QueryRow(`SELECT COUNT(DISTINCT c.path) FROM chunks c
		WHERE NOT EXISTS (SELECT 1 FROM chunk_embeddings e
			WHERE e.space_id=? AND e.path=c.path AND e.mtime=c.mtime AND e.pos=c.pos)`, id).Scan(&missing); err != nil {
		return err
	}
	if missing > 0 {
		return &GateError{fmt.Sprintf("构建未完成：%d 个文件缺少向量（先完成构建再激活）", missing)}
	}
	return nil
}

// MarkSpaceDone flips a building space to active-candidate after a build.
func (ss *SpaceStore) MarkSpaceDone(id string) error {
	_, err := ss.db.Exec(`UPDATE ai_index_spaces SET status=?, completed_at=?
		WHERE space_id=? AND status=?`, SpaceActive, time.Now().Unix(), id, SpaceBuilding)
	return err
}

// MarkSpaceError records a failed build.
func (ss *SpaceStore) MarkSpaceError(id, msg string) error {
	_, err := ss.db.Exec(`UPDATE ai_index_spaces SET status=? WHERE space_id=? AND status=?`,
		SpaceError, id, SpaceBuilding)
	_ = msg
	return err
}

// DeleteSpace removes a non-active space and its vectors. The active
// space and legacy_unverified history (read-only reference) are refused.
func (ss *SpaceStore) DeleteSpace(id string) error {
	sp, err := ss.Space(id)
	if err != nil {
		return err
	}
	if sp.BoundDefault {
		return ErrSpaceActive
	}
	if sp.Status == SpaceLegacyUnverified {
		return &GateError{Msg: "legacy_unverified 空间只读保留，不可删除"}
	}
	tx, err := ss.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM chunk_embeddings WHERE space_id=?", id); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM ai_index_spaces WHERE space_id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}

// RegisterLegacySpaces maps every pre-V2 fingerprint group in file_models
// to a space row (idempotent, boot-time). Hashes matching the current
// embedding config resolve to its model name; anything else is registered
// unverified. When no default binding exists yet, a verified legacy space
// is bound so current behavior is unchanged (legacy scan path).
func (ss *SpaceStore) RegisterLegacySpaces(currentLegacyHash, currentModel string, pinned map[string]*model.Manifest) error {
	rows, err := ss.db.Query("SELECT DISTINCT model FROM file_models")
	if err != nil {
		return err
	}
	hashes := []string{}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return err
		}
		hashes = append(hashes, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var verified *Space
	for _, h := range hashes {
		name := ""
		if h == currentLegacyHash {
			name = currentModel
		}
		sp, _, err := ss.EnsureLegacySpace(h, name, pinned)
		if err != nil {
			return err
		}
		if sp.Status == SpaceLegacy && verified == nil {
			verified = sp
		}
	}
	if verified != nil {
		if bound, _ := ss.BoundSpace(); bound == nil {
			if err := ss.BindDefault(verified.ID); err != nil {
				return err
			}
		}
	}
	return nil
}
