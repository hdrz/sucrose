package store

// PATCH, DELETE, HISTORY and lastModified (docs/design.md, "v3 history,
// update and delete").

import (
	"database/sql"
	"encoding/json"
	"errors"
)

// storedForUpdate reads the doc to change inside tx: its JSON and the decoded
// map, or ErrNotFound.
func storedForUpdate(tx *sql.Tx, collection, identifier string) (string, map[string]any, error) {
	var storedJSON string
	err := tx.QueryRow("SELECT doc FROM docs WHERE collection = ? AND identifier = ?",
		collection, identifier).Scan(&storedJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrNotFound
	}
	if err != nil {
		return "", nil, err
	}
	var stored map[string]any
	if err := decodeStored(storedJSON, &stored); err != nil {
		return "", nil, err
	}
	return storedJSON, stored, nil
}

// rewrite stores doc as the new version of the doc with identifier, with a new
// srvModified and modifiedBy = who (if not ""), and audits the change. It
// returns the new srvModified and the stored JSON.
func rewrite(tx *sql.Tx, collection, identifier string, doc map[string]any,
	who, action, before string) (SaveResult, error) {

	stamp, err := nextSrvModified(tx, collection)
	if err != nil {
		return SaveResult{}, err
	}
	doc["srvModified"] = stamp
	if who != "" {
		doc["modifiedBy"] = who
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return SaveResult{}, err
	}
	c := columnsOf(doc)
	_, err = tx.Exec(`UPDATE docs SET date = ?, created_at = ?, srv_modified = ?, is_valid = ?,
		type = ?, event_type = ?, doc = ? WHERE collection = ? AND identifier = ?`,
		c.date, c.createdAt, stamp, c.valid, c.typ, c.eventType, string(b), collection, identifier)
	if err != nil {
		return SaveResult{}, err
	}
	return SaveResult{SrvModified: stamp, JSON: b}, audit(tx, who, action, collection, identifier, before, string(b))
}

// PatchDoc sets the top-level fields of patch in the stored doc with this
// identifier (a nested object is replaced whole), with modifiedBy = who.
// check runs inside the transaction with the stored doc; its error stops the
// patch. A missing doc is ErrNotFound. Audited as doc.patch.
func (s *Store) PatchDoc(collection, identifier string, patch map[string]any, who string,
	check func(stored map[string]any) error) (SaveResult, error) {

	var res SaveResult
	err := s.inTx(func(tx *sql.Tx) error {
		before, doc, err := storedForUpdate(tx, collection, identifier)
		if err != nil {
			return err
		}
		if err := check(doc); err != nil {
			return err
		}
		patched := make(map[string]any, len(doc)+len(patch)) // a copy: check's map stays as stored
		for k, v := range doc {
			patched[k] = v
		}
		for k, v := range patch {
			patched[k] = v
		}
		res, err = rewrite(tx, collection, identifier, patched, who, "doc.patch", before)
		return err
	})
	return res, err
}

// DeleteDoc deletes the doc with this identifier: by default it is kept with
// isValid false (so HISTORY reports it), modifiedBy = who and a new
// srvModified, audited as doc.delete; with permanent it is removed, audited
// as doc.purge. check runs inside the transaction with the stored doc. A
// missing doc is ErrNotFound.
func (s *Store) DeleteDoc(collection, identifier, who string, permanent bool,
	check func(stored map[string]any) error) error {

	return s.inTx(func(tx *sql.Tx) error {
		before, doc, err := storedForUpdate(tx, collection, identifier)
		if err != nil {
			return err
		}
		if err := check(doc); err != nil {
			return err
		}
		if permanent {
			if _, err := tx.Exec("DELETE FROM docs WHERE collection = ? AND identifier = ?",
				collection, identifier); err != nil {
				return err
			}
			return audit(tx, who, "doc.purge", collection, identifier, before, "")
		}
		doc["isValid"] = false
		_, err = rewrite(tx, collection, identifier, doc, who, "doc.delete", before)
		return err
	})
}

// HistoryDocs returns up to limit docs of collection changed after since (or
// at since, when inclusive), deleted ones included, oldest change first.
func (s *Store) HistoryDocs(collection string, since int64, inclusive bool, limit int) ([]StoredDoc, error) {
	op := ">"
	if inclusive {
		op = ">="
	}
	rows, err := s.db.Query(`SELECT doc, is_valid, srv_modified FROM docs
		WHERE collection = ? AND srv_modified `+op+` ? ORDER BY srv_modified LIMIT ?`,
		collection, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredDoc
	for rows.Next() {
		var d StoredDoc
		var doc string
		if err := rows.Scan(&doc, &d.Valid, &d.SrvModified); err != nil {
			return nil, err
		}
		d.JSON = []byte(doc)
		out = append(out, d)
	}
	return out, rows.Err()
}

// LastTimes are the newest values in a collection (deleted docs included);
// zero values when there is none.
type LastTimes struct {
	SrvModified int64  // newest srvModified, epoch ms
	Date        int64  // newest date, epoch ms
	CreatedAt   string // newest created_at (ISO text, so the newest sorts last)
}

// LastModified returns the newest srvModified, date and created_at of
// collection.
func (s *Store) LastModified(collection string) (LastTimes, error) {
	var srv, date sql.NullInt64 // NULL for an empty collection
	var createdAt sql.NullString
	// Three subqueries, not one SELECT with three max(): SQLite answers a lone
	// max() from the index at once, but reads every row for several.
	err := s.db.QueryRow(`SELECT
		(SELECT max(srv_modified) FROM docs WHERE collection = ?1),
		(SELECT max(date)         FROM docs WHERE collection = ?1),
		(SELECT max(created_at)   FROM docs WHERE collection = ?1)`, collection).Scan(&srv, &date, &createdAt)
	return LastTimes{SrvModified: srv.Int64, Date: date.Int64, CreatedAt: createdAt.String}, err
}
