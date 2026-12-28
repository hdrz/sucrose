package nsapi

// The read-only API v1 subset xDrip+ follows (docs/design.md, "v1 read subset
// for xDrip+"; Nightscout lib/api/entries, treatments, devicestatus).

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sucrose/internal/auth"
	"sucrose/internal/nsdoc"
	"sucrose/internal/store"
)

// v1Collection is what differs between the three v1 collections.
type v1Collection struct {
	dateField     string          // the date the documents are found and sorted by
	filters       map[string]bool // fields allowed in find[...]
	defaultCount  int             // count when none is given
	countWithFind int             // count when none is given but a find is
}

var v1Collections = map[string]v1Collection{
	"entries":      {dateField: "date", filters: map[string]bool{"date": true, "type": true}, defaultCount: 10, countWithFind: 10},
	"treatments":   {dateField: "created_at", filters: map[string]bool{"created_at": true}, defaultCount: 100, countWithFind: 1000},
	"devicestatus": {dateField: "created_at", filters: map[string]bool{"created_at": true}, defaultCount: 10, countWithFind: 10},
}

const (
	isoMillis  = "2006-01-02T15:04:05.000Z" // how created_at is stored
	maxV1Count = 10000
	v1Window   = 4 * 24 * time.Hour // without a date filter, Nightscout returns only these last days
)

// findParam is find[field] or find[field][$op].
var findParam = regexp.MustCompile(`^find\[([A-Za-z0-9_]+)\](?:\[\$([a-z]+)\])?$`)

var v1Ops = map[string]bool{"gt": true, "gte": true, "lt": true, "lte": true}

func v1Unauthorized(w http.ResponseWriter) {
	writeJSON(w, http.StatusUnauthorized, map[string]any{
		"status": http.StatusUnauthorized, "message": "Unauthorized", "description": "Invalid/Missing"})
}

// v1Permissions checks the api-secret header: the SHA-1 hex of a subject's
// access token (that subject's permissions) or of the v1 secret (read only).
// It returns false when the header is missing or matches neither.
func (a *api) v1Permissions(r *http.Request) ([]string, bool, error) {
	given := strings.ToLower(strings.TrimSpace(r.Header.Get("api-secret")))
	if given == "" {
		return nil, false, nil
	}
	secret, set, err := a.V1Secret()
	if err != nil {
		return nil, false, err
	}
	// ConstantTimeCompare takes as long for any wrong value, so the time an
	// answer takes tells nothing about how close a guess was.
	if set && subtle.ConstantTimeCompare([]byte(given), []byte(secret)) == 1 {
		return []string{"api:*:read"}, true, nil
	}
	sub, err := a.SubjectBySHA1(given)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	perms, _ := auth.RolePermissions(sub.Role) // an unknown role has none
	return perms, true, nil
}

// v1Read: GET /api/v1/{entries|treatments|devicestatus}[.json].
func (a *api) v1Read(w http.ResponseWriter, r *http.Request) {
	name, _ := strings.CutSuffix(r.PathValue("collection"), ".json")
	col, known := v1Collections[name] // "entries.csv" and the like are not known
	if !known {
		http.NotFound(w, r)
		return
	}
	c, ok := a.guarded(w, r, "", false, func() (caller, error) {
		perms, ok, err := a.v1Permissions(r)
		if err != nil {
			return caller{}, err
		}
		if !ok { // a header that matches nothing is a guess; no header is not
			return caller{}, errAuth{"bad api-secret", r.Header.Get("api-secret") != ""}
		}
		return caller{permissions: perms}, nil
	}, func(errAuth) { v1Unauthorized(w) })
	if !ok {
		return
	}
	perms := c.permissions
	if perm := "api:" + name + ":read"; !auth.Permitted(perms, perm) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"status": http.StatusForbidden, "message": "Forbidden", "description": "Missing permission " + perm})
		return
	}

	q, err := a.parseV1Query(r, col)
	if err != nil {
		writeDocError(w, err)
		return
	}
	docs, err := a.Docs.SearchDocs(name, q)
	if err != nil {
		internalError(w, err)
		return
	}

	// Each document as stored, plus _id = its identifier (v1 clients need an
	// _id; sucrose has no MongoDB ids).
	out := make([]json.RawMessage, 0, len(docs))
	var newest int64
	for _, d := range docs {
		doc, err := nsdoc.Decode(bytes.NewReader(d))
		if err != nil {
			internalError(w, err)
			return
		}
		doc["_id"] = doc["identifier"]
		if date, ok := doc["date"].(json.Number); ok && name == "entries" {
			if n, err := date.Int64(); err == nil {
				newest = max(newest, n)
			}
		}
		b, err := json.Marshal(doc)
		if err != nil {
			internalError(w, err)
			return
		}
		out = append(out, b)
	}
	if newest > 0 {
		setLastModified(w, newest)
	}
	writeJSON(w, http.StatusOK, out)
}

// parseV1Query turns count and find[...] into a search, newest first.
func (a *api) parseV1Query(r *http.Request, col v1Collection) (store.Search, error) {
	query := r.URL.Query()
	q := store.Search{Sort: col.dateField, Desc: true}
	hasFind, hasDate := false, false

	for key, values := range query {
		m := findParam.FindStringSubmatch(key)
		if m == nil {
			if strings.HasPrefix(key, "find") {
				return q, badParam("Unsupported query " + key)
			}
			continue // count is read below; rr (a cache-buster) and the rest are ignored
		}
		hasFind = true
		field, op := m[1], m[2]
		if op == "" {
			op = "eq"
		}
		dateFilter := field == col.dateField
		if !col.filters[field] || (dateFilter && !v1Ops[op]) || (!dateFilter && op != "eq") {
			return q, badParam("Unsupported query " + key)
		}
		raw := values[0]
		var value any = raw
		switch field {
		case "date": // epoch ms, as xDrip+ sends it
			f, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				return q, badParam("Bad date in " + key)
			}
			value = int64(f)
		case "created_at":
			// FilterValue turns any date into the ISO form created_at is stored
			// in; anything else comes back unchanged and does not parse.
			iso, _ := nsdoc.FilterValue("created_at", raw).(string)
			if _, err := time.Parse(isoMillis, iso); err != nil {
				return q, badParam("Bad date in " + key)
			}
			value = iso
		}
		hasDate = hasDate || dateFilter
		q.Filters = append(q.Filters, store.Filter{Field: field, Op: op, Value: value})
	}

	if !hasDate { // Nightscout: only the last 4 days unless a date is asked for
		since := a.Now().Add(-v1Window)
		var value any = since.UnixMilli()
		if col.dateField == "created_at" {
			value = since.UTC().Format(isoMillis)
		}
		q.Filters = append(q.Filters, store.Filter{Field: col.dateField, Op: "gte", Value: value})
	}

	q.Limit = col.defaultCount
	if hasFind {
		q.Limit = col.countWithFind
	}
	if n, err := strconv.Atoi(strings.TrimSpace(query.Get("count"))); err == nil && n > 0 {
		q.Limit = min(n, maxV1Count)
	}
	return q, nil
}
