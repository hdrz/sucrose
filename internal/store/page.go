package store

// What the web page reads (docs/design.md, "Web page"): readings, treatments,
// the latest device status, the range and forecast settings.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"time"
)

// Ranges are the glucose range limits in mg/dL: below VeryLow is very low,
// below Low is low, above High is high, above VeryHigh is very high. Target is
// only the dashed line on the graphs (not AAPS's targets).
type Ranges struct {
	VeryLow  int `json:"veryLow"`
	Low      int `json:"low"`
	Target   int `json:"target"`
	High     int `json:"high"`
	VeryHigh int `json:"veryHigh"`
}

// DefaultTarget is the target line when none is set.
const DefaultTarget = 100

// DefaultRanges are the 2019 international consensus limits.
var DefaultRanges = Ranges{VeryLow: 54, Low: 70, Target: DefaultTarget, High: 180, VeryHigh: 250}

// Ranges returns the range setting, or DefaultRanges when none is set.
func (s *Store) Ranges() (Ranges, error) {
	r := DefaultRanges
	err := s.config("ranges", &r)
	if r.Target == 0 { // saved before the target existed
		r.Target = DefaultTarget
	}
	return r, err
}

// SetRanges stores the range setting (checked by the caller), audited as
// config.ranges with before and after.
func (s *Store) SetRanges(r Ranges, who string) error {
	return s.setConfig("ranges", r, who)
}

// Units returns the glucose unit of every page and of the alarm texts: "mgdl"
// (the default) or "mmol". The caller checks the value before SetUnits.
func (s *Store) Units() (string, error) {
	u := "mgdl"
	err := s.config("units", &u)
	return u, err
}

// SetUnits stores the glucose unit, audited as config.units.
func (s *Store) SetUnits(u, who string) error {
	return s.setConfig("units", u, who)
}

// AlarmSettings say which alarms the server sends the phones (docs/design.md,
// "Alarms"). The glucose limits are the Ranges; "stale" is no new reading for
// 15 (warning) or 30 minutes (urgent).
type AlarmSettings struct {
	UrgentLow   bool `json:"urgentLow"`
	Low         bool `json:"low"`
	High        bool `json:"high"`
	UrgentHigh  bool `json:"urgentHigh"`
	StaleWarn   bool `json:"staleWarn"`
	StaleUrgent bool `json:"staleUrgent"`

	// From the device status (docs/design.md, "Alarms"): no loop run for 30
	// or 60 minutes, reservoir below 10 or 5 U, pump or phone battery below
	// 30 or 20%.
	Loop         bool `json:"loop"`
	Reservoir    bool `json:"reservoir"`
	PumpBattery  bool `json:"pumpBattery"`
	PhoneBattery bool `json:"phoneBattery"`
}

// DefaultAlarms: every alarm on. A setting saved before an alarm existed keeps
// that alarm on, as reading it starts from these.
var DefaultAlarms = AlarmSettings{UrgentLow: true, Low: true, High: true, UrgentHigh: true, StaleWarn: true, StaleUrgent: true,
	Loop: true, Reservoir: true, PumpBattery: true, PhoneBattery: true}

// AlarmSettings returns the alarm setting, or DefaultAlarms.
func (s *Store) AlarmSettings() (AlarmSettings, error) {
	a := DefaultAlarms
	err := s.config("alarms", &a)
	return a, err
}

// SetAlarmSettings stores the alarm setting, audited as config.alarms.
func (s *Store) SetAlarmSettings(a AlarmSettings, who string) error {
	return s.setConfig("alarms", a, who)
}

// LogSnooze writes one Admin log line for an alarm a phone snoozed: who, the
// alarm's level and group, and for how many minutes. The snooze itself lives
// in memory (internal/alarm).
func (s *Store) LogSnooze(who string, level int, group string, d time.Duration) error {
	b, err := json.Marshal(map[string]any{"level": level, "group": group, "minutes": int(math.Round(d.Minutes()))})
	if err != nil {
		return err
	}
	return s.inTx(func(tx *sql.Tx) error {
		return audit(tx, who, "alarm.snooze", "", group, "", string(b))
	})
}

// Curve is one forecast curve's setting on the Timeline.
type Curve struct {
	On    bool   `json:"on"`
	Color string `json:"color"` // #rrggbb
}

// ForecastSettings are the Timeline's forecast curves, as AAPS calls them:
// IOB (insulin only), COB (with carbs), UAM (unannounced meals) and ZT (zero
// temp: if the loop stopped all basal now).
type ForecastSettings struct {
	IOB Curve `json:"iob"`
	COB Curve `json:"cob"`
	UAM Curve `json:"uam"`
	ZT  Curve `json:"zt"`
}

// DefaultForecast: IOB and COB on, in AAPS's own colors (Nightscout uses the same).
var DefaultForecast = ForecastSettings{
	IOB: Curve{On: true, Color: "#1e88e5"},
	COB: Curve{On: true, Color: "#fb8c00"},
	UAM: Curve{On: false, Color: "#c9bd60"},
	ZT:  Curve{On: false, Color: "#00d2d2"},
}

// ForecastSettings returns the forecast curve setting, or DefaultForecast.
func (s *Store) ForecastSettings() (ForecastSettings, error) {
	f := DefaultForecast
	err := s.config("forecast", &f)
	return f, err
}

// SetForecastSettings stores the forecast curve setting (checked by the
// caller), audited as config.forecast with before and after.
func (s *Store) SetForecastSettings(f ForecastSettings, who string) error {
	return s.setConfig("forecast", f, who)
}

// config reads the setting name into v, which holds the default: a setting
// never saved leaves v as it is. (v is a pointer, so json.Unmarshal can fill
// in the caller's variable.)
func (s *Store) config(name string, v any) error {
	var value string
	err := s.db.QueryRow("SELECT value FROM config WHERE name = ?", name).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(value), v)
}

// setConfig stores the setting name, audited as config.<name> with before and
// after, in one transaction.
func (s *Store) setConfig(name string, v any, who string) error {
	after, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.inTx(func(tx *sql.Tx) error {
		var before string
		err := tx.QueryRow("SELECT value FROM config WHERE name = ?", name).Scan(&before)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO config (name, value) VALUES (?, ?)
			ON CONFLICT (name) DO UPDATE SET value = excluded.value`, name, string(after)); err != nil {
			return err
		}
		return audit(tx, who, "config."+name, "config", name, before, string(after))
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

// basalLookback is how long before a time span BasalEvents looks: a temp basal
// or extended bolus that started a day before may still be running.
const basalLookback = 24 * 60 * 60 * 1000

// BasalEvents returns the valid Temp Basal, Combo Bolus and OpenAPS Offline
// treatments with from - 1 day <= date <= to, oldest first (internal/basal).
func (s *Store) BasalEvents(from, to int64) ([][]byte, error) {
	rows, err := s.db.Query(`SELECT doc FROM docs INDEXED BY docs_date
		WHERE collection = 'treatments' AND is_valid = 1 AND date >= ? AND date <= ?
		AND event_type IN ('Temp Basal', 'Combo Bolus', 'OpenAPS Offline') ORDER BY date`, from-basalLookback, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var doc string
		if err := rows.Scan(&doc); err != nil {
			return nil, err
		}
		out = append(out, []byte(doc))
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

// AuditEntry is one row of the audit log.
type AuditEntry struct {
	ID         int64           `json:"id"`
	At         int64           `json:"at"` // epoch ms
	Who        string          `json:"who"`
	Action     string          `json:"action"`
	Collection string          `json:"collection"`
	Identifier string          `json:"identifier"`
	Before     json.RawMessage `json:"before"` // the JSON as stored; null for a create
	After      json.RawMessage `json:"after"`  // null for a delete
}

// AuditLog returns up to limit entries older than id before (0: the newest),
// newest first, and whether there are more. kind "data" keeps changes to
// documents (doc.*), "admin" everything else, "" all.
func (s *Store) AuditLog(before int64, limit int, kind string) ([]AuditEntry, bool, error) {
	query := `SELECT id, at, who, action, collection, identifier, before_json, after_json
		FROM audit_log WHERE (? = 0 OR id < ?)`
	switch kind {
	case "data":
		query += " AND action LIKE 'doc.%'"
	case "admin":
		query += " AND action NOT LIKE 'doc.%'"
	}
	query += " ORDER BY id DESC LIMIT ?"
	rows, err := s.db.Query(query, before, before, limit+1) // one more tells whether there are more
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var b, a sql.NullString // NULL when there is no before or after
		if err := rows.Scan(&e.ID, &e.At, &e.Who, &e.Action, &e.Collection, &e.Identifier, &b, &a); err != nil {
			return nil, false, err
		}
		if b.Valid {
			e.Before = json.RawMessage(b.String)
		}
		if a.Valid {
			e.After = json.RawMessage(a.String)
		}
		out = append(out, e)
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	return out, more, rows.Err()
}

// LatestProfile returns the newest valid profile document, or nil.
func (s *Store) LatestProfile() ([]byte, error) {
	docs, err := s.SearchDocs("profile", Search{Sort: "date", Desc: true, Limit: 1})
	if err != nil || len(docs) == 0 {
		return nil, err
	}
	return docs[0], nil
}

// ProfileSwitches returns the valid Profile Switch treatments, newest first
// (at most 1000: years of switches).
func (s *Store) ProfileSwitches() ([][]byte, error) {
	return s.SearchDocs("treatments", Search{
		Filters: []Filter{{Field: "eventType", Op: "eq", Value: "Profile Switch"}},
		Sort:    "date", Desc: true, Limit: 1000,
	})
}

// quarterMS is a quarter hour in milliseconds. Every time zone's offset from
// UTC is a whole number of quarter hours, so a quarter never spans two local days.
const quarterMS = 15 * 60 * 1000

// DataQuarters returns the start (epoch ms) of every quarter hour with a valid
// reading, treatment or device status, oldest first: what the date chooser
// needs to know which days have data, without reading every document.
func (s *Store) DataQuarters() ([]int64, error) {
	rows, err := s.db.Query(`SELECT DISTINCT date / ? * ? AS q FROM docs
		WHERE collection IN ('entries', 'treatments', 'devicestatus') AND is_valid = 1 AND date IS NOT NULL
		ORDER BY q`, quarterMS, quarterMS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var q int64
		if err := rows.Scan(&q); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}
