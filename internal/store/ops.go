package store

// Backup and retention (docs/design.md, "Operations").

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// Backup writes a consistent, compacted copy of the database to path, which
// must not exist yet. It may run while the server runs: SQLite's VACUUM INTO
// reads one snapshot, so writes going on meanwhile are either in the copy or
// not, never half. The copy is readable by its owner only (it holds password
// and token hashes).
func (s *Store) Backup(path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s exists already", path)
	}
	if _, err := s.db.Exec("VACUUM INTO ?", path); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// CheckFile opens the database file read-only and runs SQLite's full
// integrity check on it.
func CheckFile(path string) error {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	var result string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("integrity check of %s: %s", path, result)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version == 0 {
		return errors.New("not a sucrose database (no schema version)")
	}
	return nil
}

// PruneRules say what Prune removes; 0 turns a rule off.
type PruneRules struct {
	DeviceStatusDays int `json:"devicestatusDays"` // device status older than this
	DeletedDays      int `json:"deletedDays"`      // documents deleted (isValid false) longer ago than this
	Days             int `json:"days"`             // entries, treatments and device status older than this
}

// PruneCounts are the documents Prune removed, by rule.
type PruneCounts struct {
	DeviceStatus int64 `json:"devicestatus"`
	Deleted      int64 `json:"deleted"`
	Old          int64 `json:"old"`
}

// Prune removes old documents by the rules, at time now, in one transaction
// with one audit row (retention.prune, the rules and the counts), not a row
// per document. Profiles, food and settings are never removed.
func (s *Store) Prune(r PruneRules, now time.Time, who string) (PruneCounts, error) {
	cutoff := func(days int) int64 { return now.AddDate(0, 0, -days).UnixMilli() }
	var c PruneCounts
	err := s.inTx(func(tx *sql.Tx) error {
		del := func(n *int64, query string, args ...any) error {
			res, err := tx.Exec(query, args...)
			if err != nil {
				return err
			}
			*n, err = res.RowsAffected()
			return err
		}
		if r.DeviceStatusDays > 0 {
			if err := del(&c.DeviceStatus, `DELETE FROM docs WHERE collection = 'devicestatus' AND date < ?`,
				cutoff(r.DeviceStatusDays)); err != nil {
				return err
			}
		}
		if r.DeletedDays > 0 {
			if err := del(&c.Deleted, `DELETE FROM docs WHERE is_valid = 0 AND srv_modified < ?`,
				cutoff(r.DeletedDays)); err != nil {
				return err
			}
		}
		if r.Days > 0 {
			if err := del(&c.Old, `DELETE FROM docs WHERE collection IN ('entries', 'treatments', 'devicestatus')
				AND date < ?`, cutoff(r.Days)); err != nil {
				return err
			}
		}
		b, _ := json.Marshal(struct {
			Rules PruneRules `json:"rules"`
			PruneCounts
		}{r, c})
		return audit(tx, who, "retention.prune", "docs", "", "", string(b))
	})
	if err != nil {
		return c, err
	}
	// Let SQLite refresh its statistics for the query planner after big deletes.
	_, err = s.db.Exec("PRAGMA optimize")
	return c, err
}

// DatabaseSize is the size of the database in bytes: its pages times the page
// size, including changes still in the write-ahead log (WAL) file.
func (s *Store) DatabaseSize() (int64, error) {
	var size int64
	err := s.db.QueryRow("SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()").Scan(&size)
	return size, err
}
