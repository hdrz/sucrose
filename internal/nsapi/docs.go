package nsapi

// API v3 CREATE and READ (Nightscout lib/api3/generic/create, read).

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"sucrose/internal/auth"
	"sucrose/internal/nsdoc"
	"sucrose/internal/store"
)

// Docs is the document storage the API needs. *store.Store has these methods,
// so it can be passed as a Docs: in Go a type satisfies an interface just by
// having its methods, without declaring it.
type Docs interface {
	CreateDoc(collection string, doc map[string]any, subject string,
		check func(stored map[string]any) error) (store.SaveResult, error)
	GetDoc(collection, identifier string) (store.StoredDoc, error)
	SearchDocs(collection string, q store.Search) ([][]byte, error)
	PutDoc(collection string, doc map[string]any, subject string,
		check func(stored map[string]any) error) (store.SaveResult, error)
	PatchDoc(collection, identifier string, patch map[string]any, who string,
		check func(stored map[string]any) error) (store.SaveResult, error)
	DeleteDoc(collection, identifier, who string, permanent bool,
		check func(stored map[string]any) error) error
	HistoryDocs(collection string, since int64, inclusive bool, limit int) ([]store.StoredDoc, error)
	LastModified(collection string) (store.LastTimes, error)
}

// fallbackDateField is, per collection, the field that dates a doc without a
// date (Nightscout lib/api3/generic/setup.js).
var fallbackDateField = map[string]string{
	"devicestatus": "created_at",
	"entries":      "date",
	"food":         "created_at",
	"profile":      "created_at",
	"settings":     "",
	"treatments":   "created_at",
}

// maxBody is the largest request body accepted (a large profile is a few tens of KB).
const maxBody = 1 << 20 // 1 MB

// knownCollection answers 404 for anything but the six collections.
func knownCollection(w http.ResponseWriter, collection string) bool {
	if _, ok := fallbackDateField[collection]; !ok {
		v3Error(w, http.StatusNotFound, "Bad operation or collection")
		return false
	}
	return true
}

// v3Caller authenticates a v3 request and answers 401 (or 500) when that fails.
func (a *api) v3Caller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	c, err := a.authenticate(r)
	var authErr errAuth
	if errors.As(err, &authErr) {
		v3Error(w, http.StatusUnauthorized, authErr.message)
		return caller{}, false
	}
	if err != nil {
		internalError(w, err)
		return caller{}, false
	}
	return c, true
}

func missingPermission(permission string) error {
	return &nsdoc.Error{Status: http.StatusForbidden, Message: "Missing permission " + permission}
}

// create: POST /api/v3/{collection}. Inserts the doc (201), or replaces the
// stored doc with the same identifier (200, isDeduplication).
func (a *api) create(w http.ResponseWriter, r *http.Request) {
	col := r.PathValue("collection")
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

	// A POST may become an insert (needs create) or a replacement (needs
	// update); with neither permission, refuse before looking at the doc.
	createPerm, updatePerm := "api:"+col+":create", "api:"+col+":update"
	canCreate, canUpdate := auth.Permitted(c.permissions, createPerm), auth.Permitted(c.permissions, updatePerm)
	if !canCreate && !canUpdate {
		writeDocError(w, missingPermission(createPerm))
		return
	}

	nsdoc.NormalizeDate(doc, time.Local)
	nsdoc.ResolveIdentifier(doc)
	if err := nsdoc.ValidateCreate(doc); err != nil {
		writeDocError(w, err)
		return
	}

	// check runs inside the store's transaction: stored is nil for an insert.
	check := func(stored map[string]any) error {
		if stored == nil {
			if !canCreate {
				return missingPermission(createPerm)
			}
			return nil
		}
		if !canUpdate {
			return missingPermission(updatePerm)
		}
		return nsdoc.CheckReplace(doc, stored, fallbackDateField[col])
	}
	res, err := a.Docs.CreateDoc(col, doc, c.name, check)
	if err != nil {
		writeDocError(w, err)
		return
	}

	identifier := doc["identifier"].(string) // ValidateCreate made sure it is a string
	a.publishSaved(col, res)
	w.Header().Set("Last-Modified", time.UnixMilli(res.SrvModified).UTC().Format(http.TimeFormat))
	w.Header().Set("Location", "/api/v3/"+col+"/"+identifier)
	if res.Created {
		writeJSON(w, http.StatusCreated, struct {
			Status       int    `json:"status"`
			Identifier   string `json:"identifier"`
			LastModified int64  `json:"lastModified"`
		}{http.StatusCreated, identifier, res.SrvModified})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Status          int    `json:"status"`
		Identifier      string `json:"identifier"`
		IsDeduplication bool   `json:"isDeduplication"`
		LastModified    int64  `json:"lastModified"`
	}{http.StatusOK, identifier, true, res.SrvModified})
}

// readDoc reads the request body: one JSON object of at most maxBody bytes.
// Otherwise it answers 413 or 400 and returns false.
func readDoc(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		v3Error(w, http.StatusRequestEntityTooLarge, "Request body too large")
		return nil, false
	}
	doc, err := nsdoc.Decode(bytes.NewReader(body))
	if err != nil || len(doc) == 0 {
		v3Error(w, http.StatusBadRequest, nsdoc.ErrBadBody.Error())
		return nil, false
	}
	return doc, true
}

// publishSaved pushes an insert as create and a replacement as update, as
// Nightscout does.
func (a *api) publishSaved(col string, res store.SaveResult) {
	event := "update"
	if res.Created {
		event = "create"
	}
	a.publish(event, col, res.JSON, "")
}

// writeDocError answers an *nsdoc.Error with its status and message (only the
// status when it has no message, as Nightscout's 404, 410 and 412), and
// anything else with 500.
func writeDocError(w http.ResponseWriter, err error) {
	var docErr *nsdoc.Error
	if errors.As(err, &docErr) {
		if docErr.Message == "" {
			writeJSON(w, docErr.Status, map[string]int{"status": docErr.Status})
			return
		}
		v3Error(w, docErr.Status, docErr.Message)
		return
	}
	internalError(w, err)
}

// acceptsJSON tells whether an Accept header allows a JSON answer.
func acceptsJSON(accept string) bool {
	if strings.TrimSpace(accept) == "" {
		return true
	}
	for _, part := range strings.Split(accept, ",") {
		mediaType, _, _ := strings.Cut(part, ";") // drop parameters such as ";q=0.8"
		switch strings.ToLower(strings.TrimSpace(mediaType)) {
		case "*/*", "application/*", "application/json":
			return true
		}
	}
	return false
}

// read: GET /api/v3/{collection}/{identifier}.
func (a *api) read(w http.ResponseWriter, r *http.Request) {
	col := r.PathValue("collection")
	if !knownCollection(w, col) {
		return
	}
	// Nightscout turns an extension into an Accept header: ".json" is fine,
	// any other is refused.
	identifier := r.PathValue("identifier")
	wantJSON := acceptsJSON(r.Header.Get("Accept"))
	if base, ext, found := strings.Cut(identifier, "."); found {
		identifier = base
		wantJSON = strings.EqualFold(ext, "json")
	}
	if !wantJSON {
		v3Error(w, http.StatusNotAcceptable, "Unsupported output format requested")
		return
	}

	c, ok := a.v3Caller(w, r)
	if !ok {
		return
	}
	if perm := "api:" + col + ":read"; !auth.Permitted(c.permissions, perm) {
		writeDocError(w, missingPermission(perm))
		return
	}

	d, err := a.Docs.GetDoc(col, identifier)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]int{"status": http.StatusNotFound})
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	if !d.Valid {
		writeJSON(w, http.StatusGone, map[string]int{"status": http.StatusGone})
		return
	}

	modified := time.UnixMilli(d.SrvModified).UTC()
	w.Header().Set("Last-Modified", modified.Format(http.TimeFormat))
	// Compared in whole seconds: HTTP dates have no milliseconds.
	if since, err := http.ParseTime(r.Header.Get("If-Modified-Since")); err == nil &&
		!modified.Truncate(time.Second).After(since) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Status int             `json:"status"`
		Result json.RawMessage `json:"result"` // the stored JSON, sent as it is
	}{http.StatusOK, d.JSON})
}
