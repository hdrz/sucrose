package nsapi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// upload stores docs in collection through the API.
func upload(t *testing.T, h http.Handler, jwt, collection string, docs ...string) {
	t.Helper()
	for _, d := range docs {
		if w := send(t, h, "POST", "/api/v3/"+collection, jwt, d); w.Code != 201 {
			t.Fatalf("upload %s: %d %s", d, w.Code, w.Body)
		}
	}
}

// search runs a GET and returns the status and the identifiers in result.
func search(t *testing.T, h http.Handler, jwt, path string) (int, string) {
	t.Helper()
	w := send(t, h, "GET", path, jwt, "")
	if w.Code != 200 {
		return w.Code, w.Body.String()
	}
	var body struct {
		Status int              `json:"status"`
		Result []map[string]any `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Status != 200 || body.Result == nil {
		t.Fatalf("%s: body %s (%v)", path, w.Body, err)
	}
	var out []string
	for _, d := range body.Result {
		out = append(out, d["identifier"].(string))
	}
	return 200, strings.Join(out, " ")
}

func TestSearchAnswersWhatAAPSAsks(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	follower := jwtFor(t, h, followerToken)
	upload(t, h, jwt, "entries",
		`{"identifier":"e1","date":1766577600000,"utcOffset":0,"app":"AAPS","type":"sgv","sgv":100}`,
		`{"identifier":"e2","date":1766577900000,"utcOffset":0,"app":"AAPS","type":"sgv","sgv":110}`,
		`{"identifier":"m1","date":1766578000000,"utcOffset":0,"app":"AAPS","type":"mbg","mbg":120}`,
		`{"identifier":"e3","date":1766578200000,"utcOffset":0,"app":"AAPS","type":"sgv","sgv":120}`,
	)
	upload(t, h, jwt, "treatments",
		`{"identifier":"t1","date":1766577600000,"utcOffset":0,"app":"AAPS","eventType":"Meal Bolus","carbs":45}`,
		`{"identifier":"t2","date":1766581200000,"utcOffset":0,"app":"AAPS","eventType":"Correction Bolus","insulin":1}`,
	)
	upload(t, h, jwt, "profile",
		`{"identifier":"p1","date":1766577600000,"utcOffset":0,"app":"AAPS"}`,
		`{"identifier":"p2","date":1766581200000,"utcOffset":0,"app":"AAPS"}`,
	)
	upload(t, h, jwt, "food", `{"identifier":"f1","date":1766577600000,"utcOffset":0,"app":"AAPS","name":"apple"}`)
	upload(t, h, jwt, "settings", `{"identifier":"s1","date":1766577600000,"utcOffset":0,"app":"AAPS"}`)

	cases := []struct{ path, jwt, want string }{
		{"/api/v3/entries?sort$desc=date&type=sgv", follower, "e3 e2 e1"},
		{"/api/v3/entries?sort=date&date$gt=1766577600000&limit=2", follower, "e2 m1"},
		{"/api/v3/entries?sort=date&date%24gt=1766577600000&limit=2", follower, "e2 m1"}, // $ encoded
		{"/api/v3/treatments?sort=created_at&created_at$gt=2025-12-24T12:00:00.000Z&limit=10", follower, "t2"},
		{"/api/v3/treatments?created_at$gte=2025-12-24T13:00:00%2B01:00", follower, "t1 t2"}, // any date form
		{"/api/v3/profile?sort$desc=date&limit=1", follower, "p2"},
		{"/api/v3/food?limit=10", follower, "f1"},
		{"/api/v3/settings?limit=100", follower, "s1"},
		{"/api/v3/entries.json?type=mbg", jwt, "m1"},
		{"/api/v3/entries?sgv$in=100|110", jwt, ""}, // in compares text, sgv is a number
		{"/api/v3/entries?sgv$gte=110&skip=1&sort=sgv", jwt, "e3"},
		{"/api/v3/entries?identifier$re=^e[12]$", jwt, "e1 e2"},
		{"/api/v3/entries?sgv=200", jwt, ""},
	}
	for _, c := range cases {
		if status, got := search(t, h, c.jwt, c.path); status != 200 || got != c.want {
			t.Errorf("%s: %d %q, want %q", c.path, status, got, c.want)
		}
	}
}

func TestSearchEmptyResultIsAnEmptyList(t *testing.T) {
	h, _ := newAPI(t)
	w := send(t, h, "GET", "/api/v3/entries", jwtFor(t, h, uploaderToken), "")
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"status":200,"result":[]}` {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestSearchFieldsKeepsOnlyThoseFields(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	upload(t, h, jwt, "entries",
		`{"identifier":"e1","date":1766577600000,"utcOffset":0,"app":"AAPS","sgv":100,"direction":"Flat","pumpId":9007199254740993123}`)

	w := send(t, h, "GET", "/api/v3/entries?fields=sgv,date,pumpId", jwt, "")
	if got := strings.TrimSpace(w.Body.String()); got != `{"status":200,"result":[{"date":1766577600000,"pumpId":9007199254740993123,"sgv":100}]}` {
		t.Errorf("fields: %s", got)
	}
	for _, all := range []string{"fields=_all", "fields="} {
		w = send(t, h, "GET", "/api/v3/entries?"+all, jwt, "")
		if !strings.Contains(w.Body.String(), `"direction":"Flat"`) || !strings.Contains(w.Body.String(), `"identifier":"e1"`) {
			t.Errorf("%s: %s", all, w.Body)
		}
	}
}

func TestSearchRefusals(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	cases := []struct {
		path    string
		jwt     string
		status  int
		message string
	}{
		{"/api/v3/entries", "", 401, "Missing or bad access token or JWT"},
		{"/api/v3/boluses", jwt, 404, "Bad operation or collection"},
		{"/api/v3/entries.csv", jwt, 406, "Unsupported output format requested"},
		{"/api/v3/entries?date$after=1", jwt, 400, "Unsupported filter operator after"},
		{"/api/v3/entries?sort=date&sort$desc=date", jwt, 400, "Parameters sort and sort_desc cannot be combined"},
		{"/api/v3/entries?limit=0", jwt, 400, "Parameter limit out of tolerance"},
		{"/api/v3/entries?limit=1001", jwt, 400, "Parameter limit out of tolerance"},
		{"/api/v3/entries?limit=1e2", jwt, 400, "Parameter limit out of tolerance"},
		{"/api/v3/entries?limit=-5", jwt, 400, "Parameter limit out of tolerance"},
		{"/api/v3/entries?skip=-1", jwt, 400, "Parameter skip out of tolerance"},
		{"/api/v3/entries?skip=abc", jwt, 400, "Parameter skip out of tolerance"},
		{"/api/v3/entries?a-b=1", jwt, 400, "Bad field name"},
		{"/api/v3/entries?sort=a..b", jwt, 400, "Bad field name"},
		{"/api/v3/entries?fields=sgv,a%20b", jwt, 400, "Bad field name"},
		{"/api/v3/entries?type$re=(", jwt, 400, "Bad filter regex"},
		{"/api/v3/entries?filter_parameters=type$eq=sgv", jwt, 400, "Parameter filter_parameters is not supported"},
	}
	for _, c := range cases {
		w := send(t, h, "GET", c.path, c.jwt, "")
		var body map[string]any
		json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != c.status || body["status"] != float64(c.status) || body["message"] != c.message {
			t.Errorf("%s: %d %s, want %d %q", c.path, w.Code, w.Body, c.status, c.message)
		}
	}
}

func TestSearchIgnoresReservedParameters(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	upload(t, h, jwt, "entries", `{"identifier":"e1","date":1766577600000,"utcOffset":0,"app":"AAPS"}`)
	if status, got := search(t, h, jwt, "/api/v3/entries?token=x&now=1&limit=&skip=&sort="); status != 200 || got != "e1" {
		t.Errorf("%d %q", status, got)
	}
}
