package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// StoredDoc is one document as read from the database.
type StoredDoc struct {
	JSON        []byte // the complete document, as stored
	Valid       bool   // false once soft-deleted (isValid: false)
	SrvModified int64  // last change, epoch ms
}

// SaveResult says what CreateDoc did.
type SaveResult struct {
	Created     bool   // true: inserted; false: replaced the doc with the same identifier
	SrvModified int64  // the new srvModified, epoch ms
	JSON        []byte // the document as now stored (for the push to followers)
}

// GetDoc returns the document of collection with this identifier, or
// ErrNotFound.
func (s *Store) GetDoc(collection, identifier string) (StoredDoc, error) {
	var d StoredDoc
	var doc string
	err := s.db.QueryRow(`SELECT doc, is_valid, srv_modified FROM docs
		WHERE collection = ? AND identifier = ?`, collection, identifier).Scan(&doc, &d.Valid, &d.SrvModified)
	if errors.Is(err, sql.ErrNoRows) {
		return StoredDoc{}, ErrNotFound
	}
	d.JSON = []byte(doc)
	return d, err
}

// CreateDoc stores doc (which must have a string "identifier") in collection.
// When a doc with the same identifier is stored already, doc replaces it,
// keeping its srvCreated; the replacement is audited with before and after.
//
// check runs inside the transaction, before anything is written: with nil for
// an insert, or with the stored doc for a replacement. If it returns an
// error, nothing is written and CreateDoc returns that error. (Doing the check
// inside the transaction means no other write can slip in between the check
// and the write.)
//
// CreateDoc sets srvModified, srvCreated and subject (if not "") in doc.
func (s *Store) CreateDoc(collection string, doc map[string]any, subject string,
	check func(stored map[string]any) error) (SaveResult, error) {
	return s.saveDoc(collection, doc, subject, "doc.replace", check)
}

// PutDoc is CreateDoc for PUT: the same insert or replace, but a replacement
// is audited as doc.update.
func (s *Store) PutDoc(collection string, doc map[string]any, subject string,
	check func(stored map[string]any) error) (SaveResult, error) {
	return s.saveDoc(collection, doc, subject, "doc.update", check)
}

// saveDoc inserts or replaces doc; replaceAction names the audit row of a
// replacement.
func (s *Store) saveDoc(collection string, doc map[string]any, subject, replaceAction string,
	check func(stored map[string]any) error) (SaveResult, error) {

	identifier, _ := doc["identifier"].(string) // ", _": an identifier that is not a string becomes ""
	var res SaveResult
	err := s.inTx(func(tx *sql.Tx) error {
		var storedJSON string
		err := tx.QueryRow("SELECT doc FROM docs WHERE collection = ? AND identifier = ?",
			collection, identifier).Scan(&storedJSON)
		var stored map[string]any
		switch {
		case errors.Is(err, sql.ErrNoRows):
			res.Created = true
		case err != nil:
			return err
		default:
			if err := decodeStored(storedJSON, &stored); err != nil {
				return err
			}
		}
		if err := check(stored); err != nil {
			return err
		}

		stamp, err := nextSrvModified(tx, collection)
		if err != nil {
			return err
		}
		res.SrvModified = stamp
		doc["srvModified"] = stamp
		doc["srvCreated"] = stamp
		if created, ok := stored["srvCreated"]; ok && !res.Created { // a replacement keeps it
			doc["srvCreated"] = created
		}
		if subject != "" {
			doc["subject"] = subject
		}
		b, err := json.Marshal(doc)
		if err != nil {
			return err
		}
		res.JSON = b
		c := columnsOf(doc)

		if res.Created {
			_, err = tx.Exec(`INSERT INTO docs (collection, identifier, date, created_at,
				srv_created, srv_modified, is_valid, type, event_type, doc)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				collection, identifier, c.date, c.createdAt, stamp, stamp, c.valid, c.typ, c.eventType, string(b))
			return err
		}
		_, err = tx.Exec(`UPDATE docs SET date = ?, created_at = ?, srv_modified = ?, is_valid = ?,
			type = ?, event_type = ?, doc = ? WHERE collection = ? AND identifier = ?`,
			c.date, c.createdAt, stamp, c.valid, c.typ, c.eventType, string(b), collection, identifier)
		if err != nil {
			return err
		}
		return audit(tx, subject, replaceAction, collection, identifier, storedJSON, string(b))
	})
	return res, err
}

// decodeStored decodes a stored doc, keeping numbers as json.Number like the
// API's decoder, so comparisons see what the client sent.
func decodeStored(s string, into *map[string]any) error {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	return dec.Decode(into)
}

// nextSrvModified returns the srvModified for a write to collection: now in ms,
// but always after the highest one stored, so no two writes share a value and
// values never go back, even when the clock does. HISTORY relies on that. It
// runs inside the write transaction, so no other write can take the same value.
func nextSrvModified(tx *sql.Tx, collection string) (int64, error) {
	var highest sql.NullInt64 // NULL when the collection is empty
	if err := tx.QueryRow("SELECT max(srv_modified) FROM docs WHERE collection = ?",
		collection).Scan(&highest); err != nil {
		return 0, err
	}
	now := time.Now().UnixMilli()
	if highest.Valid && now <= highest.Int64 {
		return highest.Int64 + 1, nil
	}
	return now, nil
}

// columns are the copies of document fields kept in their own columns.
type columns struct {
	date      any // int64 or nil (NULL)
	createdAt any // string or nil
	typ       any
	eventType any
	valid     bool
}

func columnsOf(doc map[string]any) columns {
	c := columns{valid: doc["isValid"] != false}
	if ms, ok := intValue(doc["date"]); ok {
		c.date = ms
	}
	if s, ok := doc["created_at"].(string); ok {
		c.createdAt = s
	}
	if s, ok := doc["type"].(string); ok {
		c.typ = s
	}
	if s, ok := doc["eventType"].(string); ok {
		c.eventType = s
	}
	return c
}

// intValue returns a whole-number JSON value as int64.
func intValue(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		return int64(n), true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
		f, err := n.Float64()
		return int64(f), err == nil
	}
	return 0, false
}
