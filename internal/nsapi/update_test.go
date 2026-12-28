package nsapi_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// bodyOf re-encodes a JSON body with sorted keys, for comparison.
func bodyOf(t *testing.T, raw []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("body %q: %v", raw, err)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

const meal = `{"identifier":"t1","date":1766577600000,"utcOffset":0,"app":"AAPS","device":"phone","eventType":"Meal Bolus","carbs":45}`

func TestPatchAsAAPSSendsIt(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	upload(t, h, jwt, "treatments", meal)

	// AAPS sends the whole treatment without date and utcOffset.
	w := send(t, h, "PATCH", "/api/v3/treatments/t1", jwt,
		`{"identifier":"t1","app":"AAPS","device":"phone","eventType":"Meal Bolus","carbs":50,"isValid":true}`)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"status":200}` || w.Header().Get("Last-Modified") == "" {
		t.Fatalf("patch: %d %s %v", w.Code, w.Body, w.Header())
	}
	result := jsonOf(t, send(t, h, "GET", "/api/v3/treatments/t1", jwt, ""))["result"].(map[string]any)
	if result["carbs"] != float64(50) || result["modifiedBy"] != "phone" || result["date"] != float64(1766577600000) {
		t.Errorf("after patch: %v", result)
	}
}

func TestPatchAnswers(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	follower := jwtFor(t, h, followerToken)
	upload(t, h, jwt, "treatments", meal,
		`{"identifier":"gone","date":1766577600000,"utcOffset":0,"app":"AAPS"}`)
	send(t, h, "DELETE", "/api/v3/treatments/gone", jwt, "")
	created := jsonOf(t, send(t, h, "GET", "/api/v3/treatments/t1", jwt, ""))["result"].(map[string]any)
	modified := time.UnixMilli(int64(created["srvModified"].(float64))).UTC()

	cases := []struct {
		name, path, jwt, body string
		headers               []string
		status                int
		want                  string
	}{
		{"missing", "/api/v3/treatments/nope", jwt, `{"carbs":1}`, nil, 404, `{"status":404}`},
		{"deleted", "/api/v3/treatments/gone", jwt, `{"carbs":1}`, nil, 410, `{"status":410}`},
		{"empty body", "/api/v3/treatments/t1", jwt, `{}`, nil, 400, `{"message":"Bad or missing request body","status":400}`},
		{"follower", "/api/v3/treatments/t1", follower, `{"carbs":1}`, nil, 403, `{"message":"Missing permission api:treatments:update","status":403}`},
		{"immutable", "/api/v3/treatments/t1", jwt, `{"eventType":"Note"}`, nil, 400, `{"message":"Field eventType cannot be modified by the client","status":400}`},
		{"changed since", "/api/v3/treatments/t1", jwt, `{"carbs":1}`, []string{"If-Unmodified-Since: " + modified.Add(-time.Second).Format(http.TimeFormat)}, 412, `{"status":412}`},
		{"unchanged since", "/api/v3/treatments/t1", jwt, `{"carbs":2}`, []string{"If-Unmodified-Since: " + modified.Format(http.TimeFormat)}, 200, `{"status":200}`},
	}
	for _, c := range cases {
		w := send(t, h, "PATCH", c.path, c.jwt, c.body, c.headers...)
		if got := bodyOf(t, w.Body.Bytes()); w.Code != c.status || got != c.want {
			t.Errorf("%s: %d %s, want %d %s", c.name, w.Code, got, c.status, c.want)
		}
	}
}

func TestPutInsertsThenReplaces(t *testing.T) {
	h, _ := newAPI(t)
	follower := jwtFor(t, h, followerToken) // AAPS followers write settings
	doc := `{"identifier":"ignored","date":1766577600000,"utcOffset":0,"app":"AAPS","payload":"a"}`

	w := send(t, h, "PUT", "/api/v3/settings/aaps_cc_1", follower, doc)
	body := jsonOf(t, w)
	if w.Code != 201 || body["identifier"] != "aaps_cc_1" || w.Header().Get("Location") != "/api/v3/settings/aaps_cc_1" {
		t.Fatalf("insert: %d %v %v", w.Code, body, w.Header())
	}

	w = send(t, h, "PUT", "/api/v3/settings/aaps_cc_1", follower, strings.Replace(doc, `"a"`, `"b"`, 1))
	body = jsonOf(t, w)
	if w.Code != 200 || len(body) != 2 || body["lastModified"].(float64) == 0 || w.Header().Get("Location") != "" {
		t.Fatalf("replace: %d %v", w.Code, body)
	}
	result := jsonOf(t, send(t, h, "GET", "/api/v3/settings/aaps_cc_1", follower, ""))["result"].(map[string]any)
	if result["payload"] != "b" || result["identifier"] != "aaps_cc_1" {
		t.Errorf("after PUT: %v", result)
	}
}

func TestPutAnswers(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	follower := jwtFor(t, h, followerToken)
	upload(t, h, jwt, "treatments", meal, `{"identifier":"gone","date":1766577600000,"utcOffset":0,"app":"AAPS"}`)
	send(t, h, "DELETE", "/api/v3/treatments/gone", jwt, "")

	cases := []struct {
		name, path, jwt, body string
		status                int
		want                  string
	}{
		{"deleted", "/api/v3/treatments/gone", jwt, meal, 410, `{"status":410}`},
		{"follower", "/api/v3/treatments/t1", follower, meal, 403, `{"message":"Missing permission api:treatments:update","status":403}`},
		{"other date", "/api/v3/treatments/t1", jwt, strings.Replace(meal, "1766577600000", "1766577660000", 1), 400, `{"message":"Field date cannot be modified by the client","status":400}`},
		{"insert must be valid", "/api/v3/treatments/new", jwt, `{"date":1766577600000,"utcOffset":0}`, 400, `{"message":"Bad or missing app field","status":400}`},
		{"no body", "/api/v3/treatments/t1", jwt, ``, 400, `{"message":"Bad or missing request body","status":400}`},
	}
	for _, c := range cases {
		w := send(t, h, "PUT", c.path, c.jwt, c.body)
		if got := bodyOf(t, w.Body.Bytes()); w.Code != c.status || got != c.want {
			t.Errorf("%s: %d %s, want %d %s", c.name, w.Code, got, c.status, c.want)
		}
	}
}

func TestDeleteSoftAndPermanent(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	follower := jwtFor(t, h, followerToken)
	upload(t, h, jwt, "treatments", meal)

	if w := send(t, h, "DELETE", "/api/v3/treatments/t1", follower, ""); w.Code != 403 {
		t.Errorf("follower delete: %d %s", w.Code, w.Body)
	}
	w := send(t, h, "DELETE", "/api/v3/treatments/t1", jwt, "")
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"status":200}` {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if w := send(t, h, "GET", "/api/v3/treatments/t1", jwt, ""); w.Code != 410 {
		t.Errorf("read after delete: %d", w.Code)
	}
	if w := send(t, h, "DELETE", "/api/v3/treatments/t1", jwt, ""); w.Code != 200 {
		t.Errorf("delete again: %d %s", w.Code, w.Body)
	}
	if w := send(t, h, "DELETE", "/api/v3/treatments/t1?permanent=true", jwt, ""); w.Code != 200 {
		t.Errorf("permanent: %d %s", w.Code, w.Body)
	}
	for _, path := range []string{"/api/v3/treatments/t1", "/api/v3/treatments/t1?permanent=true"} {
		if w := send(t, h, "DELETE", path, jwt, ""); w.Code != 404 || strings.TrimSpace(w.Body.String()) != `{"status":404}` {
			t.Errorf("%s after permanent delete: %d %s", path, w.Code, w.Body)
		}
	}
	if w := send(t, h, "GET", "/api/v3/treatments/t1", jwt, ""); w.Code != 404 {
		t.Errorf("read after permanent delete: %d", w.Code)
	}
}

func TestDeleteReadOnlyIs422(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	upload(t, h, jwt, "treatments", `{"identifier":"ro","date":1766577600000,"utcOffset":0,"app":"AAPS","isReadOnly":true}`)
	w := send(t, h, "DELETE", "/api/v3/treatments/ro?permanent=true", jwt, "")
	if got := bodyOf(t, w.Body.Bytes()); w.Code != 422 || got != `{"message":"Trying to modify read-only document","status":422}` {
		t.Errorf("%d %s", w.Code, got)
	}
}

func TestHistory(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	follower := jwtFor(t, h, followerToken)
	upload(t, h, jwt, "entries",
		`{"identifier":"a","date":1766577600000,"utcOffset":0,"app":"AAPS","sgv":100}`,
		`{"identifier":"b","date":1766577900000,"utcOffset":0,"app":"AAPS","sgv":110}`)
	first := jsonOf(t, send(t, h, "GET", "/api/v3/entries/a", jwt, ""))["result"].(map[string]any)["srvModified"].(float64)
	send(t, h, "DELETE", "/api/v3/entries/a", jwt, "") // a is now the newest change

	from := strconv.FormatInt(int64(first), 10)
	status, got := search(t, h, follower, "/api/v3/entries/history/"+from)
	if status != 200 || got != "b a" {
		t.Errorf("history after first: %d %q", status, got)
	}
	w := send(t, h, "GET", "/api/v3/entries/history/"+from, follower, "")
	var body struct{ Result []map[string]any }
	json.Unmarshal(w.Body.Bytes(), &body)
	newest := int64(body.Result[1]["srvModified"].(float64))
	if body.Result[1]["isValid"] != false {
		t.Errorf("deleted doc in history: %v", body.Result[1])
	}
	if w.Header().Get("ETag") != `W/"`+strconv.FormatInt(newest, 10)+`"` ||
		w.Header().Get("Last-Modified") != time.UnixMilli(newest).UTC().Format(http.TimeFormat) {
		t.Errorf("headers: %v", w.Header())
	}

	// Since 0 is not a date: 400, as Nightscout.
	if w := send(t, h, "GET", "/api/v3/entries/history/0", jwt, ""); w.Code != 400 {
		t.Errorf("history/0: %d %s", w.Code, w.Body)
	}
	// ISO date and seconds are accepted.
	if status, got := search(t, h, jwt, "/api/v3/entries/history/2000-01-02T00:00:00Z?limit=1"); status != 200 || got != "b" {
		t.Errorf("ISO + limit: %d %q", status, got)
	}
	if status, got := search(t, h, jwt, "/api/v3/entries/history/"+strconv.FormatInt(int64(first)/1000+1000, 10)); status != 200 || got != "" {
		t.Errorf("seconds in the future: %d %q", status, got)
	}

	// The header form: at or after, in whole seconds.
	header := "Last-Modified: " + time.UnixMilli(int64(first)).UTC().Format(http.TimeFormat)
	w = send(t, h, "GET", "/api/v3/entries/history", jwt, "", header)
	if !strings.Contains(w.Body.String(), `"identifier":"a"`) || !strings.Contains(w.Body.String(), `"identifier":"b"`) {
		t.Errorf("header form: %d %s", w.Code, w.Body)
	}
	if w := send(t, h, "GET", "/api/v3/entries/history", jwt, ""); w.Code != 400 ||
		jsonOf(t, w)["message"] != "Bad or missing Last-Modified header/parameter" {
		t.Errorf("no header: %d %s", w.Code, w.Body)
	}

	// Empty: [] and no ETag.
	w = send(t, h, "GET", "/api/v3/treatments/history/"+from, jwt, "")
	if strings.TrimSpace(w.Body.String()) != `{"status":200,"result":[]}` || w.Header().Get("ETag") != "" {
		t.Errorf("empty: %s %v", w.Body, w.Header())
	}
	// fields
	w = send(t, h, "GET", "/api/v3/entries/history/"+from+"?fields=sgv", jwt, "")
	if !strings.Contains(w.Body.String(), `"result":[{"sgv":110},{"sgv":100}]`) {
		t.Errorf("fields: %s", w.Body)
	}
}

func TestLastModified(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	// An entry dated in the future raises it. From the real clock: srvModified
	// is stamped with real time, not the test's fixed now.
	future := time.Now().Add(24 * time.Hour).UnixMilli()
	upload(t, h, jwt, "entries", `{"identifier":"a","date":`+strconv.FormatInt(future, 10)+`,"utcOffset":0,"app":"AAPS"}`)
	upload(t, h, jwt, "treatments", meal)

	w := send(t, h, "GET", "/api/v3/lastModified", jwt, "")
	var body struct {
		Status int
		Result struct {
			SrvDate     int64
			Collections map[string]float64
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	cols := body.Result.Collections
	if body.Result.SrvDate != now.UnixMilli() || len(cols) != 2 || int64(cols["entries"]) != future || cols["treatments"] < 1766577600000 {
		t.Errorf("lastModified = %s", w.Body)
	}
	if w := send(t, h, "GET", "/api/v3/lastModified", "", ""); w.Code != 401 {
		t.Errorf("no JWT: %d", w.Code)
	}
}

func TestEveryCommittedWriteIsPushed(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	follower := jwtFor(t, h, followerToken)
	push := lastPush

	upload(t, h, jwt, "treatments", meal)                                                                         // create
	send(t, h, "POST", "/api/v3/treatments", jwt, meal)                                                           // dedup: update
	send(t, h, "PATCH", "/api/v3/treatments/t1", jwt, `{"carbs":50}`)                                             // update
	send(t, h, "PATCH", "/api/v3/treatments/t1", jwt, `{"eventType":"x"}`)                                        // refused: nothing
	send(t, h, "PUT", "/api/v3/settings/s1", follower, `{"date":1766577600000,"utcOffset":0,"app":"AAPS"}`)       // create
	send(t, h, "PUT", "/api/v3/settings/s1", follower, `{"date":1766577600000,"utcOffset":0,"app":"AAPS","v":2}`) // update
	send(t, h, "DELETE", "/api/v3/treatments/t1", jwt, "")                                                        // delete
	send(t, h, "DELETE", "/api/v3/settings/s1?permanent=true", jwt, "")                                           // delete
	send(t, h, "DELETE", "/api/v3/settings/s1", jwt, "")                                                          // 404: nothing

	want := "create treatments t1|update treatments t1|update treatments t1|create settings s1|update settings s1|delete treatments t1|delete settings s1"
	if got := strings.Join(push.events, "|"); got != want {
		t.Errorf("pushed:\n got %s\nwant %s", got, want)
	}
}
