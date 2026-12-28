package store_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"sucrose/internal/store"
)

// stored returns the doc as a map (numbers as float64).
func stored(t *testing.T, st *store.Store, collection, identifier string) (map[string]any, store.StoredDoc) {
	t.Helper()
	d, err := st.GetDoc(collection, identifier)
	if err != nil {
		t.Fatalf("GetDoc(%s): %v", identifier, err)
	}
	var m map[string]any
	if err := json.Unmarshal(d.JSON, &m); err != nil {
		t.Fatal(err)
	}
	return m, d
}

func TestPutDocInsertsOrReplacesAndAuditsAsUpdate(t *testing.T) {
	st, path := openTemp(t)
	res, err := st.PutDoc("settings", newDoc(t, `{"identifier":"s1","date":1766577600000,"v":1}`), "phone", allow)
	if err != nil || !res.Created {
		t.Fatalf("insert: %+v %v", res, err)
	}
	res2, err := st.PutDoc("settings", newDoc(t, `{"identifier":"s1","date":1766577600000,"v":2}`), "parent", allow)
	if err != nil || res2.Created || res2.SrvModified <= res.SrvModified {
		t.Fatalf("replace: %+v %v", res2, err)
	}
	m, _ := stored(t, st, "settings", "s1")
	if m["v"] != float64(2) || m["subject"] != "parent" || m["srvCreated"] != float64(res.SrvModified) {
		t.Errorf("after PUT: %v", m)
	}
	rows := auditRows(t, path)
	if len(rows) != 1 || rows[0].action != "doc.update" || rows[0].who != "parent" || !strings.Contains(rows[0].before, `"v":1`) {
		t.Errorf("audit = %+v; want one doc.update", rows)
	}
}

func TestPatchDocSetsTopLevelFields(t *testing.T) {
	st, path := openTemp(t)
	first, _ := st.CreateDoc("treatments", newDoc(t,
		`{"identifier":"t1","date":1766577600000,"carbs":45,"insulin":4.50,"boluscalc":{"a":1,"b":2},"notes":"x"}`), "phone", allow)

	var seen map[string]any
	check := func(s map[string]any) error { seen = s; return nil }
	res, err := st.PatchDoc("treatments", "t1", newDoc(t, `{"carbs":50,"boluscalc":{"a":3},"notes":null}`), "parent", check)
	if err != nil || res.SrvModified <= first.SrvModified {
		t.Fatalf("PatchDoc: %+v %v", res, err)
	}
	if seen["carbs"] != json.Number("45") {
		t.Errorf("check saw %v, want the stored doc", seen)
	}
	m, d := stored(t, st, "treatments", "t1")
	if m["carbs"] != float64(50) || m["boluscalc"].(map[string]any)["b"] != nil || m["notes"] != nil ||
		m["modifiedBy"] != "parent" || m["subject"] != "phone" || m["srvModified"] != float64(res.SrvModified) {
		t.Errorf("after PATCH: %s", d.JSON)
	}
	if _, has := m["notes"]; !has || !strings.Contains(string(d.JSON), `"insulin":4.50`) {
		t.Errorf("null must be stored, other fields kept exactly: %s", d.JSON)
	}
	rows := auditRows(t, path)
	if len(rows) != 1 || rows[0].action != "doc.patch" || rows[0].who != "parent" ||
		!strings.Contains(rows[0].before, `"carbs":45`) || !strings.Contains(rows[0].after, `"carbs":50`) {
		t.Errorf("audit = %+v", rows)
	}
}

func TestPatchDocMissingOrRefused(t *testing.T) {
	st, path := openTemp(t)
	if _, err := st.PatchDoc("treatments", "nope", newDoc(t, `{"a":1}`), "phone", allow); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
	st.CreateDoc("treatments", newDoc(t, `{"identifier":"t1","date":1,"carbs":45}`), "phone", allow)
	refuse := errors.New("no")
	if _, err := st.PatchDoc("treatments", "t1", newDoc(t, `{"carbs":1}`), "phone", func(map[string]any) error { return refuse }); !errors.Is(err, refuse) {
		t.Errorf("refused: %v", err)
	}
	if m, _ := stored(t, st, "treatments", "t1"); m["carbs"] != float64(45) || len(auditRows(t, path)) != 0 {
		t.Errorf("refused patch changed something: %v", m)
	}
}

func TestDeleteDocSoftThenAgainThenPermanent(t *testing.T) {
	st, path := openTemp(t)
	first, _ := st.CreateDoc("treatments", newDoc(t, `{"identifier":"t1","date":1,"carbs":45}`), "phone", allow)

	if err := st.DeleteDoc("treatments", "t1", "parent", false, allow); err != nil {
		t.Fatal(err)
	}
	m, d := stored(t, st, "treatments", "t1")
	if d.Valid || m["isValid"] != false || m["modifiedBy"] != "parent" || d.SrvModified <= first.SrvModified {
		t.Errorf("after soft delete: %+v %s", d, d.JSON)
	}
	if docs, _ := st.SearchDocs("treatments", store.Search{Limit: 10}); len(docs) != 0 {
		t.Error("search still finds a deleted doc")
	}

	// Again: still there, srvModified moves on.
	if err := st.DeleteDoc("treatments", "t1", "parent", false, allow); err != nil {
		t.Fatal(err)
	}
	if _, d2 := stored(t, st, "treatments", "t1"); d2.SrvModified <= d.SrvModified {
		t.Errorf("second delete: srvModified %d, before %d", d2.SrvModified, d.SrvModified)
	}

	if err := st.DeleteDoc("treatments", "t1", "phone", true, allow); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetDoc("treatments", "t1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("after permanent delete: %v", err)
	}
	if err := st.DeleteDoc("treatments", "t1", "phone", false, allow); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("delete of a missing doc: %v", err)
	}

	rows := auditRows(t, path)
	if len(rows) != 3 || rows[0].action != "doc.delete" || rows[1].action != "doc.delete" || rows[2].action != "doc.purge" ||
		rows[2].after != "" || !strings.Contains(rows[2].before, `"carbs":45`) || !strings.Contains(rows[0].after, `"isValid":false`) {
		t.Errorf("audit = %+v", rows)
	}
}

func TestDeleteDocCheckCanRefuse(t *testing.T) {
	st, _ := openTemp(t)
	st.CreateDoc("treatments", newDoc(t, `{"identifier":"t1","date":1}`), "phone", allow)
	refuse := errors.New("no")
	for _, permanent := range []bool{false, true} {
		if err := st.DeleteDoc("treatments", "t1", "phone", permanent, func(map[string]any) error { return refuse }); !errors.Is(err, refuse) {
			t.Errorf("permanent=%v: %v", permanent, err)
		}
	}
	if _, d := stored(t, st, "treatments", "t1"); !d.Valid {
		t.Error("refused delete deleted")
	}
}

func TestHistoryDocsIncludesDeletedInChangeOrder(t *testing.T) {
	st, _ := openTemp(t)
	a, _ := st.CreateDoc("entries", newDoc(t, `{"identifier":"a","date":3}`), "phone", allow)
	b, _ := st.CreateDoc("entries", newDoc(t, `{"identifier":"b","date":2}`), "phone", allow)
	st.CreateDoc("entries", newDoc(t, `{"identifier":"c","date":1}`), "phone", allow)
	st.DeleteDoc("entries", "a", "phone", false, allow) // a changes last
	st.CreateDoc("treatments", newDoc(t, `{"identifier":"t","date":1}`), "phone", allow)

	names := func(docs []store.StoredDoc) string {
		var out []string
		for _, d := range docs {
			var m map[string]any
			json.Unmarshal(d.JSON, &m)
			out = append(out, m["identifier"].(string))
		}
		return strings.Join(out, " ")
	}
	docs, err := st.HistoryDocs("entries", a.SrvModified, false, 10)
	if err != nil || names(docs) != "b c a" || docs[2].Valid {
		t.Errorf("after first write: %q %v", names(docs), err)
	}
	if docs, _ := st.HistoryDocs("entries", b.SrvModified, true, 10); names(docs) != "b c a" {
		t.Errorf("inclusive: %q", names(docs))
	}
	if docs, _ := st.HistoryDocs("entries", 0, false, 2); names(docs) != "b c" {
		t.Errorf("limit: %q", names(docs))
	}
	if docs, _ := st.HistoryDocs("entries", docs[len(docs)-1].SrvModified, false, 10); len(docs) != 0 {
		t.Errorf("after the last change: %q", names(docs))
	}
}

func TestLastModified(t *testing.T) {
	st, _ := openTemp(t)
	if lm, err := st.LastModified("entries"); err != nil || lm != (store.LastTimes{}) {
		t.Errorf("empty: %+v %v", lm, err)
	}
	st.CreateDoc("treatments", newDoc(t, `{"identifier":"t1","date":1766577600000,"created_at":"2025-12-24T12:00:00.000Z"}`), "phone", allow)
	res, _ := st.CreateDoc("treatments", newDoc(t, `{"identifier":"t2","date":1700000000000,"created_at":"2023-11-14T22:13:20.000Z"}`), "phone", allow)
	st.DeleteDoc("treatments", "t1", "phone", false, allow)
	lm, err := st.LastModified("treatments")
	if err != nil || lm.SrvModified <= res.SrvModified || lm.Date != 1766577600000 || lm.CreatedAt != "2025-12-24T12:00:00.000Z" {
		t.Errorf("LastModified = %+v, %v", lm, err)
	}
}

func TestWritesReturnTheStoredJSON(t *testing.T) {
	st, _ := openTemp(t)
	created, _ := st.CreateDoc("treatments", newDoc(t, `{"identifier":"t1","date":1,"carbs":45}`), "phone", allow)
	patched, _ := st.PatchDoc("treatments", "t1", newDoc(t, `{"carbs":50}`), "phone", allow)
	put, _ := st.PutDoc("treatments", newDoc(t, `{"identifier":"t1","date":1,"carbs":55}`), "phone", allow)
	for name, res := range map[string]store.SaveResult{"create": created, "patch": patched, "put": put} {
		var m map[string]any
		if err := json.Unmarshal(res.JSON, &m); err != nil || m["identifier"] != "t1" || m["srvModified"] != float64(res.SrvModified) {
			t.Errorf("%s: JSON %s", name, res.JSON)
		}
	}
	if m, d := stored(t, st, "treatments", "t1"); string(d.JSON) != string(put.JSON) || m["carbs"] != float64(55) {
		t.Errorf("last write's JSON %s differs from the stored %s", put.JSON, d.JSON)
	}
}
