package nsdoc

// Search rules (Nightscout lib/api3/generic/search/input.js and
// lib/api3/shared/fieldsProjector.js).

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// fieldName is a field name sucrose accepts in filters, sort and fields:
// parts of letters, digits and underscores, joined by dots.
var fieldName = regexp.MustCompile(`^[A-Za-z0-9_]+(\.[A-Za-z0-9_]+)*$`)

// ValidFieldName tells whether name may be used in a search.
func ValidFieldName(name string) bool {
	return fieldName.MatchString(name)
}

// decimal is a decimal number as JavaScript's Number() reads it.
var decimal = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$`)

// radixInteger is a 0x / 0o / 0b integer, which Number() also accepts.
var radixInteger = regexp.MustCompile(`^0([xX][0-9a-fA-F]+|[oO][0-7]+|[bB][01]+)$`)

// numberInString is Nightscout's isNumberInString followed by parseFloat:
// the number in s, when s is nothing but a finite number.
func numberInString(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if radixInteger.MatchString(s) {
		return 0, true // parseFloat("0x10") reads the "0" and stops
	}
	if !decimal.MatchString(s) {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// FilterValue converts the text of a filter value as Nightscout does: a number
// becomes a float64, "true" and "false" become bools, text in single quotes
// loses the quotes. For date, srvModified and srvCreated a usable date becomes
// ms (int64); for created_at it becomes an ISO string in UTC.
func FilterValue(field, raw string) any {
	var v any = raw
	if f, ok := numberInString(raw); ok {
		v = f
	}
	switch v {
	case "true":
		v = true
	case "false":
		v = false
	}
	if s, ok := v.(string); ok && len(s) >= 2 && strings.HasPrefix(s, "'") && strings.HasSuffix(s, "'") {
		v = s[1 : len(s)-1]
	}

	switch field {
	case "date", "srvModified", "srvCreated":
		if ms, _, ok := parseTime(v, time.UTC); ok {
			return ms
		}
	case "created_at":
		if ms, _, ok := parseTime(v, time.UTC); ok {
			return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
		}
	}
	return v
}

// Project removes from doc everything that fields does not name. A field
// names a key (the whole value is kept) or a dotted path below one (only
// that path is kept). Arrays are pruned item by item.
func Project(doc map[string]any, fields []string) {
	prune(doc, fields)
}

func prune(value any, fields []string) {
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			prune(item, fields)
		}
	case map[string]any:
		for key, sub := range v { // deleting during range is allowed in Go
			if contains(fields, key) {
				continue
			}
			var below []string
			for _, f := range fields {
				if rest, ok := strings.CutPrefix(f, key+"."); ok {
					below = append(below, rest)
				}
			}
			if len(below) == 0 || !isContainer(sub) {
				delete(v, key)
				continue
			}
			prune(sub, below)
		}
	}
}

func isContainer(v any) bool {
	switch v.(type) {
	case map[string]any, []any:
		return true
	}
	return false
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// ValueText is JavaScript's String(v) for a value from FilterValue: Nightscout
// turns in, nin and re values back into text this way (120.0 → "120").
func ValueText(v any) string {
	return jsString(v, true)
}
