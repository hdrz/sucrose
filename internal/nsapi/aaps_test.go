package nsapi_test

// The AAPS compatibility check (docs/design.md): AAPS-shaped documents of
// every collection (testdata/aaps, our own data modeled on AAPS's upload code)
// go through the calls AAPS makes, and every field must come back as sent.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
)

// fixtures reads testdata/aaps/<collection>.json: a list of documents, each
// kept as its exact JSON text.
func fixtures(t *testing.T, collection string) []json.RawMessage {
	t.Helper()
	b, err := os.ReadFile("testdata/aaps/" + collection + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var docs []json.RawMessage
	if err := json.Unmarshal(b, &docs); err != nil {
		t.Fatalf("%s.json: %v", collection, err)
	}
	return docs
}

// canon re-encodes JSON with sorted keys and numbers as written, so two texts
// compare equal when they hold the same values (4.0 stays 4.0, not 4).
func canon(t *testing.T, raw []byte) string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("canon %s: %v", raw, err)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// fields splits a JSON object into its fields.
func fields(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("fields %s: %v", raw, err)
	}
	return m
}

// sameFields reports every field of sent that got differs in.
func sameFields(t *testing.T, what string, sent, got []byte) {
	t.Helper()
	g := fields(t, got)
	for k, v := range fields(t, sent) {
		if gv, ok := g[k]; !ok {
			t.Errorf("%s: field %s missing", what, k)
		} else if canon(t, v) != canon(t, gv) {
			t.Errorf("%s: field %s = %s, sent %s", what, k, gv, v)
		}
	}
}

// resultOf returns the raw "result" of a v3 answer.
func resultOf(t *testing.T, raw []byte) json.RawMessage {
	t.Helper()
	return fields(t, raw)["result"]
}

func TestAAPSReplay(t *testing.T) {
	h, _ := newAPI(t)
	phone := jwtFor(t, h, uploaderToken)
	parent := jwtFor(t, h, followerToken)

	cols := []string{"entries", "treatments", "devicestatus", "profile", "food", "settings"}
	ids := map[string][]string{}       // identifiers per collection, in upload order
	firstChange := map[string]int64{}  // srvModified of each collection's first upload
	sentByID := map[string][]byte{}    // collection/identifier → the JSON sent

	// 1. Upload as AAPS does: POST, then the same POST again (a retry) is a deduplication.
	for _, col := range cols {
		for i, doc := range fixtures(t, col) {
			w := send(t, h, "POST", "/api/v3/"+col, phone, string(doc))
			if w.Code != 201 {
				t.Fatalf("%s #%d: create %d %s", col, i, w.Code, w.Body)
			}
			body := jsonOf(t, w)
			id := body["identifier"].(string)
			if given, ok := fields(t, doc)["identifier"]; ok && canon(t, given) != strconv.Quote(id) {
				t.Errorf("%s #%d: identifier %s became %s", col, i, given, id)
			}
			if i == 0 {
				firstChange[col] = int64(body["lastModified"].(float64))
			}
			ids[col] = append(ids[col], id)
			sentByID[col+"/"+id] = doc

			if w := send(t, h, "POST", "/api/v3/"+col, phone, string(doc)); w.Code != 200 || jsonOf(t, w)["isDeduplication"] != true {
				t.Errorf("%s #%d: retry %d %s", col, i, w.Code, w.Body)
			}
		}
	}

	// 2. A follower reads each one back: every field as sent.
	for _, col := range cols {
		for _, id := range ids[col] {
			w := send(t, h, "GET", "/api/v3/"+col+"/"+id, parent, "")
			if w.Code != 200 {
				t.Fatalf("%s/%s: read %d %s", col, id, w.Code, w.Body)
			}
			sameFields(t, col+"/"+id, sentByID[col+"/"+id], resultOf(t, w.Body.Bytes()))
		}
	}

	// 3. The searches AAPS makes.
	searches := []struct {
		path string
		want int
	}{
		{"/api/v3/entries?sort$desc=date&type=sgv", 3},
		{"/api/v3/entries?sort=date&date$gt=1766577600000&limit=500", 3},
		{"/api/v3/treatments?sort=created_at&created_at$gt=2025-12-24T12:00:00.000Z&limit=500", len(ids["treatments"]) - 1},
		{"/api/v3/profile?sort$desc=date&limit=1", 1},
		{"/api/v3/food?limit=500", 1},
		{"/api/v3/settings?limit=100", 2},
	}
	for _, s := range searches {
		w := send(t, h, "GET", s.path, parent, "")
		var list []json.RawMessage
		json.Unmarshal(resultOf(t, w.Body.Bytes()), &list)
		if w.Code != 200 || len(list) != s.want {
			t.Errorf("%s: %d, %d docs, want %d", s.path, w.Code, len(list), s.want)
		}
	}
	w := send(t, h, "GET", "/api/v3/profile?sort$desc=date&limit=1", parent, "")
	var last []json.RawMessage
	json.Unmarshal(resultOf(t, w.Body.Bytes()), &last)
	sameFields(t, "last profile", fixtures(t, "profile")[1], last[0])

	// 4. History from just before each collection's first upload: everything.
	for _, col := range cols {
		w := send(t, h, "GET", "/api/v3/"+col+"/history/"+strconv.FormatInt(firstChange[col]-1, 10)+"?limit=1000", parent, "")
		var list []json.RawMessage
		json.Unmarshal(resultOf(t, w.Body.Bytes()), &list)
		if w.Code != 200 || len(list) != len(ids[col]) || !strings.HasPrefix(w.Header().Get("ETag"), `W/"`) {
			t.Errorf("%s history: %d, %d docs (want %d), ETag %q", col, w.Code, len(list), len(ids[col]), w.Header().Get("ETag"))
		}
	}

	// 5. lastModified lists all six collections.
	w = send(t, h, "GET", "/api/v3/lastModified", parent, "")
	lm := fields(t, resultOf(t, w.Body.Bytes()))
	if got := fields(t, lm["collections"]); len(got) != 6 {
		t.Errorf("lastModified collections: %s", lm["collections"])
	}

	// 6. AAPS edits the meal bolus: PATCH with everything but date and utcOffset.
	meal := ids["treatments"][1]
	edit := fields(t, sentByID["treatments/"+meal])
	delete(edit, "date")
	delete(edit, "utcOffset")
	edit["identifier"] = json.RawMessage(strconv.Quote(meal))
	edit["carbs"] = json.RawMessage("50.0")
	patch, _ := json.Marshal(edit)
	if w := send(t, h, "PATCH", "/api/v3/treatments/"+meal, phone, string(patch)); w.Code != 200 {
		t.Fatalf("patch: %d %s", w.Code, w.Body)
	}
	w = send(t, h, "GET", "/api/v3/treatments/"+meal, parent, "")
	sameFields(t, "patched meal", patch, resultOf(t, w.Body.Bytes()))

	// 7. AAPS invalidates the note: DELETE; the follower sees it in history.
	note := ids["treatments"][8]
	since := strconv.FormatInt(int64(jsonOf(t, send(t, h, "GET", "/api/v3/treatments/"+meal, parent, ""))["result"].(map[string]any)["srvModified"].(float64)), 10)
	if w := send(t, h, "DELETE", "/api/v3/treatments/"+note, phone, ""); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	w = send(t, h, "GET", "/api/v3/treatments/history/"+since, parent, "")
	var changed []map[string]any
	json.Unmarshal(resultOf(t, w.Body.Bytes()), &changed)
	if len(changed) != 1 || changed[0]["identifier"] != note || changed[0]["isValid"] != false {
		t.Errorf("history after delete: %s", w.Body)
	}

	// 8. Settings as client control uses them: PUT replaces, permanent DELETE removes, 404 after.
	cmd := ids["settings"][1]
	if w := send(t, h, "PUT", "/api/v3/settings/"+cmd, parent, string(sentByID["settings/"+cmd])); w.Code != 200 {
		t.Errorf("settings PUT: %d %s", w.Code, w.Body)
	}
	if w := send(t, h, "DELETE", "/api/v3/settings/"+cmd+"?permanent=true", phone, ""); w.Code != 200 {
		t.Errorf("settings permanent delete: %d %s", w.Code, w.Body)
	}
	if w := send(t, h, "GET", "/api/v3/settings/"+cmd, parent, ""); w.Code != http.StatusNotFound {
		t.Errorf("settings read after delete: %d", w.Code)
	}
}
