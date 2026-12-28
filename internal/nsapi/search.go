package nsapi

// API v3 SEARCH (Nightscout lib/api3/generic/search).

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"sucrose/internal/auth"
	"sucrose/internal/nsdoc"
	"sucrose/internal/store"
)

// maxLimit is the largest page a search returns, and the default
// (Nightscout's API3_MAX_LIMIT).
const maxLimit = 1000

// reservedParams are query parameters that are not filters.
var reservedParams = map[string]bool{
	"token": true, "sort": true, "sort$desc": true, "limit": true, "skip": true, "fields": true, "now": true,
}

// filterParam splits "field$op" into field and op. Like Nightscout's
// /(.*)\$([a-zA-Z]+)/ it takes the last $ followed by letters.
var filterParam = regexp.MustCompile(`^(.*)\$([a-zA-Z]+)`)

var filterOps = map[string]bool{
	"eq": true, "ne": true, "gt": true, "gte": true, "lt": true, "lte": true, "in": true, "nin": true, "re": true,
}

var badFieldName = &nsdoc.Error{Status: http.StatusBadRequest, Message: "Bad field name"}

func badParam(message string) error {
	return &nsdoc.Error{Status: http.StatusBadRequest, Message: message}
}

// parseFilters reads the filters of a search query.
func parseFilters(query url.Values) ([]store.Filter, error) {
	// Map order is random in Go; sort the names so a query with two errors
	// always reports the same one.
	var names []string
	for name := range query {
		names = append(names, name)
	}
	sort.Strings(names)

	var filters []store.Filter
	for _, name := range names {
		if reservedParams[name] {
			continue
		}
		if name == "filter_parameters" {
			return nil, badParam("Parameter filter_parameters is not supported")
		}
		field, op := name, "eq"
		if m := filterParam.FindStringSubmatch(name); m != nil {
			field, op = m[1], m[2]
			if !filterOps[op] {
				return nil, badParam("Unsupported filter operator " + op)
			}
		}
		if !nsdoc.ValidFieldName(field) {
			return nil, badFieldName
		}

		value := nsdoc.FilterValue(field, query.Get(name)) // Get: the first value
		f := store.Filter{Field: field, Op: op, Value: value}
		switch op {
		case "in", "nin":
			f.Value = strings.Split(nsdoc.ValueText(value), "|")
		case "re":
			re, err := regexp.Compile(nsdoc.ValueText(value))
			if err != nil {
				return nil, badParam("Bad filter regex")
			}
			f.Value = re
		}
		filters = append(filters, f)
	}
	return filters, nil
}

// limitDigits is what Nightscout accepts as a limit: digits, maybe spaces.
var limitDigits = regexp.MustCompile(`^\s*\d+\s*$`)

// skipNumber is a non-negative decimal number; its whole part is the skip.
var skipNumber = regexp.MustCompile(`^\s*(\d+)(\.\d*)?\s*$`)

// parseSearch reads a whole search query.
func parseSearch(query url.Values) (store.Search, []string, error) {
	var q store.Search
	var err error
	if q.Filters, err = parseFilters(query); err != nil {
		return q, nil, err
	}

	asc, desc := query.Get("sort"), query.Get("sort$desc")
	switch {
	case asc != "" && desc != "":
		return q, nil, badParam("Parameters sort and sort_desc cannot be combined")
	case desc != "":
		q.Sort, q.Desc = desc, true
	default:
		q.Sort = asc
	}
	if q.Sort != "" && !nsdoc.ValidFieldName(q.Sort) {
		return q, nil, badFieldName
	}

	if q.Limit, err = parseLimit(query); err != nil {
		return q, nil, err
	}
	if s := query.Get("skip"); s != "" {
		m := skipNumber.FindStringSubmatch(s)
		if m == nil {
			return q, nil, badParam("Parameter skip out of tolerance")
		}
		if q.Skip, err = strconv.Atoi(m[1]); err != nil {
			return q, nil, badParam("Parameter skip out of tolerance")
		}
	}

	fields, err := parseFields(query)
	return q, fields, err
}

// parseLimit reads limit: 1 to maxLimit, maxLimit when not given.
func parseLimit(query url.Values) (int, error) {
	s := query.Get("limit")
	if s == "" {
		return maxLimit, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if !limitDigits.MatchString(s) || err != nil || n < 1 || n > maxLimit {
		return 0, badParam("Parameter limit out of tolerance")
	}
	return n, nil
}

// parseFields reads fields: nil for whole documents.
func parseFields(query url.Values) ([]string, error) {
	s := query.Get("fields")
	if s == "" || s == "_all" {
		return nil, nil
	}
	fields := strings.Split(s, ",")
	for _, f := range fields {
		if !nsdoc.ValidFieldName(f) {
			return nil, badFieldName
		}
	}
	return fields, nil
}

// projected returns the documents as JSON for a result list, cut down to
// fields when fields is not nil.
func projected(docs [][]byte, fields []string) ([]json.RawMessage, error) {
	// json.RawMessage is JSON that is sent as it is, without decoding.
	result := make([]json.RawMessage, 0, len(docs)) // not nil: an empty result is [], not null
	for _, d := range docs {
		if fields != nil {
			doc, err := nsdoc.Decode(bytes.NewReader(d))
			if err != nil {
				return nil, err
			}
			nsdoc.Project(doc, fields)
			if d, err = json.Marshal(doc); err != nil {
				return nil, err
			}
		}
		result = append(result, d)
	}
	return result, nil
}

// readPermission is the permission to read collection; settings may hold
// secrets, so reading them in bulk needs admin (as Nightscout).
func readPermission(col string) string {
	if col == "settings" {
		return "api:settings:admin"
	}
	return "api:" + col + ":read"
}

// search: GET /api/v3/{collection}.
func (a *api) search(w http.ResponseWriter, r *http.Request) {
	col := r.PathValue("collection")
	wantJSON := acceptsJSON(r.Header.Get("Accept"))
	if base, ext, found := strings.Cut(col, "."); found { // "entries.json"
		col = base
		wantJSON = strings.EqualFold(ext, "json")
	}
	if !knownCollection(w, col) {
		return
	}
	if !wantJSON {
		v3Error(w, http.StatusNotAcceptable, "Unsupported output format requested")
		return
	}

	c, ok := a.v3Caller(w, r)
	if !ok {
		return
	}
	perm := readPermission(col)
	if !auth.Permitted(c.permissions, perm) {
		writeDocError(w, missingPermission(perm))
		return
	}

	q, fields, err := parseSearch(r.URL.Query())
	if err != nil {
		writeDocError(w, err)
		return
	}
	docs, err := a.Docs.SearchDocs(col, q)
	if err != nil {
		internalError(w, err)
		return
	}

	result, err := projected(docs, fields)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Status int               `json:"status"`
		Result []json.RawMessage `json:"result"`
	}{http.StatusOK, result})
}
