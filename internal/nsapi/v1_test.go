package nsapi_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"sucrose/internal/auth"
)

// v1 sends a GET with an api-secret header (when secret != "") and returns the
// status and body.
func v1(t *testing.T, h http.Handler, path, secret string) (int, string, http.Header) {
	t.Helper()
	var headers []string
	if secret != "" {
		headers = append(headers, "api-secret: "+secret)
	}
	w := send(t, h, "GET", path, "", "", headers...)
	return w.Code, strings.TrimSpace(w.Body.String()), w.Header()
}

// v1IDs returns the _id of each document in a v1 answer.
func v1IDs(t *testing.T, body string) string {
	t.Helper()
	var list []map[string]any
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("body %s: %v", body, err)
	}
	var out []string
	for _, d := range list {
		if d["_id"] != d["identifier"] {
			t.Errorf("_id %v differs from identifier %v", d["_id"], d["identifier"])
		}
		out = append(out, d["_id"].(string))
	}
	return strings.Join(out, " ")
}

// ms is now minus d, in epoch ms.
func ms(d time.Duration) string { return strconv.FormatInt(now.Add(-d).UnixMilli(), 10) }

func TestV1Auth(t *testing.T) {
	h, _ := newAPI(t)
	follower := auth.SHA1Hex(followerToken)
	cases := []struct {
		name, secret string
		status       int
	}{
		{"no header", "", 401},
		{"wrong", auth.SHA1Hex("nope"), 401},
		{"plain token is not accepted", followerToken, 401},
		{"prefix of the hash is not accepted", follower[:16], 401},
		{"follower token", follower, 200},
		{"uploader token", auth.SHA1Hex(uploaderToken), 200},
		{"v1 secret", auth.SHA1Hex(v1Secret), 200},
		{"v1 secret in capitals", strings.ToUpper(auth.SHA1Hex(v1Secret)), 200},
	}
	for _, c := range cases {
		code, body, _ := v1(t, h, "/api/v1/entries.json", c.secret)
		if code != c.status {
			t.Errorf("%s: %d %s, want %d", c.name, code, body, c.status)
		}
		if code == 401 && bodyOf(t, []byte(body)) != `{"description":"Invalid/Missing","message":"Unauthorized","status":401}` {
			t.Errorf("%s: 401 body %s", c.name, body)
		}
	}
}

func TestV1EntriesAsXDripAsks(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	secret := auth.SHA1Hex(followerToken)
	entry := func(id string, ago time.Duration, extra string) string {
		return `{"identifier":"` + id + `","date":` + ms(ago) + `,"utcOffset":0,"app":"AAPS","device":"AndroidAPS-DexcomG6",` + extra + `}`
	}
	upload(t, h, jwt, "entries",
		entry("old", 5*24*time.Hour, `"type":"sgv","sgv":90`), // older than 4 days
		entry("e1", 15*time.Minute, `"type":"sgv","sgv":100,"direction":"Flat","filtered":125.5`),
		entry("e2", 10*time.Minute, `"type":"sgv","sgv":110.0`),
		entry("m1", 7*time.Minute, `"type":"mbg","mbg":118`),
		entry("e3", 5*time.Minute, `"type":"sgv","sgv":120`),
		entry("gone", 1*time.Minute, `"type":"sgv","sgv":130`),
	)
	send(t, h, "DELETE", "/api/v3/entries/gone", jwt, "")

	cases := []struct{ path, want string }{
		{"/api/v1/entries.json?count=10&rr=1766577600000", "e3 m1 e2 e1"}, // first poll: newest first, 4 days, no deleted
		{"/api/v1/entries.json?count=2880&find[date][$gt]=" + ms(11*time.Minute) + "&rr=1", "e3 m1 e2"},
		{"/api/v1/entries.json?find[date][$gte]=" + ms(6*24*time.Hour), "e3 m1 e2 e1 old"}, // a date filter lifts the 4 days
		{"/api/v1/entries.json?find[date][$gt]=" + ms(6*24*time.Hour) + "&find[date][$lt]=" + ms(8*time.Minute), "e2 e1 old"},
		{"/api/v1/entries?count=2", "e3 m1"},
		{"/api/v1/entries.json?find[type]=mbg", "m1"},
		{"/api/v1/entries.json?count=abc", "e3 m1 e2 e1"}, // a bad count falls back to 10
	}
	for _, c := range cases {
		code, body, _ := v1(t, h, c.path, secret)
		if code != 200 {
			t.Errorf("%s: %d %s", c.path, code, body)
			continue
		}
		if got := v1IDs(t, body); got != c.want {
			t.Errorf("%s: %q, want %q", c.path, got, c.want)
		}
	}

	code, body, header := v1(t, h, "/api/v1/entries.json?count=1", secret)
	if code != 200 || !strings.Contains(body, `"sgv":120`) || !strings.Contains(body, `"device":"AndroidAPS-DexcomG6"`) {
		t.Errorf("newest entry: %d %s", code, body)
	}
	if header.Get("Last-Modified") != now.Add(-5*time.Minute).UTC().Format(http.TimeFormat) {
		t.Errorf("Last-Modified = %q", header.Get("Last-Modified"))
	}
	_, body, _ = v1(t, h, "/api/v1/entries.json?find[type]=sgv&count=3", secret)
	if !strings.Contains(body, `"sgv":110.0`) || !strings.Contains(body, `"filtered":125.5`) {
		t.Errorf("numbers changed: %s", body)
	}
}

func TestV1TreatmentsAndDeviceStatus(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	secret := auth.SHA1Hex(followerToken)
	treatment := func(id string, ago time.Duration) string {
		return `{"identifier":"` + id + `","date":` + ms(ago) + `,"utcOffset":0,"app":"AAPS","eventType":"Meal Bolus","carbs":45,"insulin":4.5}`
	}
	upload(t, h, jwt, "treatments", treatment("t-old", 5*24*time.Hour), treatment("t1", 2*time.Hour), treatment("t2", time.Hour))
	upload(t, h, jwt, "devicestatus",
		`{"identifier":"d1","date":`+ms(10*time.Minute)+`,"utcOffset":0,"app":"AAPS","pump":{"battery":{"percent":80},"reservoir":120.5}}`,
		`{"identifier":"d2","date":`+ms(5*time.Minute)+`,"utcOffset":0,"app":"AAPS","uploaderBattery":87,"pump":{"battery":{"percent":79},"reservoir":119.0}}`)

	cases := []struct{ path, want string }{
		{"/api/v1/treatments", "t2 t1"},
		{"/api/v1/treatments.json?find[created_at][$gte]=" + now.Add(-6*24*time.Hour).UTC().Format(time.RFC3339), "t2 t1 t-old"},
		{"/api/v1/treatments?count=1", "t2"},
		{"/api/v1/devicestatus.json?count=1", "d2"},
		{"/api/v1/devicestatus", "d2 d1"},
	}
	for _, c := range cases {
		code, body, _ := v1(t, h, c.path, secret)
		if code != 200 {
			t.Errorf("%s: %d %s", c.path, code, body)
			continue
		}
		if got := v1IDs(t, body); got != c.want {
			t.Errorf("%s: %q, want %q", c.path, got, c.want)
		}
	}
	_, body, _ := v1(t, h, "/api/v1/treatments?count=1", secret)
	if !strings.Contains(body, `"created_at":"`) || !strings.Contains(body, `"eventType":"Meal Bolus"`) {
		t.Errorf("treatment fields xDrip+ reads: %s", body)
	}
	_, body, _ = v1(t, h, "/api/v1/devicestatus.json?count=1", secret)
	if !strings.Contains(body, `"reservoir":119.0`) || !strings.Contains(body, `"uploaderBattery":87`) {
		t.Errorf("devicestatus fields xDrip+ reads: %s", body)
	}
}

func TestV1Refusals(t *testing.T) {
	h, _ := newAPI(t)
	secret := auth.SHA1Hex(followerToken)
	cases := []struct {
		path   string
		status int
	}{
		{"/api/v1/entries.json?find[sgv][$gt]=100", 400},
		{"/api/v1/entries.json?find[date][$ne]=1", 400},
		{"/api/v1/entries.json?find[date][$gt]=soon", 400},
		{"/api/v1/treatments?find[created_at][$gt]=soon", 400},
		{"/api/v1/treatments?find[date][$gt]=1766577600000", 400}, // treatments are found by created_at
		{"/api/v1/entries.csv", 404},
		{"/api/v1/food.json", 404},
	}
	for _, c := range cases {
		if code, body, _ := v1(t, h, c.path, secret); code != c.status {
			t.Errorf("%s: %d %s, want %d", c.path, code, body, c.status)
		}
	}
	if code, _, _ := v1(t, h, "/api/v1/entries.json", ""); code != 401 {
		t.Errorf("no header: %d", code)
	}
}
