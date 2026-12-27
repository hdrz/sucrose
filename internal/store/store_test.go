package store_test

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"sucrose/internal/store"
)

// latestVersion is the number of the newest migration. Bump it with every new
// migration (see docs/LESSONS.md).
const latestVersion = 1

// openTemp opens a store on a fresh file in a temporary directory.
func openTemp(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sucrose.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

// rawDB opens the file directly, bypassing the store, to inspect it.
func rawDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestOpenCreatesMigratedDatabaseInWALMode(t *testing.T) {
	s, path := openTemp(t)
	s.Close()

	db := rawDB(t, path)
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != latestVersion {
		t.Errorf("user_version = %d, want %d", version, latestVersion)
	}
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Errorf("journal_mode = %q, want wal", mode)
	}
	for _, table := range []string{"docs", "users", "subjects", "keys", "audit_log"} {
		var n int
		err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&n)
		if err != nil || n != 1 {
			t.Errorf("table %s missing (n=%d, err=%v)", table, n, err)
		}
	}
}

func TestOpenTwiceKeepsDatabase(t *testing.T) {
	s, path := openTemp(t)
	s.Close()

	s2, err := store.Open(path)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	s2.Close()
}

func TestOpenRefusesNewerDatabase(t *testing.T) {
	s, path := openTemp(t)
	s.Close()
	if _, err := rawDB(t, path).Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}

	_, err := store.Open(path)
	if err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("Open of a newer database: err = %v, want an error mentioning newer", err)
	}
}

func TestSQLiteVersion(t *testing.T) {
	st, _ := openTemp(t)
	v, err := st.SQLiteVersion()
	if err != nil || !strings.HasPrefix(v, "3.") {
		t.Errorf("SQLiteVersion() = %q, %v; want 3.x", v, err)
	}
}
