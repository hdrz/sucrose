package nsdoc_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"sucrose/internal/nsdoc"
)

// doc decodes a JSON object the way the API does.
func doc(t *testing.T, s string) map[string]any {
	t.Helper()
	d, err := nsdoc.Decode(strings.NewReader(s))
	if err != nil {
		t.Fatalf("Decode(%s): %v", s, err)
	}
	return d
}

// encode shows a document as JSON (keys sorted), for comparisons.
func encode(d map[string]any) string {
	b, _ := json.Marshal(d)
	return string(b)
}

func TestDecodeAcceptsOneObjectOnly(t *testing.T) {
	bad := []string{"", "[]", `[{"a":1}]`, "{", `"text"`, "42", `{"a":1} {"b":2}`, "null"}
	for _, s := range bad {
		if _, err := nsdoc.Decode(strings.NewReader(s)); err == nil {
			t.Errorf("Decode(%q) = nil error, want one", s)
		}
	}
}

func TestDecodeKeepsNumbersExactly(t *testing.T) {
	// A pump id beyond 2^53 and a decimal with a trailing zero survive unchanged.
	d := doc(t, `{"pumpId":9007199254740993123,"insulin":1.50}`)
	if got := encode(d); got != `{"insulin":1.50,"pumpId":9007199254740993123}` {
		t.Errorf("re-encoded = %s", got)
	}
}

func TestIdentifierMatchesNightscout(t *testing.T) {
	// Expected values computed with Python's uuid.uuid5 and the namespace bytes
	// "NightscoutRocks!".
	cases := []struct{ doc, want string }{
		{`{"device":"AndroidAPS-DexcomG6","date":1766577600000}`, "1252dfee-973a-5eda-8b1a-bcbb2f983af7"},
		{`{"date":1766577600000}`, "32a6ae18-f938-5c94-a9ba-37f203361336"}, // JavaScript: "undefined_…"
		{`{"device":"openaps://samsung SM-G970F","date":1766577600000,"eventType":"Meal Bolus"}`, "9be509ce-f1e6-517f-887b-a32abf7f5c65"},
		{`{"date":1766577600000,"eventType":""}`, "32a6ae18-f938-5c94-a9ba-37f203361336"}, // empty eventType is left out
	}
	for _, c := range cases {
		if got := nsdoc.Identifier(doc(t, c.doc)); got != c.want {
			t.Errorf("Identifier(%s) = %s, want %s", c.doc, got, c.want)
		}
	}
}

func TestResolveIdentifierKeepsTheClientsOne(t *testing.T) {
	d := doc(t, `{"identifier":"my-own-id","device":"x","date":1766577600000}`)
	nsdoc.ResolveIdentifier(d)
	if d["identifier"] != "my-own-id" {
		t.Errorf("identifier = %v, want the client's", d["identifier"])
	}
	d = doc(t, `{"date":1766577600000}`)
	nsdoc.ResolveIdentifier(d)
	if d["identifier"] != "32a6ae18-f938-5c94-a9ba-37f203361336" {
		t.Errorf("identifier = %v, want the computed one", d["identifier"])
	}
}

func TestNormalizeDate(t *testing.T) {
	berlin := time.FixedZone("CET", 60*60)
	cases := []struct{ in, want string }{
		// ms: created_at added, utcOffset from the server's zone
		{`{"date":1766577600000}`, `{"created_at":"2025-12-24T12:00:00.000Z","date":1766577600000,"utcOffset":60}`},
		// a given utcOffset is kept
		{`{"date":1766577600000,"utcOffset":-300}`, `{"created_at":"2025-12-24T12:00:00.000Z","date":1766577600000,"utcOffset":-300}`},
		// seconds (too small for ms)
		{`{"date":1766577600}`, `{"created_at":"2025-12-24T12:00:00.000Z","date":1766577600000,"utcOffset":60}`},
		// fractions of a ms are cut off
		{`{"date":1766577600123.9}`, `{"created_at":"2025-12-24T12:00:00.123Z","date":1766577600123,"utcOffset":60}`},
		// a number in a string
		{`{"date":"1766577600000"}`, `{"created_at":"2025-12-24T12:00:00.000Z","date":1766577600000,"utcOffset":60}`},
		// ISO 8601 with a zone: utcOffset from the string
		{`{"date":"2025-12-24T14:00:00+02:00"}`, `{"created_at":"2025-12-24T12:00:00.000Z","date":1766577600000,"utcOffset":120}`},
		// no date: created_at is used
		{`{"created_at":"2025-12-24T12:00:00.5Z"}`, `{"created_at":"2025-12-24T12:00:00.500Z","date":1766577600500,"utcOffset":0}`},
		// RFC 2822
		{`{"date":"Wed, 24 Dec 2025 13:00:00 +0100"}`, `{"created_at":"2025-12-24T12:00:00.000Z","date":1766577600000,"utcOffset":60}`},
		// unusable: left as it is
		{`{"date":"soon"}`, `{"date":"soon"}`},
		{`{"date":12}`, `{"date":12}`},
		{`{"date":0,"created_at":""}`, `{"created_at":"","date":0}`},
	}
	for _, c := range cases {
		d := doc(t, c.in)
		nsdoc.NormalizeDate(d, berlin)
		if got := encode(d); got != c.want {
			t.Errorf("NormalizeDate(%s)\n got %s\nwant %s", c.in, got, c.want)
		}
	}
}

// message returns the text of an *nsdoc.Error, or "" for nil.
func message(t *testing.T, err error) (int, string) {
	t.Helper()
	if err == nil {
		return 0, ""
	}
	var e *nsdoc.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v is not an *nsdoc.Error", err)
	}
	return e.Status, e.Message
}

func TestValidateCreate(t *testing.T) {
	ok := `"identifier":"x","date":1766577600000,"utcOffset":0,"app":"AAPS"`
	cases := []struct{ doc, want string }{
		{`{` + ok + `}`, ""},
		{`{"identifier":" ","date":1766577600000,"utcOffset":0,"app":"AAPS"}`, "Bad or missing identifier field"},
		{`{"identifier":"x","date":946684800000,"utcOffset":0,"app":"AAPS"}`, "Bad or missing date field"},
		{`{"identifier":"x","date":"1766577600000","utcOffset":0,"app":"AAPS"}`, "Bad or missing date field"},
		{`{"identifier":"x","date":1766577600000,"utcOffset":1441,"app":"AAPS"}`, "Bad or missing utcOffset field"},
		{`{"identifier":"x","date":1766577600000,"app":"AAPS"}`, "Bad or missing utcOffset field"},
		{`{"identifier":"x","date":1766577600000,"utcOffset":0}`, "Bad or missing app field"},
		{`{"identifier":"x","date":1766577600000,"utcOffset":0,"app":"  "}`, "Bad or missing app field"},
	}
	for _, c := range cases {
		status, got := message(t, nsdoc.ValidateCreate(doc(t, c.doc)))
		if got != c.want || (got != "" && status != 400) {
			t.Errorf("ValidateCreate(%s) = %d %q, want 400 %q", c.doc, status, got, c.want)
		}
	}
}

func TestCheckReplace(t *testing.T) {
	stored := `{"identifier":"x","date":1766577600000,"utcOffset":0,"app":"AAPS","device":"phone","srvCreated":1,"subject":"phone"}`
	cases := []struct {
		name, stored, doc string
		status            int
		want              string
	}{
		{"same values", stored, `{"identifier":"x","date":1766577600000,"utcOffset":0,"app":"AAPS","device":"phone","insulin":2}`, 0, ""},
		{"number written differently", stored, `{"identifier":"x","date":1766577600000.0,"utcOffset":0,"app":"AAPS"}`, 0, ""},
		{"changed date", stored, `{"identifier":"x","date":1766577600001,"utcOffset":0,"app":"AAPS"}`, 400, "Field date cannot be modified by the client"},
		{"changed device", stored, `{"identifier":"x","date":1766577600000,"utcOffset":0,"app":"AAPS","device":"other"}`, 400, "Field device cannot be modified by the client"},
		{"other subject", stored, `{"identifier":"x","date":1766577600000,"utcOffset":0,"app":"AAPS","subject":"xdrip"}`, 400, "Field subject cannot be modified by the client"},
		{"device missing in stored doc", `{"identifier":"x","date":1766577600000,"utcOffset":0,"app":"AAPS"}`, `{"identifier":"x","date":1766577600000,"utcOffset":0,"app":"AAPS","device":"new"}`, 0, ""},
		{"deleted doc: anything goes", `{"identifier":"x","date":1,"isValid":false}`, `{"identifier":"x","date":1766577600000,"utcOffset":0,"app":"AAPS"}`, 0, ""},
		{"read-only", `{"identifier":"x","isReadOnly":true}`, `{"identifier":"x","date":1766577600000,"utcOffset":0,"app":"AAPS"}`, 422, "Trying to modify read-only document"},
		{"still validated", stored, `{"identifier":"x","date":1766577600000,"utcOffset":0}`, 400, "Bad or missing app field"},
	}
	for _, c := range cases {
		status, got := message(t, nsdoc.CheckReplace(doc(t, c.doc), doc(t, c.stored), "date"))
		if status != c.status || got != c.want {
			t.Errorf("%s: CheckReplace = %d %q, want %d %q", c.name, status, got, c.status, c.want)
		}
	}
}

func TestCheckReplaceDateFromFallbackField(t *testing.T) {
	// A treatment stored without date: a date equal to its created_at is no change.
	stored := doc(t, `{"identifier":"x","utcOffset":0,"created_at":"2025-12-24T12:00:00.000Z"}`)
	same := doc(t, `{"identifier":"x","date":1766577600000,"utcOffset":0,"app":"AAPS"}`)
	if _, got := message(t, nsdoc.CheckReplace(same, stored, "created_at")); got != "" {
		t.Errorf("same instant: %q, want accepted", got)
	}
	other := doc(t, `{"identifier":"x","date":1766577600001,"utcOffset":0,"app":"AAPS"}`)
	if _, got := message(t, nsdoc.CheckReplace(other, stored, "created_at")); got != "Field date cannot be modified by the client" {
		t.Errorf("other instant: %q", got)
	}
}

func TestCheckPatch(t *testing.T) {
	stored := `{"identifier":"x","date":1766577600000,"utcOffset":0,"app":"AAPS","device":"phone","eventType":"Meal Bolus","carbs":45}`
	cases := []struct {
		name, stored, patch string
		status              int
		want                string
	}{
		{"new value", stored, `{"carbs":50}`, 0, ""},
		{"what AAPS sends", stored, `{"identifier":"x","app":"AAPS","device":"phone","eventType":"Meal Bolus","carbs":50,"isValid":true}`, 0, ""},
		{"other identifier", stored, `{"identifier":"y","carbs":50}`, 400, "Field identifier cannot be modified by the client"},
		{"changed eventType", stored, `{"eventType":"Note"}`, 400, "Field eventType cannot be modified by the client"},
		{"isValid false", stored, `{"isValid":false}`, 400, "Field isValid cannot be modified by the client"},
		{"bad app", `{"identifier":"x","date":1766577600000,"utcOffset":0}`, `{"app":" "}`, 400, "Bad or missing app field"},
		// date and utcOffset are immutable, so a stored doc without them refuses any value first
		{"date added", `{"identifier":"x"}`, `{"date":1766577600000}`, 400, "Field date cannot be modified by the client"},
		{"same date", stored, `{"date":1766577600000,"utcOffset":0}`, 0, ""},
		{"read-only", `{"identifier":"x","isReadOnly":true}`, `{"carbs":1}`, 422, "Trying to modify read-only document"},
	}
	for _, c := range cases {
		status, got := message(t, nsdoc.CheckPatch(doc(t, c.patch), doc(t, c.stored), "created_at"))
		if status != c.status || got != c.want {
			t.Errorf("%s: CheckPatch = %d %q, want %d %q", c.name, status, got, c.status, c.want)
		}
	}
}
