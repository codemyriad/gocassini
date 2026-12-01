package operator

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// migratedStore is the bytes of a store database every migration has run on,
// built once per test binary.
var migratedStore struct {
	once sync.Once
	data []byte
	err  error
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
// The template is exact: OpenStore seeds no per-database IDs or secrets, and
// the store uses SQLite's default rollback journal, so the database is the
// one file.
func openTestStore(tb testing.TB, path string) (*Store, error) {
	tb.Helper()
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		if err := writeMigratedStore(path); err != nil {
			return nil, err
		}
	}
	return OpenStore(path)
}

func writeMigratedStore(path string) error {
	migratedStore.once.Do(func() {
		dir, err := os.MkdirTemp("", "cassini-operator-store-template-")
		if err != nil {
			migratedStore.err = err
			return
		}
		defer os.RemoveAll(dir)
		template := filepath.Join(dir, "jobs.sqlite3")
		store, err := OpenStore(template)
		if err != nil {
			migratedStore.err = err
			return
		}
		if err := store.Close(); err != nil {
			migratedStore.err = err
			return
		}
		migratedStore.data, migratedStore.err = os.ReadFile(template)
	})
	if migratedStore.err != nil {
		return fmt.Errorf("migrated store template: %w", migratedStore.err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, migratedStore.data, 0o644)
}

// The template must be indistinguishable from migrating an empty database:
// same applied migrations, same schema.
func TestMigratedStoreTemplateMatchesAFreshMigration(t *testing.T) {
	dump := func(path string, open func(string) (*Store, error)) string {
		t.Helper()
		store, err := open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		rows, err := store.db.Query(`SELECT type || ' ' || name || ' ' || COALESCE(sql, '') FROM sqlite_master ORDER BY type, name`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := ""
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			out += line + "\n"
		}
		var versions string
		if err := store.db.QueryRow(`SELECT group_concat(version) FROM (SELECT version FROM schema_migrations ORDER BY version)`).Scan(&versions); err != nil {
			t.Fatal(err)
		}
		return out + "migrations " + versions
	}
	dir := t.TempDir()
	fresh := dump(filepath.Join(dir, "fresh.sqlite3"), OpenStore)
	copied := dump(filepath.Join(dir, "copied.sqlite3"), func(p string) (*Store, error) { return openTestStore(t, p) })
	if fresh != copied {
		t.Fatalf("template differs from a fresh migration:\nfresh:\n%s\ncopied:\n%s", fresh, copied)
	}
}

// A database a test put in place itself must be opened as it is, not
// replaced by the template.
func TestOpenTestStoreKeepsAnExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.sqlite3")
	if err := os.WriteFile(path, []byte("not a database"), 0o644); err != nil {
		t.Fatal(err)
	}
	if store, err := openTestStore(t, path); err == nil {
		store.Close()
		t.Fatal("openTestStore replaced an existing file with the template")
	}
}
