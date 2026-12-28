package nsapi

// API v3 UPDATE (PUT), PATCH, DELETE, HISTORY and lastModified (Nightscout
// lib/api3/generic/{update,patch,delete,history}, specific/lastModified.js).

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"sucrose/internal/auth"
	"sucrose/internal/nsdoc"
	"sucrose/internal/store"
)

// statusOnly errors are answered with {"status": N} and no message.
var (
	errNotFound = &nsdoc.Error{Status: http.StatusNotFound}
	errGone     = &nsdoc.Error{Status: http.StatusGone}
	errChanged  = &nsdoc.Error{Status: http.StatusPreconditionFailed}
)

// parseHTTPTime reads a date header the way JavaScript's new Date() mostly
// does: an HTTP date, or ISO 8601.
func parseHTTPTime(s string) (time.Time, bool) {
	if t, err := http.ParseTime(s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// checkCurrent refuses a change to a deleted doc (410) and, when the request
// has If-Unmodified-Since, to a doc changed after that time (412). Times are
// compared in whole seconds: HTTP dates have no milliseconds.
func checkCurrent(r *http.Request, stored map[string]any) error {
	if stored["isValid"] == false {
		return errGone
	}
	since, ok := parseHTTPTime(r.Header.Get("If-Unmodified-Since"))
	if !ok {
		return nil
	}
	if modified, ok := msOf(stored["srvModified"]); ok && modified/1000 > since.UnixMilli()/1000 {
		return errChanged
	}
	return nil
}

// msOf reads a stored number of ms (stored docs are decoded with json.Number).
func msOf(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	return int64(f), err == nil
}

// setLastModified sets the Last-Modified header to ms.
func setLastModified(w http.ResponseWriter, ms int64) {
	w.Header().Set("Last-Modified", time.UnixMilli(ms).UTC().Format(http.TimeFormat))
}

// update: PUT /api/v3/{collection}/{identifier}. Inserts the doc (201) or
// replaces the stored one (200).
func (a *api) update(w http.ResponseWriter, r *http.Request) {
	col, identifier := r.PathValue("collection"), r.PathValue("identifier")
	if !knownCollection(w, col) {
		return
	}
	c, ok := a.v3Caller(w, r)
	if !ok {
		return
	}
	doc, ok := readDoc(w, r)
	if !ok {
		return
	}
	createPerm, updatePerm := "api:"+col+":create", "api:"+col+":update"
	canCreate, canUpdate := auth.Permitted(c.permissions, createPerm), auth.Permitted(c.permissions, updatePerm)
	if !canCreate && !canUpdate {
		writeDocError(w, missingPermission(updatePerm))
		return
	}

	nsdoc.NormalizeDate(doc, time.Local)
	doc["identifier"] = identifier // the URL wins over the body

	check := func(stored map[string]any) error {
		if stored == nil { // insert
			if !canCreate {
				return missingPermission(createPerm)
			}
			return nsdoc.ValidateCreate(doc)
		}
		if err := checkCurrent(r, stored); err != nil {
			return err
		}
		if !canUpdate {
			return missingPermission(updatePerm)
		}
		return nsdoc.CheckReplace(doc, stored, fallbackDateField[col])
	}
	res, err := a.Docs.PutDoc(col, doc, c.name, check)
	if err != nil {
		writeDocError(w, err)
		return
	}
	a.publishSaved(col, res)

	setLastModified(w, res.SrvModified)
	if res.Created {
		w.Header().Set("Location", "/api/v3/"+col+"/"+identifier)
		writeJSON(w, http.StatusCreated, struct {
			Status       int    `json:"status"`
			Identifier   string `json:"identifier"`
			LastModified int64  `json:"lastModified"`
		}{http.StatusCreated, identifier, res.SrvModified})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Status       int   `json:"status"`
		LastModified int64 `json:"lastModified"`
	}{http.StatusOK, res.SrvModified})
}

// patch: PATCH /api/v3/{collection}/{identifier}. Sets the fields sent.
func (a *api) patch(w http.ResponseWriter, r *http.Request) {
	col, identifier := r.PathValue("collection"), r.PathValue("identifier")
	if !knownCollection(w, col) {
		return
	}
	c, ok := a.v3Caller(w, r)
	if !ok {
		return
	}
	patch, ok := readDoc(w, r)
	if !ok {
		return
	}
	if perm := "api:" + col + ":update"; !auth.Permitted(c.permissions, perm) {
		writeDocError(w, missingPermission(perm))
		return
	}

	check := func(stored map[string]any) error {
		if err := checkCurrent(r, stored); err != nil {
			return err
		}
		return nsdoc.CheckPatch(patch, stored, fallbackDateField[col])
	}
	res, err := a.Docs.PatchDoc(col, identifier, patch, c.name, check)
	if errors.Is(err, store.ErrNotFound) {
		err = errNotFound
	}
	if err != nil {
		writeDocError(w, err)
		return
	}
	a.publish("update", col, res.JSON, "") // the merged document, as Nightscout
	setLastModified(w, res.SrvModified)
	writeJSON(w, http.StatusOK, map[string]int{"status": http.StatusOK})
}

// remove: DELETE /api/v3/{collection}/{identifier}[?permanent=true].
func (a *api) remove(w http.ResponseWriter, r *http.Request) {
	col, identifier := r.PathValue("collection"), r.PathValue("identifier")
	if !knownCollection(w, col) {
		return
	}
	c, ok := a.v3Caller(w, r)
	if !ok {
		return
	}
	if perm := "api:" + col + ":delete"; !auth.Permitted(c.permissions, perm) {
		writeDocError(w, missingPermission(perm))
		return
	}

	permanent := r.URL.Query().Get("permanent") == "true"
	check := func(stored map[string]any) error {
		if stored["isReadOnly"] == true || stored["readOnly"] == true || stored["readonly"] == true {
			return &nsdoc.Error{Status: http.StatusUnprocessableEntity, Message: "Trying to modify read-only document"}
		}
		return nil
	}
	err := a.Docs.DeleteDoc(col, identifier, c.name, permanent, check)
	if errors.Is(err, store.ErrNotFound) {
		err = errNotFound
	}
	if err != nil {
		writeDocError(w, err)
		return
	}
	a.publish("delete", col, nil, identifier)
	writeJSON(w, http.StatusOK, map[string]int{"status": http.StatusOK})
}

// history: GET /api/v3/{collection}/history[/{lastModified}]. The changes
// after the time in the URL, or at or after the Last-Modified header.
func (a *api) history(w http.ResponseWriter, r *http.Request) {
	col := r.PathValue("collection")
	if !knownCollection(w, col) {
		return
	}
	if !acceptsJSON(r.Header.Get("Accept")) {
		v3Error(w, http.StatusNotAcceptable, "Unsupported output format requested")
		return
	}
	c, ok := a.v3Caller(w, r)
	if !ok {
		return
	}
	if perm := readPermission(col); !auth.Permitted(c.permissions, perm) {
		writeDocError(w, missingPermission(perm))
		return
	}

	badTime := badParam("Bad or missing Last-Modified header/parameter")
	var since int64
	inclusive := false
	if param := r.PathValue("lastModified"); param != "" {
		ms, ok := nsdoc.FilterValue("srvModified", param).(int64) // a date or ms (or s)
		if !ok {
			writeDocError(w, badTime)
			return
		}
		since = ms
	} else {
		t, ok := parseHTTPTime(r.Header.Get("Last-Modified"))
		if !ok {
			writeDocError(w, badTime)
			return
		}
		since, inclusive = t.UnixMilli()/1000*1000, true // whole seconds
	}
	limit, err := parseLimit(r.URL.Query())
	if err != nil {
		writeDocError(w, err)
		return
	}
	fields, err := parseFields(r.URL.Query())
	if err != nil {
		writeDocError(w, err)
		return
	}

	docs, err := a.Docs.HistoryDocs(col, since, inclusive, limit)
	if err != nil {
		internalError(w, err)
		return
	}
	raw := make([][]byte, len(docs))
	var newest int64
	for i, d := range docs {
		raw[i] = d.JSON
		newest = max(newest, d.SrvModified) // max: built into Go since 1.21
	}
	result, err := projected(raw, fields)
	if err != nil {
		internalError(w, err)
		return
	}
	if len(docs) > 0 {
		setLastModified(w, newest)
		w.Header().Set("ETag", `W/"`+strconv.FormatInt(newest, 10)+`"`)
	}
	writeJSON(w, http.StatusOK, struct {
		Status int               `json:"status"`
		Result []json.RawMessage `json:"result"`
	}{http.StatusOK, result})
}

// lastModified: GET /api/v3/lastModified. Per readable collection, the time of
// its newest change or newest dated doc.
func (a *api) lastModified(w http.ResponseWriter, r *http.Request) {
	c, ok := a.v3Caller(w, r)
	if !ok {
		return
	}
	out := map[string]int64{}
	for _, col := range collections {
		if !auth.Permitted(c.permissions, "api:"+col+":read") {
			continue
		}
		lt, err := a.Docs.LastModified(col)
		if err != nil {
			internalError(w, err)
			return
		}
		newest := lt.SrvModified
		switch fallbackDateField[col] {
		case "date":
			newest = max(newest, lt.Date)
		case "created_at":
			if t, err := time.Parse(time.RFC3339Nano, lt.CreatedAt); err == nil {
				newest = max(newest, t.UnixMilli())
			}
		}
		if newest != 0 {
			out[col] = newest
		}
	}
	type info struct {
		SrvDate     int64            `json:"srvDate"`
		Collections map[string]int64 `json:"collections"`
	}
	writeJSON(w, http.StatusOK, struct {
		Status int  `json:"status"`
		Result info `json:"result"`
	}{http.StatusOK, info{a.Now().UnixMilli(), out}})
}
