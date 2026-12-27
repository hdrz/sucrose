package store_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"sucrose/internal/nsdoc"
	"sucrose/internal/store"
)

// newDoc decodes a JSON document as the API does.
func newDoc(t *testing.T, s string) map[string]any {
	t.Helper()
	d, err := nsdoc.Decode(strings.NewReader(s))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// allow is a replace check that accepts everything.
func allow(map[string]any) error { return nil }

func TestCreateThenGetDoc(t *testing.T) {
	st, _ := openTemp(t)
	d := newDoc(t, `{"identifier":"id-1","date":1766577600000,"created_at":"2025-12-24T12:00:00.000Z",
		"eventType":"Meal Bolus","carbs":45,"insulin":4.50,"app":"AAPS"}`)
	res, err := st.CreateDoc("treatments", d, "phone", allow)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Created || res.SrvModified == 0 {
		t.Errorf("result = %+v, want created with a srvModified", res)
	}

	got, err := st.GetDoc("treatments", "id-1")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Valid || got.SrvModified != res.SrvModified {
		t.Errorf("GetDoc = %+v", got)
	}
	var back map[string]any
	json.Unmarshal(got.JSON, &back)
	if back["subject"] != "phone" || back["srvModified"] != float64(res.SrvModified) ||
		back["srvCreated"] != float64(res.SrvModified) || back["eventType"] != "Meal Bolus" {
		t.Errorf("stored doc = %s", got.JSON)
	}
	if !strings.Contains(string(got.JSON), `"insulin":4.50`) {
		t.Errorf("stored doc %s lost the number's exact text", got.JSON)
	}

	if _, err := st.GetDoc("entries", "id-1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("other collection: err = %v, want ErrNotFound", err)
	}
}

func TestCreateDocSameIdentifierReplacesAndAudits(t *testing.T) {
	st, path := openTemp(t)
	first, err := st.CreateDoc("entries", newDoc(t, `{"identifier":"e1","date":1766577600000,"sgv":100,"type":"sgv"}`), "phone", allow)
	if err != nil {
		t.Fatal(err)
	}

	var seen map[string]any
	check := func(stored map[string]any) error { seen = stored; return nil }
	second, err := st.CreateDoc("entries", newDoc(t, `{"identifier":"e1","date":1766577600000,"sgv":101,"type":"sgv"}`), "xdrip", check)
	if err != nil {
		t.Fatal(err)
	}
	if second.Created || second.SrvModified <= first.SrvModified {
		t.Errorf("second = %+v, first = %+v; want a replace with a later srvModified", second, first)
	}
	if seen == nil || seen["sgv"] != json.Number("100") {
		t.Errorf("check saw %v, want the stored doc", seen)
	}

	got, _ := st.GetDoc("entries", "e1")
	var back map[string]any
	json.Unmarshal(got.JSON, &back)
	if back["sgv"] != float64(101) || back["srvCreated"] != float64(first.SrvModified) || back["subject"] != "xdrip" {
		t.Errorf("replaced doc = %s; want new sgv, first srvCreated, new subject", got.JSON)
	}

	rows := auditRows(t, path)
	if len(rows) != 1 || rows[0].action != "doc.replace" || rows[0].collection != "entries" ||
		rows[0].identifier != "e1" || rows[0].who != "xdrip" ||
		!strings.Contains(rows[0].before, `"sgv":100`) || !strings.Contains(rows[0].after, `"sgv":101`) {
		t.Errorf("audit rows = %+v; want one doc.replace with before and after (creates are not audited)", rows)
	}
}

func TestCreateDocCheckCanRefuse(t *testing.T) {
	st, path := openTemp(t)
	refuse := errors.New("no")

	// check(nil) is asked before an insert.
	var insertSaw = map[string]any{"marker": true}
	_, err := st.CreateDoc("entries", newDoc(t, `{"identifier":"e1","date":1766577600000}`), "phone",
		func(stored map[string]any) error { insertSaw = stored; return refuse })
	if !errors.Is(err, refuse) || insertSaw != nil {
		t.Fatalf("insert refused: err = %v, check saw %v; want the check's error and nil", err, insertSaw)
	}
	if _, err := st.GetDoc("entries", "e1"); !errors.Is(err, store.ErrNotFound) {
		t.Error("refused insert was stored")
	}

	st.CreateDoc("entries", newDoc(t, `{"identifier":"e1","date":1766577600000,"sgv":100}`), "phone", allow)
	_, err = st.CreateDoc("entries", newDoc(t, `{"identifier":"e1","date":1766577600000,"sgv":999}`), "phone",
		func(map[string]any) error { return refuse })
	if !errors.Is(err, refuse) {
		t.Fatalf("replace refused: err = %v", err)
	}
	got, _ := st.GetDoc("entries", "e1")
	if !strings.Contains(string(got.JSON), `"sgv":100`) {
		t.Errorf("refused replace changed the doc: %s", got.JSON)
	}
	if rows := auditRows(t, path); len(rows) != 0 {
		t.Errorf("refused replace left audit rows: %+v", rows)
	}
}

func TestSrvModifiedIsUniqueAndNeverGoesBack(t *testing.T) {
	st, path := openTemp(t)
	last := int64(0)
	for i := 0; i < 20; i++ { // many writes within the same millisecond
		d := newDoc(t, `{"date":1766577600000}`)
		d["identifier"] = "e" + string(rune('a'+i))
		res, err := st.CreateDoc("entries", d, "phone", allow)
		if err != nil {
			t.Fatal(err)
		}
		if res.SrvModified <= last {
			t.Fatalf("write %d: srvModified %d after %d", i, res.SrvModified, last)
		}
		last = res.SrvModified
	}

	// A stored value ahead of the clock (the clock was set back): continue after it.
	future := last + 3_600_000
	if _, err := rawDB(t, path).Exec("UPDATE docs SET srv_modified = ? WHERE identifier = 'ea'", future); err != nil {
		t.Fatal(err)
	}
	res, _ := st.CreateDoc("entries", newDoc(t, `{"identifier":"late","date":1766577600000}`), "phone", allow)
	if res.SrvModified != future+1 {
		t.Errorf("srvModified = %d, want %d (one after the highest stored)", res.SrvModified, future+1)
	}
}

func TestCreateDocFillsColumns(t *testing.T) {
	st, path := openTemp(t)
	st.CreateDoc("entries", newDoc(t, `{"identifier":"e1","date":1766577600000,"created_at":"2025-12-24T12:00:00.000Z","type":"sgv","sgv":123}`), "phone", allow)
	st.CreateDoc("treatments", newDoc(t, `{"identifier":"t1","date":1766577600000,"eventType":"Correction Bolus","insulin":1.5,"isValid":false}`), "phone", allow)

	var date int64
	var createdAt, typ string
	var sgv float64
	err := rawDB(t, path).QueryRow("SELECT date, created_at, type, sgv FROM docs WHERE identifier = 'e1'").
		Scan(&date, &createdAt, &typ, &sgv)
	if err != nil || date != 1766577600000 || createdAt != "2025-12-24T12:00:00.000Z" || typ != "sgv" || sgv != 123 {
		t.Errorf("entry columns: %d %q %q %v, %v", date, createdAt, typ, sgv, err)
	}
	var eventType string
	var valid int
	var insulin float64
	err = rawDB(t, path).QueryRow("SELECT event_type, is_valid, insulin FROM docs WHERE identifier = 't1'").
		Scan(&eventType, &valid, &insulin)
	if err != nil || eventType != "Correction Bolus" || valid != 0 || insulin != 1.5 {
		t.Errorf("treatment columns: %q %d %v, %v", eventType, valid, insulin, err)
	}
	got, _ := st.GetDoc("treatments", "t1")
	if got.Valid {
		t.Error("GetDoc of a doc with isValid:false: Valid = true")
	}
}
