package nsapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// treatment is what AAPS sends for a meal bolus (docs/nightscout-api-v3.md).
const treatment = `{"date":1766577600000,"utcOffset":60,"app":"AAPS","device":"openaps://samsung SM-G970F",
	"eventType":"Meal Bolus","carbs":45,"insulin":4.50,"enteredBy":"alice","pumpId":9007199254740993123}`

// treatmentID is Nightscout's identifier for treatment.
const treatmentID = "9be509ce-f1e6-517f-887b-a32abf7f5c65"

// send makes a request with a bearer JWT (when jwt != ""), optional extra
// headers ("Name: value") and body, and returns the recorder.
func send(t *testing.T, h http.Handler, method, path, jwt, body string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if jwt != "" {
		r.Header.Set("Authorization", "Bearer "+jwt)
	}
	r.Header.Set("Content-Type", "application/json")
	for _, hdr := range headers {
		name, value, _ := strings.Cut(hdr, ": ")
		r.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// jsonOf decodes a recorder's body.
func jsonOf(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return m
}

func TestCreateThenRead(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)

	w := send(t, h, "POST", "/api/v3/treatments", jwt, treatment)
	body := jsonOf(t, w)
	if w.Code != 201 || body["status"] != float64(201) || body["identifier"] != treatmentID {
		t.Fatalf("create: %d %v", w.Code, body)
	}
	lastModified, _ := body["lastModified"].(float64)
	if lastModified == 0 || len(body) != 3 {
		t.Errorf("create body = %v, want status, identifier, lastModified", body)
	}
	if loc := w.Header().Get("Location"); loc != "/api/v3/treatments/"+treatmentID {
		t.Errorf("Location = %q", loc)
	}
	if lm := w.Header().Get("Last-Modified"); lm != time.UnixMilli(int64(lastModified)).UTC().Format(http.TimeFormat) {
		t.Errorf("Last-Modified = %q", lm)
	}

	w = send(t, h, "GET", "/api/v3/treatments/"+treatmentID, jwt, "")
	if w.Code != 200 {
		t.Fatalf("read: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), `"pumpId":9007199254740993123`) || !strings.Contains(w.Body.String(), `"insulin":4.50`) {
		t.Errorf("numbers changed: %s", w.Body)
	}
	result := jsonOf(t, w)["result"].(map[string]any)
	want := map[string]any{
		"identifier": treatmentID, "eventType": "Meal Bolus", "carbs": float64(45), "app": "AAPS",
		"created_at": "2025-12-24T12:00:00.000Z", "subject": "phone", "utcOffset": float64(60),
		"srvModified": lastModified, "srvCreated": lastModified,
	}
	for k, v := range want {
		if result[k] != v {
			t.Errorf("result[%s] = %v, want %v", k, result[k], v)
		}
	}
}

func TestCreateSameDocAgainIsADeduplication(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	first := jsonOf(t, send(t, h, "POST", "/api/v3/treatments", jwt, treatment))

	changed := strings.Replace(treatment, `"carbs":45`, `"carbs":50`, 1)
	w := send(t, h, "POST", "/api/v3/treatments", jwt, changed)
	body := jsonOf(t, w)
	if w.Code != 200 || body["isDeduplication"] != true || body["identifier"] != treatmentID ||
		body["lastModified"].(float64) <= first["lastModified"].(float64) {
		t.Errorf("second create: %d %v (first %v)", w.Code, body, first)
	}
	if w.Header().Get("Location") != "/api/v3/treatments/"+treatmentID {
		t.Errorf("Location = %q", w.Header().Get("Location"))
	}
	result := jsonOf(t, send(t, h, "GET", "/api/v3/treatments/"+treatmentID, jwt, ""))["result"].(map[string]any)
	if result["carbs"] != float64(50) || result["srvCreated"] != first["lastModified"] {
		t.Errorf("after dedup: %v", result)
	}
}

func TestCreateKeepsTheClientsIdentifier(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	doc := `{"identifier":"aaps-1234","date":1766577600000,"utcOffset":0,"app":"AAPS","sgv":120,"type":"sgv"}`
	if body := jsonOf(t, send(t, h, "POST", "/api/v3/entries", jwt, doc)); body["identifier"] != "aaps-1234" {
		t.Errorf("create: %v", body)
	}
	// Same identifier, different date: date may not change.
	moved := strings.Replace(doc, "1766577600000", "1766577660000", 1)
	w := send(t, h, "POST", "/api/v3/entries", jwt, moved)
	if body := jsonOf(t, w); w.Code != 400 || body["message"] != "Field date cannot be modified by the client" {
		t.Errorf("moved: %d %v", w.Code, body)
	}
}

func TestCreateRefusals(t *testing.T) {
	h, _ := newAPI(t)
	uploader := jwtFor(t, h, uploaderToken)
	follower := jwtFor(t, h, followerToken)
	big := `{"app":"AAPS","notes":"` + strings.Repeat("x", 1<<20) + `"}`

	cases := []struct {
		name, path, jwt, body string
		status                int
		message               string
	}{
		{"no JWT", "/api/v3/treatments", "", treatment, 401, "Missing or bad access token or JWT"},
		{"follower writes treatments", "/api/v3/treatments", follower, treatment, 403, "Missing permission api:treatments:create"},
		{"empty body", "/api/v3/treatments", uploader, "", 400, "Bad or missing request body"},
		{"empty object", "/api/v3/treatments", uploader, "{}", 400, "Bad or missing request body"},
		{"array", "/api/v3/treatments", uploader, "[" + treatment + "]", 400, "Bad or missing request body"},
		{"broken JSON", "/api/v3/treatments", uploader, `{"date":`, 400, "Bad or missing request body"},
		{"no app", "/api/v3/treatments", uploader, `{"date":1766577600000,"utcOffset":0}`, 400, "Bad or missing app field"},
		{"no date", "/api/v3/treatments", uploader, `{"app":"AAPS","utcOffset":0}`, 400, "Bad or missing date field"},
		{"over 1 MB", "/api/v3/treatments", uploader, big, 413, "Request body too large"},
		{"unknown collection", "/api/v3/boluses", uploader, treatment, 404, "Bad operation or collection"},
	}
	for _, c := range cases {
		w := send(t, h, "POST", c.path, c.jwt, c.body)
		body := jsonOf(t, w)
		if w.Code != c.status || body["status"] != float64(c.status) || body["message"] != c.message {
			t.Errorf("%s: %d %v, want %d %q", c.name, w.Code, body, c.status, c.message)
		}
	}
}

func TestFollowerMayWriteSettings(t *testing.T) {
	h, _ := newAPI(t)
	follower := jwtFor(t, h, followerToken)
	doc := `{"identifier":"aaps_clientcontrol_x","date":1766577600000,"utcOffset":0,"app":"AAPS","payload":"…"}`
	if w := send(t, h, "POST", "/api/v3/settings", follower, doc); w.Code != 201 {
		t.Errorf("create settings: %d %s", w.Code, w.Body)
	}
	if w := send(t, h, "POST", "/api/v3/settings", follower, doc); w.Code != 200 {
		t.Errorf("replace settings: %d %s", w.Code, w.Body)
	}
}

func TestReadAnswers(t *testing.T) {
	h, _ := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	created := jsonOf(t, send(t, h, "POST", "/api/v3/treatments", jwt, treatment))
	deleted := `{"identifier":"gone","date":1766577600000,"utcOffset":0,"app":"AAPS","isValid":false}`
	send(t, h, "POST", "/api/v3/treatments", jwt, deleted)
	modified := time.UnixMilli(int64(created["lastModified"].(float64))).UTC()

	path := "/api/v3/treatments/" + treatmentID
	cases := []struct {
		name, path, jwt string
		headers         []string
		status          int
		body            string // "" = do not compare
	}{
		{"unknown", "/api/v3/treatments/nope", jwt, nil, 404, `{"status":404}`},
		{"deleted", "/api/v3/treatments/gone", jwt, nil, 410, `{"status":410}`},
		{"no JWT", path, "", nil, 401, ""},
		{"unknown collection", "/api/v3/boluses/" + treatmentID, jwt, nil, 404, `{"message":"Bad operation or collection","status":404}`},
		{".json extension", path + ".json", jwt, nil, 200, ""},
		{".csv extension", path + ".csv", jwt, nil, 406, `{"message":"Unsupported output format requested","status":406}`},
		{"Accept: text/csv", path, jwt, []string{"Accept: text/csv"}, 406, ""},
		{"browser Accept", path, jwt, []string{"Accept: text/html,application/xhtml+xml,*/*;q=0.8"}, 200, ""},
		{"not modified since", path, jwt, []string{"If-Modified-Since: " + modified.Add(time.Second).Format(http.TimeFormat)}, 304, ""},
		{"modified since", path, jwt, []string{"If-Modified-Since: " + modified.Add(-time.Second).Format(http.TimeFormat)}, 200, ""},
	}
	for _, c := range cases {
		w := send(t, h, "GET", c.path, c.jwt, "", c.headers...)
		if w.Code != c.status {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.status)
			continue
		}
		if c.body != "" {
			var got any
			json.Unmarshal(w.Body.Bytes(), &got)
			norm, _ := json.Marshal(got)
			if string(norm) != c.body {
				t.Errorf("%s: body %s, want %s", c.name, norm, c.body)
			}
		}
	}
}
