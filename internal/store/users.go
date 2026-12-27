package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// ErrNotFound is returned when the named row does not exist. Callers test for it
// with errors.Is(err, store.ErrNotFound), which also sees through wrapped errors.
var ErrNotFound = errors.New("not found")

// userJSON is what the audit log records about a user: never the password hash.
func userJSON(name string) string {
	b, _ := json.Marshal(map[string]string{"name": name})
	return string(b)
}

// SetUser adds the web-page user name with the given bcrypt hash, or replaces the
// hash of an existing user. created tells which one happened. who is recorded in
// the audit log.
func (s *Store) SetUser(name, passwordHash, who string) (created bool, err error) {
	err = s.inTx(func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow("SELECT count(*) FROM users WHERE name = ?", name).Scan(&n); err != nil {
			return err
		}
		created = n == 0
		if created {
			if _, err := tx.Exec("INSERT INTO users (name, password_hash) VALUES (?, ?)", name, passwordHash); err != nil {
				return err
			}
			return audit(tx, who, "user.add", "users", name, "", userJSON(name))
		}
		if _, err := tx.Exec("UPDATE users SET password_hash = ? WHERE name = ?", passwordHash, name); err != nil {
			return err
		}
		return audit(tx, who, "user.password", "users", name, userJSON(name), userJSON(name))
	})
	return created, err
}

// UserHash returns the bcrypt hash of user name, or ErrNotFound.
func (s *Store) UserHash(name string) (string, error) {
	var hash string
	err := s.db.QueryRow("SELECT password_hash FROM users WHERE name = ?", name).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return hash, err
}

// DeleteUser removes user name, or returns ErrNotFound.
func (s *Store) DeleteUser(name, who string) error {
	return s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec("DELETE FROM users WHERE name = ?", name)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}
		return audit(tx, who, "user.delete", "users", name, userJSON(name), "")
	})
}

// audit writes one audit_log row inside tx, so it is saved exactly when the
// change itself is. An empty before or after is stored as NULL.
func audit(tx *sql.Tx, who, action, collection, identifier, before, after string) error {
	_, err := tx.Exec(`INSERT INTO audit_log (at, who, action, collection, identifier, before_json, after_json)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		time.Now().UnixMilli(), who, action, collection, identifier, nullIfEmpty(before), nullIfEmpty(after))
	return err
}

// nullIfEmpty turns "" into SQL NULL.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
