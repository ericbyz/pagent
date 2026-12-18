package db

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// tempDBPath returns a temp database path. Cleanup tolerates the short
// window in which Windows keeps a closed SQLite handle mapped.
func tempDBPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pagent-db-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 10; i++ {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return filepath.Join(dir, "search.db")
}

func TestMigrateAppliesOnceAndIsIdempotent(t *testing.T) {
	path := tempDBPath(t)
	if err := Migrate(path); err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	// second run must be a no-op (checksums still verified)
	if err := Migrate(path); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	db.SetMaxIdleConns(0)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != len(migrations) {
		t.Fatalf("recorded %d migrations, want %d", n, len(migrations))
	}
	for _, table := range []string{"ai_models", "ai_model_artifacts", "ai_model_bindings"} {
		if _, err := db.Query("SELECT * FROM " + table + " WHERE 0"); err != nil {
			t.Fatalf("table %s missing: %v", table, err)
		}
	}
}

func TestMigrateRejectsEditedHistory(t *testing.T) {
	path := tempDBPath(t)
	if err := Migrate(path); err != nil {
		t.Fatal(err)
	}
	saved := migrations[0].Statements
	migrations[0].Statements = append(saved, "CREATE TABLE tampered(x)")
	defer func() { migrations[0].Statements = saved }()
	if err := Migrate(path); err == nil {
		t.Fatal("migrate succeeded with edited migration, want checksum error")
	}
}

func TestMigrateUpgradesLegacyDatabase(t *testing.T) {
	// a database created by the pre-V2 binary: legacy tables, no migrations
	path := tempDBPath(t)
	old, err := sql.Open("sqlite", path)
	old.SetMaxIdleConns(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`CREATE TABLE chunks (
		id INTEGER PRIMARY KEY, path TEXT NOT NULL, mtime INTEGER NOT NULL,
		pos INTEGER NOT NULL, text TEXT NOT NULL, vec BLOB NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	old.Close()
	if err := Migrate(path); err != nil {
		t.Fatalf("upgrade legacy db: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	db.SetMaxIdleConns(0)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Query("SELECT * FROM chunks WHERE 0"); err != nil {
		t.Fatalf("legacy table lost: %v", err)
	}
	// partial unique index must hold: a second default row for the same
	// capability is rejected
	if _, err := db.Exec(`INSERT INTO ai_models(model_id,display_name,family,provider,backend,manifest_json,created_at,updated_at)
		VALUES('m1','M','f','p','b','{}',1,1),('m2','M','f','p','b','{}',1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ai_model_bindings(capability,model_id,is_default,created_at,updated_at)
		VALUES('document_embedding','m1',1,1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ai_model_bindings(capability,model_id,is_default,created_at,updated_at)
		VALUES('document_embedding','m2',1,1,1)`); err == nil {
		t.Fatal("second default binding accepted, want unique-index violation")
	}
}
