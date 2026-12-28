package store

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// ErrExists is returned when adding a row whose name is already taken.
var ErrExists = errors.New("already exists")

// Subject is an API client (an AAPS phone, xDrip+) as stored: its name and role.
// The access token itself is never stored, only its hashes.
type Subject struct {
	Name string
	Role string
}

// TokenHashes are the two hashes kept of an access token (hex): SHA-256 to
// find the subject of a token, SHA-1 to find it by the api-secret header that
// xDrip+ sends (the SHA-1 of the token in its URL).
type TokenHashes struct {
	SHA256 string
	SHA1   string
}

// subjectJSON is what the audit log records about a subject: never the token hash.
func subjectJSON(name, role string) string {
	b, _ := json.Marshal(map[string]string{"name": name, "role": role})
	return string(b)
}

// AddSubject adds an API subject with its role and the hashes of its access
// token, or returns ErrExists. who is recorded in the audit log.
func (s *Store) AddSubject(name, role string, token TokenHashes, who string) error {
	return s.inTx(func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow("SELECT count(*) FROM subjects WHERE name = ?", name).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrExists
		}
		if _, err := tx.Exec("INSERT INTO subjects (name, token_hash, token_sha1, roles) VALUES (?, ?, ?, ?)",
			name, token.SHA256, token.SHA1, role); err != nil {
			return err
		}
		return audit(tx, who, "subject.add", "subjects", name, "", subjectJSON(name, role))
	})
}

// SetSubjectToken replaces the token hashes of subject name, so its old access
// token stops working. It returns ErrNotFound for an unknown subject.
func (s *Store) SetSubjectToken(name string, token TokenHashes, who string) error {
	return s.inTx(func(tx *sql.Tx) error {
		var role string
		err := tx.QueryRow("SELECT roles FROM subjects WHERE name = ?", name).Scan(&role)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE subjects SET token_hash = ?, token_sha1 = ? WHERE name = ?",
			token.SHA256, token.SHA1, name); err != nil {
			return err
		}
		j := subjectJSON(name, role)
		return audit(tx, who, "subject.token", "subjects", name, j, j)
	})
}

// DeleteSubject removes subject name, or returns ErrNotFound.
func (s *Store) DeleteSubject(name, who string) error {
	return s.inTx(func(tx *sql.Tx) error {
		var role string
		err := tx.QueryRow("SELECT roles FROM subjects WHERE name = ?", name).Scan(&role)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM subjects WHERE name = ?", name); err != nil {
			return err
		}
		return audit(tx, who, "subject.delete", "subjects", name, subjectJSON(name, role), "")
	})
}

// SubjectByTokenHash returns the subject whose access token has this SHA-256
// hex, or ErrNotFound.
func (s *Store) SubjectByTokenHash(tokenHash string) (Subject, error) {
	var sub Subject
	err := s.db.QueryRow("SELECT name, roles FROM subjects WHERE token_hash = ?", tokenHash).
		Scan(&sub.Name, &sub.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return Subject{}, ErrNotFound
	}
	return sub, err
}

// SubjectByTokenSHA1 returns the subject whose access token has this SHA-1
// hex, or ErrNotFound.
func (s *Store) SubjectByTokenSHA1(sha1Hex string) (Subject, error) {
	var sub Subject
	err := s.db.QueryRow("SELECT name, roles FROM subjects WHERE token_sha1 = ?", sha1Hex).
		Scan(&sub.Name, &sub.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return Subject{}, ErrNotFound
	}
	return sub, err
}

// v1SecretKey is the keys row holding the SHA-1 hex of the v1 API secret.
const v1SecretKey = "v1_secret_sha1"

// SetV1Secret stores the SHA-1 hex of the v1 API secret, replacing any
// earlier one. Audited as secret.set, without the hash.
func (s *Store) SetV1Secret(sha1Hex, who string) error {
	return s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO keys (name, value) VALUES (?, ?)
			ON CONFLICT (name) DO UPDATE SET value = excluded.value`, v1SecretKey, sha1Hex); err != nil {
			return err
		}
		b, _ := json.Marshal(map[string]string{"name": v1SecretKey})
		return audit(tx, who, "secret.set", "keys", v1SecretKey, "", string(b))
	})
}

// ClearV1Secret removes the v1 API secret, or returns ErrNotFound.
func (s *Store) ClearV1Secret(who string) error {
	return s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec("DELETE FROM keys WHERE name = ?", v1SecretKey)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		b, _ := json.Marshal(map[string]string{"name": v1SecretKey})
		return audit(tx, who, "secret.clear", "keys", v1SecretKey, string(b), "")
	})
}

// V1Secret returns the SHA-1 hex of the v1 API secret, and false when none is
// set.
func (s *Store) V1Secret() (string, bool, error) {
	var value string
	err := s.db.QueryRow("SELECT value FROM keys WHERE name = ?", v1SecretKey).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

// Subjects returns all subjects, sorted by name.
func (s *Store) Subjects() ([]Subject, error) {
	rows, err := s.db.Query("SELECT name, roles FROM subjects ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Subject
	for rows.Next() {
		var sub Subject
		if err := rows.Scan(&sub.Name, &sub.Role); err != nil {
			return nil, err
		}
		list = append(list, sub)
	}
	return list, rows.Err()
}

// Key returns the secret stored under name. When there is none yet, it stores
// the result of generate and returns that. The creation is audited as done by
// "serve" (which creates the keys it needs at start), with the name only, never
// the value.
func (s *Store) Key(name string, generate func() ([]byte, error)) ([]byte, error) {
	var value string
	err := s.inTx(func(tx *sql.Tx) error {
		err := tx.QueryRow("SELECT value FROM keys WHERE name = ?", name).Scan(&value)
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		key, err := generate()
		if err != nil {
			return err
		}
		value = hex.EncodeToString(key)
		if _, err := tx.Exec("INSERT INTO keys (name, value) VALUES (?, ?)", name, value); err != nil {
			return err
		}
		b, _ := json.Marshal(map[string]string{"name": name})
		return audit(tx, "serve", "key.create", "keys", name, "", string(b))
	})
	if err != nil {
		return nil, err
	}
	return hex.DecodeString(value)
}
