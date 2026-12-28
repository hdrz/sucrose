// Package nsdoc holds the rules for Nightscout API v3 documents, copied from
// Nightscout's source (lib/api3/shared/operationTools.js, dateTools.js,
// generic/collection.js, generic/update/validate.js): decoding, identifiers,
// date normalisation and validation. No HTTP, no SQL.
//
// A document is a map[string]any decoded from JSON. Numbers are json.Number
// (their exact text), so nothing a client sends is rounded.
package nsdoc

import (
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
)

// Error is a rule violation, with the HTTP status and message Nightscout gives.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

func badRequest(message string) error { return &Error{Status: 400, Message: message} }

// ErrBadBody is returned by Decode for anything but one JSON object.
var ErrBadBody = errors.New("Bad or missing request body")

// Decode reads exactly one JSON object from r.
func Decode(r io.Reader) (map[string]any, error) {
	dec := json.NewDecoder(r)
	dec.UseNumber() // keep numbers as their text (json.Number), not float64
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, ErrBadBody
	}
	// Nothing but white space may follow the object.
	if _, err := dec.Token(); err != io.EOF {
		return nil, ErrBadBody
	}
	return doc, nil
}

// MinTimestamp is 2000-01-01 in ms; earlier dates are refused.
const MinTimestamp = 946684800000

// number returns v as a float64 when it is a JSON number (or a number set by
// this package), like JavaScript's typeof v === 'number'.
func number(v any) (float64, bool) {
	switch n := v.(type) { // a type switch: n has the type of the matching case
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	}
	return 0, false
}

// truthy is JavaScript's truthiness: false, 0, "", null and missing are false.
func truthy(v any) bool {
	if v == nil {
		return false
	}
	if b, ok := v.(bool); ok {
		return b
	}
	if s, ok := v.(string); ok {
		return s != ""
	}
	if f, ok := number(v); ok {
		return f != 0 && !math.IsNaN(f)
	}
	return true // objects and arrays
}

// jsString is JavaScript's String(v) for the values a document field can hold.
// A missing field (nil from the map lookup with ok == false) is "undefined".
func jsString(v any, present bool) string {
	if !present {
		return "undefined"
	}
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case map[string]any:
		return "[object Object]"
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if e != nil {
				parts[i] = jsString(e, true)
			}
		}
		return strings.Join(parts, ",")
	}
	if f, ok := number(v); ok {
		return strconv.FormatFloat(f, 'f', -1, 64) // 1.0 → "1", as JavaScript
	}
	return fmt.Sprint(v)
}

// namespace is Nightscout's UUID namespace: the 16 bytes of "NightscoutRocks!".
var namespace = []byte("NightscoutRocks!")

// Identifier computes Nightscout's identifier for doc: the UUID v5 of
// device + "_" + date, plus "_" + eventType when eventType is set. A missing
// device gives "undefined", as in JavaScript.
func Identifier(doc map[string]any) string {
	device, hasDevice := doc["device"] // the second value tells whether the key exists
	date, hasDate := doc["date"]
	key := jsString(device, hasDevice) + "_" + jsString(date, hasDate)
	if truthy(doc["eventType"]) {
		key += "_" + jsString(doc["eventType"], true)
	}
	// UUID v5 (RFC 4122): SHA-1 of namespace + name, with version and variant bits set.
	h := sha1.New()
	h.Write(namespace)
	h.Write([]byte(key))
	u := h.Sum(nil)[:16]
	u[6] = u[6]&0x0f | 0x50
	u[8] = u[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

// ResolveIdentifier sets doc's identifier when it has none. A client's own
// identifier is kept, even when it differs from the computed one.
func ResolveIdentifier(doc map[string]any) {
	if !truthy(doc["identifier"]) {
		doc["identifier"] = Identifier(doc)
	}
}

// isoLayouts are the ISO 8601 forms accepted for a date string. A string
// without a zone is UTC.
var isoLayouts = []string{
	"2006-01-02T15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999Z0700",
	"2006-01-02T15:04:05.999999999Z07",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04Z07:00",
	"2006-01-02T15:04",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02",
}

// rfc2822Layouts are the RFC 2822 forms accepted for a date string.
var rfc2822Layouts = []string{
	time.RFC1123Z,
	time.RFC1123,
	"Mon, 2 Jan 2006 15:04:05 -0700",
	"2 Jan 2006 15:04:05 -0700",
}

// parseTime reads one date value as Nightscout's parseToMoment does. It returns
// the time in ms, the zone offset in minutes (from the string, or loc's for a
// number), and ok.
func parseTime(v any, loc *time.Location) (ms int64, offset int, ok bool) {
	if !truthy(v) {
		return 0, 0, false
	}
	if s, isString := v.(string); isString {
		if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			v = f // a number in a string counts as the number
		}
	}
	if f, isNumber := number(v); isNumber {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, 0, false
		}
		if f < MinTimestamp {
			f *= 1000 // too small for ms: seconds
		}
		if f < MinTimestamp || f > 8.64e15 {
			return 0, 0, false
		}
		ms = int64(math.Trunc(f))
		_, seconds := time.UnixMilli(ms).In(loc).Zone()
		return ms, seconds / 60, true
	}
	s, isString := v.(string)
	if !isString {
		return 0, 0, false
	}
	for _, layout := range append(isoLayouts, rfc2822Layouts...) {
		if t, err := time.Parse(layout, s); err == nil {
			if t.UnixMilli() < MinTimestamp {
				return 0, 0, false
			}
			_, seconds := t.Zone()
			return t.UnixMilli(), seconds / 60, true
		}
	}
	return 0, 0, false
}

// NormalizeDate turns doc's date (or, when that is unusable, its created_at)
// into date in ms and created_at as an ISO string in UTC, and sets utcOffset
// when it is missing. loc is the server's time zone, used for the offset of a
// numeric date. An unusable doc is left alone; ValidateCreate then refuses it.
func NormalizeDate(doc map[string]any, loc *time.Location) {
	for _, v := range []any{doc["date"], doc["created_at"]} {
		ms, offset, ok := parseTime(v, loc)
		if !ok {
			continue
		}
		doc["date"] = ms
		if _, has := doc["utcOffset"]; !has {
			doc["utcOffset"] = offset
		}
		doc["created_at"] = time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
		return
	}
}

// blank is Nightscout's isNullOrWhitespace for a value that must be a string.
func blank(v any) bool {
	s, ok := v.(string)
	return !ok || strings.TrimSpace(s) == ""
}

// validateCommon checks date, utcOffset and app. When patching, only the
// fields present in doc are checked.
func validateCommon(doc map[string]any, patching bool) error {
	check := func(field string) bool { // checked unless patching without the field
		_, has := doc[field]
		return !patching || has
	}
	if date, ok := number(doc["date"]); check("date") && (!ok || date <= MinTimestamp) {
		return badRequest("Bad or missing date field")
	}
	if off, ok := number(doc["utcOffset"]); check("utcOffset") && (!ok || off < -1440 || off > 1440) {
		return badRequest("Bad or missing utcOffset field")
	}
	if check("app") && blank(doc["app"]) {
		return badRequest("Bad or missing app field")
	}
	return nil
}

// ValidateCreate checks a document to be created (after NormalizeDate and
// ResolveIdentifier).
func ValidateCreate(doc map[string]any) error {
	if blank(doc["identifier"]) {
		return badRequest("Bad or missing identifier field")
	}
	return validateCommon(doc, false)
}

// immutable are the fields an update may not change.
var immutable = []string{"identifier", "date", "utcOffset", "eventType", "device", "app",
	"srvCreated", "subject", "srvModified", "modifiedBy", "isValid"}

// strictEqual is JavaScript's ===: numbers by value, strings and booleans by
// content, null equal to null, objects and arrays never equal.
func strictEqual(a, b any) bool {
	if fa, ok := number(a); ok {
		fb, ok := number(b)
		return ok && fa == fb
	}
	switch x := a.(type) {
	case nil:
		return b == nil
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	}
	return false
}

// sameAsStored tells whether value for field is no change to stored. Fields a
// stored doc lacks may be filled in once (Nightscout: records from API v1).
func sameAsStored(field string, value any, stored map[string]any, fallbackDateField string) bool {
	old, has := stored[field]
	if has {
		return strictEqual(value, old)
	}
	switch field {
	case "app", "device":
		return true
	case "isValid":
		return value == true
	case "date":
		if fallbackDateField == "" || fallbackDateField == "date" {
			return false
		}
		ms, _, ok := parseTime(stored[fallbackDateField], time.UTC)
		v, isNumber := number(value)
		return ok && isNumber && v == float64(ms)
	}
	return false
}

// CheckReplace checks doc before it replaces stored (PUT, or a POST with a
// stored identifier): read-only docs cannot be changed (422), immutable fields
// must keep their values (400), and doc must be valid. A deleted stored doc may
// be replaced by anything valid. fallbackDateField is the collection's date
// field when a doc has no date ("created_at" for treatments, "date" for
// entries, "" for settings).
func CheckReplace(doc, stored map[string]any, fallbackDateField string) error {
	return checkUpdate(doc, stored, fallbackDateField, false)
}

// CheckPatch checks the fields of a PATCH against stored, as CheckReplace, but
// validates only the fields the patch sets.
func CheckPatch(patch, stored map[string]any, fallbackDateField string) error {
	return checkUpdate(patch, stored, fallbackDateField, true)
}

func checkUpdate(doc, stored map[string]any, fallbackDateField string, patching bool) error {
	if stored["isReadOnly"] == true || stored["readOnly"] == true || stored["readonly"] == true {
		return &Error{Status: 422, Message: "Trying to modify read-only document"}
	}
	if stored["isValid"] != false {
		for _, field := range immutable {
			value, has := doc[field]
			if has && !sameAsStored(field, value, stored, fallbackDateField) {
				return badRequest("Field " + field + " cannot be modified by the client")
			}
		}
	}
	return validateCommon(doc, patching)
}
