// Package store is sucrose's only access to SQLite: opening the database,
// migrations, and all queries. It knows nothing about HTTP.
package store

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"sort"
	"strings"
	"time"

	// Imported only for its side effect: it registers the "sqlite" driver with
	// database/sql. The underscore means "we use no names from this package".
	_ "modernc.org/sqlite"
)

// migrations holds migrations/NNNN_*.sql, compiled into the binary.
//
//go:embed migrations/*.sql
var migrations embed.FS

// Store is an open sucrose database.
type Store struct {
	db *sql.DB
}

// Open opens (or creates) the database file at path, switches it to WAL mode and
// applies any migrations the file does not have yet. It refuses a database
// written by a newer sucrose.
func Open(path string) (*Store, error) {
	// Settings for every connection the pool opens (docs/LESSONS.md):
	// wait up to 5 s for a lock, enforce foreign keys, and start transactions with
	// BEGIN IMMEDIATE so two writers never deadlock upgrading read → write.
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	s := &Store{db: db}

	if err := s.setWAL(); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database. Until it is closed, recent changes may live only
// in the -wal side file.
func (s *Store) Close() error {
	return s.db.Close()
}

// setWAL switches the file to write-ahead logging; the setting is stored in the
// file, so this only changes something the first time. On a brand-new file two
// processes can race and get SQLITE_BUSY at once (busy_timeout does not apply
// here), so retry for a few seconds.
func (s *Store) setWAL() error {
	var err error
	for i := 0; i < 50; i++ {
		var mode string
		err = s.db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode)
		if err == nil {
			if mode != "wal" {
				return fmt.Errorf("journal_mode is %q, want wal", mode)
			}
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("set WAL mode: %w", err)
}

// migrate applies every embedded migration newer than the file's user_version,
// each in its own transaction together with the new user_version.
func (s *Store) migrate() error {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(files) // NNNN_ prefixes sort in order

	var current int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&current); err != nil {
		return err
	}
	if current > len(files) {
		return fmt.Errorf("database is at version %d, newer than this sucrose (%d); use a newer binary", current, len(files))
	}

	for i := current; i < len(files); i++ {
		version := i + 1
		want := fmt.Sprintf("migrations/%04d_", version)
		if !strings.HasPrefix(files[i], want) {
			return fmt.Errorf("migration %d: expected a file named %s*, found %s", version, want, files[i])
		}
		body, err := migrations.ReadFile(files[i])
		if err != nil {
			return err
		}
		if err := s.inTx(func(tx *sql.Tx) error {
			if _, err := tx.Exec(string(body)); err != nil {
				return err
			}
			// PRAGMA cannot take a ? parameter; version is our own integer.
			_, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", version))
			return err
		}); err != nil {
			return fmt.Errorf("migration %s: %w", files[i], err)
		}
	}
	return nil
}

// inTx runs fn in a transaction: committed if fn returns nil, rolled back otherwise.
func (s *Store) inTx(fn func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		// errors.Join keeps both errors if the rollback fails too.
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// SQLiteVersion returns the version of the SQLite library compiled into sucrose.
func (s *Store) SQLiteVersion() (string, error) {
	var v string
	err := s.db.QueryRow("SELECT sqlite_version()").Scan(&v)
	return v, err
}
