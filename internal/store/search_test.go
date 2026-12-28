package store_test

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"sucrose/internal/store"
)

// seed stores docs (JSON objects with an "identifier") in collection.
func seed(t *testing.T, st *store.Store, collection string, docs ...string) {
	t.Helper()
	for _, d := range docs {
		if _, err := st.CreateDoc(collection, newDoc(t, d), "phone", allow); err != nil {
			t.Fatal(err)
		}
	}
}

// ids runs a search and returns the identifiers found, joined by spaces.
func ids(t *testing.T, st *store.Store, collection string, q store.Search) string {
	t.Helper()
	if q.Limit == 0 {
		q.Limit = 1000
	}
	docs, err := st.SearchDocs(collection, q)
	if err != nil {
		t.Fatalf("SearchDocs(%+v): %v", q, err)
	}
	var out []string
	for _, d := range docs {
		var m map[string]any
		if err := json.Unmarshal(d, &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m["identifier"].(string))
	}
	return strings.Join(out, " ")
}

func filter(field, op string, value any) store.Search {
	return store.Search{Filters: []store.Filter{{Field: field, Op: op, Value: value}}}
}

func TestSearchFiltersMatchTypesAsMongoDB(t *testing.T) {
	st, _ := openTemp(t)
	seed(t, st, "entries",
		`{"identifier":"a","date":1766577600000,"sgv":100,"type":"sgv","noise":1}`,
		`{"identifier":"b","date":1766577900000,"sgv":120,"type":"sgv"}`,
		`{"identifier":"c","date":1766578200000,"sgv":"140","type":"mbg","flag":true}`,
		`{"identifier":"d","date":1766578500000,"type":"cal","nested":{"x":5}}`,
		`{"identifier":"e","date":1766578800000,"sgv":90,"type":"sgv","isValid":false}`,
	)
	cases := []struct {
		name string
		q    store.Search
		want string
	}{
		{"no filter (deleted left out)", store.Search{}, "a b c d"},
		{"eq number", filter("sgv", "eq", float64(120)), "b"},
		{"eq number misses text", filter("sgv", "eq", float64(140)), ""},
		{"eq text", filter("sgv", "eq", "140"), "c"},
		{"gt number", filter("sgv", "gt", float64(100)), "b"},
		{"gte number", filter("sgv", "gte", float64(100)), "a b"},
		{"lt text", filter("type", "lt", "mbg"), "d"},
		{"lte number", filter("sgv", "lte", float64(120)), "a b"},
		{"ne number: missing and other types match", filter("sgv", "ne", float64(100)), "b c d"},
		{"in is text only", filter("sgv", "in", []string{"100", "140"}), "c"},
		{"in text", filter("type", "in", []string{"mbg", "cal"}), "c d"},
		{"nin", filter("type", "nin", []string{"sgv"}), "c d"},
		{"bool", filter("flag", "eq", true), "c"},
		{"nested", filter("nested.x", "gte", float64(5)), "d"},
		{"missing field", filter("noise", "lt", float64(5)), "a"},
		{"date column", filter("date", "gt", int64(1766577900000)), "c d"},
		{"date as text matches nothing", filter("date", "gt", "soon"), ""},
		{"re", filter("type", "re", regexp.MustCompile("^(mbg|cal)$")), "c d"},
		{"re is text only", filter("sgv", "re", regexp.MustCompile("1")), "c"},
		{"two filters", store.Search{Filters: []store.Filter{
			{Field: "type", Op: "eq", Value: "sgv"}, {Field: "sgv", Op: "gt", Value: float64(100)}}}, "b"},
	}
	for _, c := range cases {
		if got := ids(t, st, "entries", c.q); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSearchSortsAsMongoDB(t *testing.T) {
	st, _ := openTemp(t)
	seed(t, st, "treatments",
		`{"identifier":"n2","created_at":"2025-12-24T12:00:00.000Z","date":1,"carbs":20}`,
		`{"identifier":"t","created_at":"2025-12-24T11:00:00.000Z","date":2,"carbs":"x"}`,
		`{"identifier":"none","created_at":"2025-12-24T13:00:00.000Z","date":3}`,
		`{"identifier":"n1","created_at":"2025-12-24T10:00:00.000Z","date":4,"carbs":10.5}`,
		`{"identifier":"b","created_at":"2025-12-24T09:00:00.000Z","date":5,"carbs":true}`,
		`{"identifier":"n3","created_at":"2025-12-24T10:00:00.000Z","date":6,"carbs":20}`,
	)
	cases := []struct {
		name string
		q    store.Search
		want string
	}{
		{"default: identifier", store.Search{}, "b n1 n2 n3 none t"},
		{"created_at", store.Search{Sort: "created_at"}, "b n1 n3 t n2 none"},
		{"created_at desc", store.Search{Sort: "created_at", Desc: true}, "none n2 t n3 n1 b"},
		{"types: missing, numbers, text, booleans; ties by identifier", store.Search{Sort: "carbs"}, "none n1 n2 n3 t b"},
		{"desc", store.Search{Sort: "carbs", Desc: true}, "b t n3 n2 n1 none"},
		{"limit", store.Search{Sort: "date", Limit: 2}, "n2 t"},
		{"skip", store.Search{Sort: "date", Limit: 2, Skip: 2}, "none n1"},
		{"skip past the end", store.Search{Sort: "date", Skip: 10}, ""},
		{"limit and skip with re", store.Search{Sort: "date", Limit: 2, Skip: 1,
			Filters: []store.Filter{{Field: "identifier", Op: "re", Value: regexp.MustCompile(`^n\d`)}}}, "n1 n3"},
	}
	for _, c := range cases {
		if got := ids(t, st, "treatments", c.q); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSearchStaysInItsCollection(t *testing.T) {
	st, _ := openTemp(t)
	seed(t, st, "entries", `{"identifier":"e","date":1}`)
	seed(t, st, "treatments", `{"identifier":"t","date":1}`)
	if got := ids(t, st, "treatments", store.Search{}); got != "t" {
		t.Errorf("got %q", got)
	}
}

func TestSearchReturnsDocsAsStored(t *testing.T) {
	st, _ := openTemp(t)
	seed(t, st, "treatments", `{"identifier":"t","date":1,"insulin":4.50}`)
	docs, err := st.SearchDocs("treatments", store.Search{Limit: 1})
	if err != nil || len(docs) != 1 || !strings.Contains(string(docs[0]), `"insulin":4.50`) {
		t.Errorf("docs = %s, err = %v", docs, err)
	}
}
