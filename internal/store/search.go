package store

// SEARCH: documents matching filters, sorted, paged. The rules copy what
// Nightscout's MongoDB storage does (docs/design.md, "v3 search").

import (
	"fmt"
	"regexp"
	"strings"
)

// Filter is one search condition.
type Filter struct {
	Field string // a field name, dots for nested fields (checked by the caller)
	Op    string // eq ne gt gte lt lte in nin re
	// Value is float64, int64, bool or string for eq … lte; []string for in and
	// nin; *regexp.Regexp for re.
	Value any
}

// Search says what SearchDocs returns.
type Search struct {
	Filters []Filter
	Sort    string // field to sort by first; "" for none
	Desc    bool   // sort descending
	Limit   int    // at most this many docs (the caller checks 1–1000)
	Skip    int    // leave out this many first
}

// columnFor returns the column that holds a copy of field when its stored
// value has the type of value, or "" when the JSON must be read. The copies
// are made by columnsOf: a column is NULL exactly when the field is missing
// or of another type, so it matches like the JSON would.
func columnFor(field string, value any) string {
	switch value.(type) {
	case int64, float64:
		switch field {
		case "date":
			return "date"
		case "srvModified":
			return "srv_modified"
		case "srvCreated":
			return "srv_created"
		}
	case string:
		switch field {
		case "identifier":
			return "identifier"
		case "created_at":
			return "created_at"
		case "type":
			return "type"
		case "eventType":
			return "event_type"
		}
	}
	return ""
}

// jsonPath turns a dotted field name into an SQLite JSON path: a.b → $."a"."b".
// The name was checked to hold only letters, digits, _ and dots.
func jsonPath(field string) string {
	return `$."` + strings.ReplaceAll(field, ".", `"."`) + `"`
}

// sqlOps maps comparison operators to SQL.
var sqlOps = map[string]string{"eq": "=", "ne": "=", "gt": ">", "gte": ">=", "lt": "<", "lte": "<="}

// condition returns the SQL for one filter (other than re) and its parameters.
// As in MongoDB a value only matches stored values of its own type (numbers,
// text, booleans), and ne / nin are the exact negation of eq / in, so they
// also match documents without the field.
func condition(f Filter) (string, []any, error) {
	var sql string
	var args []any

	switch f.Op {
	case "in", "nin":
		values, ok := f.Value.([]string)
		if !ok || len(values) == 0 {
			return "", nil, fmt.Errorf("filter %s: want a list of text", f.Field)
		}
		marks := strings.TrimSuffix(strings.Repeat("?, ", len(values)), ", ")
		if col := columnFor(f.Field, ""); col != "" {
			sql = col + " IN (" + marks + ")"
		} else {
			path := jsonPath(f.Field)
			sql = "json_type(doc, ?) = 'text' AND json_extract(doc, ?) IN (" + marks + ")"
			args = append(args, path, path)
		}
		for _, v := range values {
			args = append(args, v)
		}

	case "eq", "ne", "gt", "gte", "lt", "lte":
		value := f.Value
		var types string
		switch v := value.(type) {
		case int64, float64:
			types = "IN ('integer', 'real')"
		case string:
			types = "= 'text'"
		case bool:
			types = "IN ('true', 'false')"
			value = 0 // json_extract gives 0 or 1 for a boolean
			if v {
				value = 1
			}
		default:
			return "", nil, fmt.Errorf("filter %s: unsupported value %T", f.Field, f.Value)
		}
		if col := columnFor(f.Field, f.Value); col != "" {
			sql = col + " " + sqlOps[f.Op] + " ?"
		} else {
			path := jsonPath(f.Field)
			sql = "json_type(doc, ?) " + types + " AND json_extract(doc, ?) " + sqlOps[f.Op] + " ?"
			args = append(args, path, path)
		}
		args = append(args, value)

	default:
		return "", nil, fmt.Errorf("unsupported filter operator %q", f.Op)
	}

	// A missing field makes the condition NULL, which WHERE treats as false.
	// For ne and nin, ifnull turns it into a real false first, so that NOT
	// gives true. (Only there: around a plain column condition ifnull would
	// stop SQLite from using the column's index.)
	if f.Op == "ne" || f.Op == "nin" {
		sql = "NOT ifnull(" + sql + ", 0)"
	}
	return sql, args, nil
}

// sortTerms returns the ORDER BY terms for field. Values of different types
// sort as in MongoDB: missing or null, numbers, text, objects, arrays,
// booleans.
func sortTerms(field, dir string) (string, []any) {
	switch field {
	case "date", "identifier", "created_at": // always the right type in stored docs
		return field + dir, nil
	case "srvModified":
		return "srv_modified" + dir, nil
	case "srvCreated":
		return "srv_created" + dir, nil
	}
	path := jsonPath(field)
	return `CASE json_type(doc, ?)
		WHEN 'integer' THEN 1 WHEN 'real' THEN 1 WHEN 'text' THEN 2
		WHEN 'object' THEN 3 WHEN 'array' THEN 4 WHEN 'true' THEN 5 WHEN 'false' THEN 5
		ELSE 0 END` + dir + ", json_extract(doc, ?)" + dir, []any{path, path}
}

// SearchDocs returns the valid (not deleted) documents of collection that
// match q, as stored.
func (s *Store) SearchDocs(collection string, q Search) ([][]byte, error) {
	query := "SELECT doc"
	var args []any

	// A regular expression cannot run inside SQLite, so the value of each re
	// field is selected too and matched here; limit and skip are then applied
	// here as well.
	var regexes []*regexp.Regexp
	for _, f := range q.Filters {
		if f.Op != "re" {
			continue
		}
		re, ok := f.Value.(*regexp.Regexp)
		if !ok {
			return nil, fmt.Errorf("filter %s: want a regular expression", f.Field)
		}
		path := jsonPath(f.Field)
		query += ", ifnull(json_type(doc, ?) = 'text', 0), json_extract(doc, ?)"
		args = append(args, path, path)
		regexes = append(regexes, re)
	}

	// Without table statistics SQLite may pick the wrong index when sorting by
	// date and then sort the whole collection; name the index for that case.
	query += " FROM docs"
	switch q.Sort {
	case "date":
		query += " INDEXED BY docs_date"
	case "srvModified":
		query += " INDEXED BY docs_modified"
	}
	query += " WHERE collection = ? AND is_valid = 1"
	args = append(args, collection)
	for _, f := range q.Filters {
		if f.Op == "re" {
			continue
		}
		sql, more, err := condition(f)
		if err != nil {
			return nil, err
		}
		query += " AND " + sql
		args = append(args, more...)
	}

	dir := " ASC"
	if q.Desc {
		dir = " DESC"
	}
	var order []string
	if q.Sort != "" {
		term, more := sortTerms(q.Sort, dir)
		order = append(order, term)
		args = append(args, more...)
	}
	// Ties are broken as Nightscout does, then by storage order, so that
	// paging with skip never repeats or misses a document.
	order = append(order, "identifier"+dir, "created_at"+dir, "date"+dir, "id"+dir)
	query += " ORDER BY " + strings.Join(order, ", ")

	if len(regexes) == 0 {
		query += " LIMIT ? OFFSET ?"
		args = append(args, q.Limit, q.Skip)
	}

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() // defer: runs when the function returns, whichever way

	var out [][]byte
	skipped := 0
	for rows.Next() {
		var doc string
		dest := []any{&doc}
		texts := make([]bool, len(regexes))
		values := make([]any, len(regexes))
		for i := range regexes {
			dest = append(dest, &texts[i], &values[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		if !matchAll(regexes, texts, values) {
			continue
		}
		if len(regexes) > 0 {
			if skipped < q.Skip {
				skipped++
				continue
			}
			if len(out) >= q.Limit {
				break
			}
		}
		out = append(out, []byte(doc))
	}
	return out, rows.Err()
}

// matchAll tells whether each regex matches its value; only text values can.
func matchAll(regexes []*regexp.Regexp, texts []bool, values []any) bool {
	for i, re := range regexes {
		s, isString := values[i].(string)
		if !texts[i] || !isString || !re.MatchString(s) {
			return false
		}
	}
	return true
}
