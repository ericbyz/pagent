package model

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver (CGO_ENABLED=0 builds)
)

// ErrNotFound is returned when a model or binding does not exist.
var ErrNotFound = errors.New("model: not found")

// Registry is the SQLite-backed model registry (ai_models / artifacts /
// bindings). It owns its connection pool and is safe for concurrent use;
// the database must have been migrated (db.Migrate) before opening.
type Registry struct {
	db *sql.DB
}

// Open connects to the registry database.
func Open(path string) (*Registry, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer is enough; SQLite serializes anyway
	for _, pragma := range []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=WAL"} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &Registry{db: db}, nil
}

// Close releases the database.
func (r *Registry) Close() error { return r.db.Close() }

// Entry couples a manifest with its persisted state.
type Entry struct {
	Manifest   *Manifest
	Enabled    bool
	DefaultFor []string // capabilities this model is the default for
	CreatedAt  int64
	UpdatedAt  int64
}

// SpaceStatus reports whether vectors produced by this model may be mixed
// into a queryable space. Remote models are only as trustworthy as their
// server-side version check.
func (e *Entry) SpaceStatus() string {
	if e.Manifest == nil {
		return "unknown"
	}
	if len(e.Manifest.Artifacts) > 0 {
		return "verified" // artifact hash pins the geometry
	}
	if e.Manifest.Verified {
		return "verified"
	}
	return "unverified"
}

// PutModel upserts a model and its artifacts in one transaction.
func (r *Registry) PutModel(m *Manifest, enabled bool) error {
	if err := m.Validate(); err != nil {
		return err
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO ai_models
		(model_id,display_name,family,provider,backend,revision,manifest_json,enabled,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(model_id) DO UPDATE SET
			display_name=excluded.display_name, family=excluded.family,
			provider=excluded.provider, backend=excluded.backend,
			revision=excluded.revision, manifest_json=excluded.manifest_json,
			enabled=excluded.enabled, updated_at=excluded.updated_at`,
		m.ModelID, m.DisplayName, m.Family, m.Provider, m.Backend, m.Revision,
		data, boolInt(enabled), now, now)
	if err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM ai_model_artifacts WHERE model_id=?", m.ModelID); err != nil {
		return err
	}
	for _, a := range m.Artifacts {
		id := m.ModelID + "/" + a.Format
		if a.Quantization != "" {
			id += "/" + a.Quantization
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO ai_model_artifacts
			(artifact_id,model_id,artifact_hash,format,quantization,install_path,size_bytes,status,created_at)
			VALUES(?,?,?,?,?,?,?,?,?)`,
			id, m.ModelID, strings.ToLower(a.SHA256), a.Format, a.Quantization,
			a.InstallPath, a.SizeBytes, "registered", now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PutArtifact records an installed artifact file (e.g. after a verified
// download). status is a free-form fact ("registered", "installed").
func (r *Registry) PutArtifact(modelID string, a Artifact, status string) error {
	now := time.Now().Unix()
	_, err := r.db.Exec(`INSERT INTO ai_model_artifacts
		(artifact_id,model_id,artifact_hash,format,quantization,install_path,size_bytes,status,created_at)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(model_id, artifact_hash) DO UPDATE SET
			install_path=excluded.install_path, size_bytes=excluded.size_bytes,
			status=excluded.status`,
		modelID+"/"+a.Format, modelID, strings.ToLower(a.SHA256), a.Format,
		a.Quantization, a.InstallPath, a.SizeBytes, status, now)
	return err
}

// SetBinding links a capability to a model. When def is true the previous
// default for that capability is demoted atomically.
func (r *Registry) SetBinding(capability, modelID string, def bool) error {
	now := time.Now().Unix()
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM ai_models WHERE model_id=?", modelID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("model: %s: %w", modelID, ErrNotFound)
	}
	if _, err := tx.Exec(`INSERT INTO ai_model_bindings
		(capability,model_id,is_default,created_at,updated_at) VALUES(?,?,0,?,?)
		ON CONFLICT(capability,model_id) DO UPDATE SET updated_at=excluded.updated_at`,
		capability, modelID, now, now); err != nil {
		return err
	}
	if def {
		if _, err := tx.Exec(
			"UPDATE ai_model_bindings SET is_default=0 WHERE capability=? AND is_default=1",
			capability); err != nil {
			return err
		}
		if _, err := tx.Exec(
			"UPDATE ai_model_bindings SET is_default=1, updated_at=? WHERE capability=? AND model_id=?",
			now, capability, modelID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DefaultModel returns the default model for a capability.
func (r *Registry) DefaultModel(capability string) (string, error) {
	var id string
	err := r.db.QueryRow(
		"SELECT model_id FROM ai_model_bindings WHERE capability=? AND is_default=1",
		capability).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("model: capability %s: %w", capability, ErrNotFound)
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

// ListModels returns every registered model, ordered by id.
func (r *Registry) ListModels() ([]Entry, error) {
	rows, err := r.db.Query(`SELECT model_id, manifest_json, enabled, created_at, updated_at
		FROM ai_models ORDER BY model_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[string]*Entry{}
	var order []string
	for rows.Next() {
		var id, data string
		var e Entry
		var enabled int
		if err := rows.Scan(&id, &data, &enabled, &e.CreatedAt, &e.UpdatedAt); err != nil {
			return nil, err
		}
		m, err := Parse([]byte(data))
		if err != nil {
			return nil, fmt.Errorf("model %s: %w", id, err)
		}
		e.Manifest = m
		e.Enabled = enabled != 0
		byID[id] = &e
		order = append(order, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := r.attachDefaults(byID); err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	return out, nil
}

// Model returns one registered model.
func (r *Registry) Model(id string) (*Entry, error) {
	var data string
	var e Entry
	var enabled int
	err := r.db.QueryRow(
		"SELECT manifest_json, enabled, created_at, updated_at FROM ai_models WHERE model_id=?",
		id).Scan(&data, &enabled, &e.CreatedAt, &e.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("model: %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	m, err := Parse([]byte(data))
	if err != nil {
		return nil, fmt.Errorf("model %s: %w", id, err)
	}
	e.Manifest = m
	e.Enabled = enabled != 0
	if err := r.attachDefaults(map[string]*Entry{id: &e}); err != nil {
		return nil, err
	}
	return &e, nil
}

// Capability summarizes one bound capability for the API surface.
type Capability struct {
	Name        string
	DefaultID   string
	Fingerprint string
	SpaceStatus string
}

// Capabilities lists every binding row grouped by capability.
func (r *Registry) Capabilities() ([]Capability, error) {
	rows, err := r.db.Query(`SELECT capability, model_id, is_default FROM ai_model_bindings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byCap := map[string]*Capability{}
	var order []string
	for rows.Next() {
		var cap, id string
		var def int
		if err := rows.Scan(&cap, &id, &def); err != nil {
			return nil, err
		}
		c, ok := byCap[cap]
		if !ok {
			c = &Capability{Name: cap}
			byCap[cap] = c
			order = append(order, cap)
		}
		if def == 1 {
			c.DefaultID = id
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, c := range byCap {
		if c.DefaultID == "" {
			continue
		}
		e, err := r.Model(c.DefaultID)
		if err != nil {
			continue // binding to a since-removed model must not break listing
		}
		c.Fingerprint = FingerprintFromManifest(e.Manifest)
		c.SpaceStatus = e.SpaceStatus()
	}
	out := make([]Capability, 0, len(order))
	for _, cap := range order {
		out = append(out, *byCap[cap])
	}
	return out, nil
}

func (r *Registry) attachDefaults(byID map[string]*Entry) error {
	rows, err := r.db.Query(
		"SELECT capability, model_id FROM ai_model_bindings WHERE is_default=1")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cap, id string
		if err := rows.Scan(&cap, &id); err != nil {
			return err
		}
		if e, ok := byID[id]; ok {
			e.DefaultFor = append(e.DefaultFor, cap)
		}
	}
	return rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
