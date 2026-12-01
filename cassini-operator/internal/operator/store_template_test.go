package operator

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// migratedStore holds the bytes of a store database every migration has run
// on, built on first use and kept for the rest of the test binary. A failed
// build is not kept, so one test's broken environment cannot fail every
// later test.
var migratedStore struct {
	mu   sync.Mutex
	data []byte
}

// openTestStore opens a store at path like OpenStore, but when nothing exists
// there yet it first copies in a database the migrations already ran on, so
// OpenStore finds its schema current and applies nothing (D-1228).
//
// Replaying every migration on a fresh database was the largest part of most
// operator tests: ~0.25s each under -race, for hundreds of tests run one at a
// time. A test that puts its own database at path first (a legacy layout, a
// reopen) still goes through OpenStore's full path, and migrations_test.go
// keeps calling OpenStore on fresh databases, so migrating from empty is
// still tested.
//
// The copy matches a fresh migration as long as OpenStore seeds no
// per-database IDs or secrets and the store keeps SQLite's single-file
// rollback journal; TestMigratedStoreTemplateMatchesAFreshMigration checks
// the bytes it copies against a fresh migration.
func openTestStore(tb testing.TB, path string) (*Store, error) {
	tb.Helper()
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		if err := writeMigratedStore(path); err != nil {
			return nil, err
		}
	}
	return OpenStore(path)
}

// writeMigratedStore writes the migrated template to path, building it on
// first use.
func writeMigratedStore(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := migratedStoreBytes(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("migrated store template: %w", err)
	}
	return os.WriteFile(path, data, 0o644)
}

// migratedStoreBytes returns the template, building it in a scratch
// directory under near (the caller's own test directory) rather than under
// TMPDIR, which a test may have pointed somewhere unusable.
func migratedStoreBytes(near string) ([]byte, error) {
	migratedStore.mu.Lock()
	defer migratedStore.mu.Unlock()
	if migratedStore.data != nil {
		return migratedStore.data, nil
	}
	dir, err := os.MkdirTemp(near, ".store-template-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	template := filepath.Join(dir, "jobs.sqlite3")
	store, err := OpenStore(template)
	if err != nil {
		return nil, err
	}
	if err := store.Close(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(template)
	if err != nil {
		return nil, err
	}
	migratedStore.data = data
	return data, nil
}

// rawStoreState describes a store database as it is on disk, read without
// OpenStore so nothing is migrated or repaired first: its schema, every
// table's row count, user_version and the applied migration versions.
func rawStoreState(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var out strings.Builder
	rows, err := db.Query(`SELECT type, name, COALESCE(sql, '') FROM sqlite_master ORDER BY type, name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var kind, name, ddl string
		if err := rows.Scan(&kind, &name, &ddl); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "%s %s %s\n", kind, name, ddl)
		if kind == "table" {
			tables = append(tables, name)
		}
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM "` + table + `"`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "rows %s %d\n", table, n)
	}
	var userVersion int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&userVersion); err != nil {
		t.Fatal(err)
	}
	var versions sql.NullString
	if len(tables) > 0 {
		if err := db.QueryRow(`SELECT group_concat(version) FROM (SELECT version FROM schema_migrations ORDER BY version)`).Scan(&versions); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Fprintf(&out, "user_version %d\nmigrations %s\n", userVersion, versions.String)
	return out.String()
}

// The bytes openTestStore copies must already be a complete migration, equal
// to migrating an empty database. They are read before OpenStore runs, which
// would otherwise finish a partial or empty template and hide it.
func TestMigratedStoreTemplateMatchesAFreshMigration(t *testing.T) {
	dir := t.TempDir()
	freshPath := filepath.Join(dir, "fresh.sqlite3")
	store, err := OpenStore(freshPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	copiedPath := filepath.Join(dir, "copied.sqlite3")
	if err := writeMigratedStore(copiedPath); err != nil {
		t.Fatal(err)
	}

	fresh, copied := rawStoreState(t, freshPath), rawStoreState(t, copiedPath)
	if fresh != copied {
		t.Fatalf("the template differs from a fresh migration:\nfresh:\n%s\ncopied:\n%s", fresh, copied)
	}
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	want := make([]string, 0, len(migrations))
	for _, m := range migrations {
		want = append(want, fmt.Sprint(m.Version))
	}
	if !strings.Contains(copied, "\nmigrations "+strings.Join(want, ",")+"\n") {
		t.Fatalf("the template does not have every migration applied (want %s):\n%s", strings.Join(want, ","), copied)
	}
}

// A file a test put in place itself must be opened as it is, never replaced
// by the template.
func TestOpenTestStoreKeepsAnExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.sqlite3")
	original := []byte("not a database")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	if store, err := openTestStore(t, path); err == nil {
		store.Close()
		t.Fatal("openTestStore opened a file that is not a database")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("openTestStore replaced the existing file: now %d bytes", len(got))
	}
}
