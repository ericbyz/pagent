// Package db owns schema migrations for the pagent SQLite database
// (search.db). Migrations are additive: legacy tables are never dropped or
// rewritten, and each migration runs in its own transaction so a failure
// leaves the previous state intact. See docs/architecture-v2.md §8 and
// docs/migration-plan.md.
package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver (CGO_ENABLED=0 builds)
)

// Migration is one versioned, forward-only schema change. Statements run
// inside a single transaction; version + checksum are recorded in
// schema_migrations.
type Migration struct {
	Version    int
	Name       string
	Statements []string
}

// migrations lists every schema change in apply order. Never edit a
// released migration: append a new one instead (checksum verification
// fails loudly if applied content changes).
var migrations = []Migration{
	{
		Version: 1,
		Name:    "model-registry",
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS ai_models (
				model_id     TEXT PRIMARY KEY,
				display_name TEXT NOT NULL,
				family       TEXT NOT NULL,
				provider     TEXT NOT NULL,
				backend      TEXT NOT NULL,
				revision     TEXT,
				manifest_json TEXT NOT NULL,
				enabled      INTEGER NOT NULL DEFAULT 1,
				created_at   INTEGER NOT NULL,
				updated_at   INTEGER NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS ai_model_artifacts (
				artifact_id  TEXT PRIMARY KEY,
				model_id     TEXT NOT NULL,
				artifact_hash TEXT NOT NULL,
				format       TEXT NOT NULL,
				quantization TEXT,
				install_path TEXT NOT NULL,
				size_bytes   INTEGER,
				status       TEXT NOT NULL,
				created_at   INTEGER NOT NULL,
				FOREIGN KEY(model_id) REFERENCES ai_models(model_id),
				UNIQUE(model_id, artifact_hash)
			)`,
			`CREATE TABLE IF NOT EXISTS ai_model_bindings (
				capability  TEXT NOT NULL,
				model_id    TEXT NOT NULL,
				is_default  INTEGER NOT NULL DEFAULT 0,
				config_json TEXT,
				created_at  INTEGER NOT NULL,
				updated_at  INTEGER NOT NULL,
				PRIMARY KEY(capability, model_id),
				FOREIGN KEY(model_id) REFERENCES ai_models(model_id)
			)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_ai_model_binding_default
				ON ai_model_bindings(capability) WHERE is_default = 1`,
		},
	},
	{
		Version: 2,
		Name:    "job-scheduler",
		// V2 §8.3. Deviation from the spec: the partial UNIQUE index on
		// idempotency_key is deliberately omitted — user-initiated reindex
		// of the same selection must be re-runnable after completion.
		// Duplicate protection is an active-job check in the jobs Store
		// (CreateJob), which is the semantics the spec actually wants.
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS ai_jobs (
				job_id         TEXT PRIMARY KEY,
				job_type       TEXT NOT NULL,
				priority       INTEGER NOT NULL DEFAULT 1,
				status         TEXT NOT NULL,
				idempotency_key TEXT,
				payload_json   TEXT NOT NULL,
				progress_total INTEGER NOT NULL DEFAULT 0,
				progress_done  INTEGER NOT NULL DEFAULT 0,
				attempts       INTEGER NOT NULL DEFAULT 0,
				max_attempts   INTEGER NOT NULL DEFAULT 3,
				cancel_requested INTEGER NOT NULL DEFAULT 0,
				error_message  TEXT,
				worker_id      TEXT,
				lease_until    INTEGER,
				created_at     INTEGER NOT NULL,
				updated_at     INTEGER NOT NULL,
				started_at     INTEGER,
				completed_at   INTEGER
			)`,
			`CREATE INDEX IF NOT EXISTS idx_ai_jobs_status_priority
				ON ai_jobs(status, priority, created_at)`,
			`CREATE TABLE IF NOT EXISTS ai_job_items (
				item_id     TEXT PRIMARY KEY,
				job_id      TEXT NOT NULL,
				item_key    TEXT NOT NULL,
				source_path TEXT,
				asset_id    TEXT,
				stage       TEXT NOT NULL DEFAULT '',
				status      TEXT NOT NULL,
				attempts    INTEGER NOT NULL DEFAULT 0,
				checkpoint_json TEXT,
				worker_id   TEXT,
				lease_until INTEGER,
				error_message TEXT,
				created_at  INTEGER NOT NULL,
				updated_at  INTEGER NOT NULL,
				FOREIGN KEY(job_id) REFERENCES ai_jobs(job_id) ON DELETE CASCADE,
				UNIQUE(job_id, item_key)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_ai_job_items_status
				ON ai_job_items(status, lease_until)`,
			`CREATE TABLE IF NOT EXISTS ai_job_events (
				event_id   TEXT PRIMARY KEY,
				job_id     TEXT NOT NULL,
				item_id    TEXT,
				event_type TEXT NOT NULL,
				message    TEXT,
				details_json TEXT,
				created_at INTEGER NOT NULL,
				FOREIGN KEY(job_id) REFERENCES ai_jobs(job_id) ON DELETE CASCADE
			)`,
		},
	},
	{
		Version: 3,
		Name:    "media-manager",
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS media_assets (
				asset_id   TEXT PRIMARY KEY,
				path       TEXT NOT NULL UNIQUE,
				media_type TEXT NOT NULL,
				mime_type  TEXT,
				file_size  INTEGER NOT NULL DEFAULT 0,
				mtime      INTEGER,
				content_hash TEXT,
				width      INTEGER,
				height     INTEGER,
				duration   REAL,
				metadata_json TEXT,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_media_assets_type ON media_assets(media_type)`,
			`CREATE INDEX IF NOT EXISTS idx_media_assets_hash ON media_assets(content_hash)`,
			`CREATE TABLE IF NOT EXISTS media_annotations (
				annotation_id TEXT PRIMARY KEY,
				asset_id   TEXT NOT NULL,
				task       TEXT NOT NULL,
				model_id   TEXT,
				model_fingerprint TEXT,
				preprocessing_version TEXT,
				result_json TEXT NOT NULL,
				text_content TEXT,
				is_current INTEGER NOT NULL DEFAULT 1,
				created_at INTEGER NOT NULL,
				FOREIGN KEY(asset_id) REFERENCES media_assets(asset_id) ON DELETE CASCADE
			)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_media_annotations_current
				ON media_annotations(asset_id, task) WHERE is_current = 1`,
			`CREATE TABLE IF NOT EXISTS media_tags (
				tag_id   TEXT PRIMARY KEY,
				name     TEXT NOT NULL,
				normalized_name TEXT NOT NULL,
				parent_id TEXT,
				category TEXT,
				created_at INTEGER NOT NULL,
				FOREIGN KEY(parent_id) REFERENCES media_tags(tag_id)
			)`,
			`CREATE TABLE IF NOT EXISTS media_asset_tags (
				asset_id  TEXT NOT NULL,
				tag_id    TEXT NOT NULL,
				source    TEXT NOT NULL,
				source_key TEXT NOT NULL,
				confidence REAL,
				created_at INTEGER NOT NULL,
				PRIMARY KEY(asset_id, tag_id, source, source_key),
				FOREIGN KEY(asset_id) REFERENCES media_assets(asset_id) ON DELETE CASCADE,
				FOREIGN KEY(tag_id) REFERENCES media_tags(tag_id)
			)`,
			`CREATE TABLE IF NOT EXISTS media_embeddings (
				asset_id  TEXT NOT NULL,
				space_id  TEXT NOT NULL,
				dimensions INTEGER NOT NULL,
				vector    BLOB NOT NULL,
				created_at INTEGER NOT NULL,
				PRIMARY KEY(asset_id, space_id),
				FOREIGN KEY(asset_id) REFERENCES media_assets(asset_id) ON DELETE CASCADE
			)`,
		},
	},
	{
		Version: 4,
		Name:    "index-spaces",
		// V2 §8.5: multi-space vector store. Legacy tables (chunks /
		// file_models) stay untouched; chunk_embeddings becomes the
		// canonical per-space store, file_index_state tracks processing.
		Statements: []string{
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
			`CREATE INDEX IF NOT EXISTS idx_chunk_embeddings_space
				ON chunk_embeddings(space_id)`,
			`CREATE TABLE IF NOT EXISTS file_index_state (
				path      TEXT PRIMARY KEY,
				file_size INTEGER,
				mtime     INTEGER,
				content_hash TEXT,
				extractor_version TEXT,
				chunker_version TEXT,
				updated_at INTEGER NOT NULL
			)`,
		},
	},
	{
		Version: 5,
		Name:    "fts-keyword",
		// FTS5 trigram keyword channel (OPT-1). The migration bootstraps
		// the index for databases written by older binaries (runs exactly
		// once per database); store.Open mirrors the DDL and the runtime
		// backfill covers drift afterwards.
		Statements: []string{
			// fresh databases run migrations before the first store.Open,
			// so the external-content source table must exist here (the
			// shape mirrors store.Open; IF NOT EXISTS keeps device DBs
			// untouched)
			`CREATE TABLE IF NOT EXISTS chunks (
				id     INTEGER PRIMARY KEY,
				path   TEXT NOT NULL,
				mtime  INTEGER NOT NULL,
				pos    INTEGER NOT NULL,
				text   TEXT NOT NULL,
				vec    BLOB NOT NULL
			)`,
			"CREATE INDEX IF NOT EXISTS idx_chunks_path ON chunks(path)",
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
			"INSERT INTO chunks_fts(rowid, text) SELECT id, text FROM chunks",
		},
	},
}

func checksum(sqls []string) string {
	h := sha256.New()
	for _, s := range sqls {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Migrate brings the database at path up to the latest schema. Safe to run
// on every boot: applied migrations are skipped after verifying their
// checksum, and fresh tables use IF NOT EXISTS so a database created by an
// older binary (no schema_migrations yet) upgrades in place.
func Migrate(path string) error {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		return err
	}
	// journal_mode is persistent; setting it on every boot keeps a database
	// that predates WAL (or was created read-only once) consistent.
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		name       TEXT NOT NULL,
		applied_at INTEGER NOT NULL,
		checksum   TEXT NOT NULL
	)`); err != nil {
		return err
	}
	for _, m := range migrations {
		sum := checksum(m.Statements)
		var got string
		err := db.QueryRow(
			"SELECT checksum FROM schema_migrations WHERE version=?", m.Version,
		).Scan(&got)
		switch {
		case err == nil:
			if got != sum {
				return fmt.Errorf("db: migration %d (%s) changed since it was applied",
					m.Version, m.Name)
			}
			continue
		case err != sql.ErrNoRows:
			return fmt.Errorf("db: check migration %d: %w", m.Version, err)
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		for _, stmt := range m.Statements {
			if _, err := tx.Exec(stmt); err != nil {
				tx.Rollback()
				return fmt.Errorf("db: migration %d (%s): %w", m.Version, m.Name, err)
			}
		}
		if _, err := tx.Exec(
			"INSERT INTO schema_migrations(version,name,applied_at,checksum) VALUES(?,?,?,?)",
			m.Version, m.Name, time.Now().Unix(), sum,
		); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}
