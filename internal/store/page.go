package store

// What the web page reads (docs/design.md, "Web page"): readings, treatments,
// the latest device status and the range setting.

import (
	"database/sql"
	"encoding/json"
	"errors"
)

// Ranges are the glucose range limits in mg/dL: below VeryLow is very low,
// below Low is low, above High is high, above VeryHigh is very high.
type Ranges struct {
	VeryLow  int `json:"veryLow"`
	Low      int `json:"low"`
	High     int `json:"high"`
	VeryHigh int `json:"veryHigh"`
}

// DefaultRanges are the 2019 international consensus limits.
var DefaultRanges = Ranges{VeryLow: 54, Low: 70, High: 180, VeryHigh: 250}

// Ranges returns the range setting, or DefaultRanges when none is set.
func (s *Store) Ranges() (Ranges, error) {
	var value string
	err := s.db.QueryRow("SELECT value FROM config WHERE name = 'ranges'").Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultRanges, nil
	}
	if err != nil {
		return Ranges{}, err
	}
	var r Ranges
	err = json.Unmarshal([]byte(value), &r)
	return r, err
}

// SetRanges stores the range setting (checked by the caller), audited as
// config.ranges with before and after.
func (s *Store) SetRanges(r Ranges, who string) error {
	after, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.inTx(func(tx *sql.Tx) error {
		var before string
		err := tx.QueryRow("SELECT value FROM config WHERE name = 'ranges'").Scan(&before)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO config (name, value) VALUES ('ranges', ?)
			ON CONFLICT (name) DO UPDATE SET value = excluded.value`, string(after)); err != nil {
			return err
		}
		return audit(tx, who, "config.ranges", "config", "ranges", before, string(after))
	})
}

// Reading is one CGM glucose value.
type Reading struct {
	Date      int64   // epoch ms
	SGV       float64 // mg/dL
	Direction string  // trend arrow name, "" when none
}

// Glucose returns the valid sgv readings with from <= date <= to, oldest first.
// Only numbers count; the sgv column (REAL) turns a number sent as text, such
// as "140", into a number too.
func (s *Store) Glucose(from, to int64) ([]Reading, error) {
	return s.readings(`SELECT date, sgv, ifnull(json_extract(doc, '$.direction'), '') FROM docs
		INDEXED BY docs_date
		WHERE collection = 'entries' AND is_valid = 1 AND type = 'sgv' AND date >= ? AND date <= ?
		AND typeof(sgv) IN ('integer', 'real') ORDER BY date`, from, to)
}

// LatestGlucose returns the n newest valid sgv readings, newest first.
func (s *Store) LatestGlucose(n int) ([]Reading, error) {
	return s.readings(`SELECT date, sgv, ifnull(json_extract(doc, '$.direction'), '') FROM docs
		INDEXED BY docs_date
		WHERE collection = 'entries' AND is_valid = 1 AND type = 'sgv'
		AND typeof(sgv) IN ('integer', 'real') ORDER BY date DESC LIMIT ?`, n)
}

func (s *Store) readings(query string, args ...any) ([]Reading, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Reading
	for rows.Next() {
		var r Reading
		var dir any // the direction may be stored as something other than text
		if err := rows.Scan(&r.Date, &r.SGV, &dir); err != nil {
			return nil, err
		}
		r.Direction, _ = dir.(string)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Treatment is a treatment the page marks: carbs and/or insulin.
type Treatment struct {
	Date      int64
	EventType string
	Carbs     float64 // g, 0 when none
	Insulin   float64 // U, 0 when none
	SMB       bool    // a super micro bolus (AAPS: type "SMB" or isSMB)
}

// Treatments returns the valid treatments with carbs or insulin and
// from <= date <= to, oldest first.
func (s *Store) Treatments(from, to int64) ([]Treatment, error) {
	rows, err := s.db.Query(`SELECT date, ifnull(event_type, ''),
		CASE WHEN typeof(carbs) IN ('integer', 'real') THEN carbs ELSE 0 END,
		CASE WHEN typeof(insulin) IN ('integer', 'real') THEN insulin ELSE 0 END,
		ifnull(type, '') = 'SMB' OR ifnull(json_extract(doc, '$.isSMB'), 0) = 1
		FROM docs INDEXED BY docs_date
		WHERE collection = 'treatments' AND is_valid = 1 AND date >= ? AND date <= ?
		AND (carbs > 0 OR insulin > 0) ORDER BY date`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Treatment
	for rows.Next() {
		var t Treatment
		if err := rows.Scan(&t.Date, &t.EventType, &t.Carbs, &t.Insulin, &t.SMB); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// LatestDeviceStatus returns the newest valid devicestatus document, or nil
// when there is none.
func (s *Store) LatestDeviceStatus() ([]byte, error) {
	var doc string
	err := s.db.QueryRow(`SELECT doc FROM docs INDEXED BY docs_date
		WHERE collection = 'devicestatus' AND is_valid = 1 ORDER BY date DESC LIMIT 1`).Scan(&doc)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return []byte(doc), err
}
