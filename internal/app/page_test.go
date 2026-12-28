package app_test

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"sucrose/internal/app"
	"sucrose/internal/store"
)

// fakeData is the store as the page sees it.
type fakeData struct {
	readings   []store.Reading // oldest first
	treatments []store.Treatment
	status     []byte
	ranges     store.Ranges
	setBy      string
	askedFrom  int64
}

func (f *fakeData) Glucose(from, to int64) ([]store.Reading, error) {
	f.askedFrom = from
	var out []store.Reading
	for _, r := range f.readings {
		if r.Date >= from && r.Date <= to {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fakeData) LatestGlucose(n int) ([]store.Reading, error) {
	var out []store.Reading
	for i := len(f.readings) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, f.readings[i])
	}
	return out, nil
}

func (f *fakeData) Treatments(from, to int64) ([]store.Treatment, error) { return f.treatments, nil }
func (f *fakeData) LatestDeviceStatus() ([]byte, error)                  { return f.status, nil }
func (f *fakeData) Ranges() (store.Ranges, error)                        { return f.ranges, nil }
func (f *fakeData) SetRanges(r store.Ranges, who string) error {
	f.ranges, f.setBy = r, who
	return nil
}

var pageNow = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

func ms(ago time.Duration) int64 { return pageNow.Add(-ago).UnixMilli() }

func newPage(t *testing.T) (http.Handler, *fakeData) {
	t.Helper()
	data := &fakeData{
		readings: []store.Reading{
			{Date: ms(20 * time.Hour), SGV: 90},
			{Date: ms(10 * time.Minute), SGV: 117, Direction: "Flat"},
			{Date: ms(5 * time.Minute), SGV: 121, Direction: "FortyFiveUp"},
		},
		treatments: []store.Treatment{
			{Date: ms(2 * time.Hour), EventType: "Meal Bolus", Carbs: 45, Insulin: 4.5},
			{Date: ms(time.Hour), EventType: "Correction Bolus", Insulin: 0.25, SMB: true},
		},
		status: []byte(`{"openaps":{"iob":{"iob":1.25},"suggested":{"COB":12,"timestamp":"2026-12-28T11:58:00Z"},
			"enacted":{"timestamp":"2026-12-28T11:59:00.000Z"}},"pump":{"reservoir":120.5,"battery":{"percent":80}},
			"uploaderBattery":87}`),
		ranges: store.DefaultRanges,
	}
	h := app.New(app.Config{User: fixedUser("alice"), Now: func() time.Time { return pageNow }, Data: data})
	return h, data
}

func get(h http.Handler, path string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	for _, hdr := range headers {
		name, value, _ := strings.Cut(hdr, ": ")
		r.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestEveryPathNeedsTheLogin(t *testing.T) {
	h := app.New(app.Config{User: noUser, Data: &fakeData{}})
	for _, path := range []string{"/", "/data", "/status", "/stats", "/settings", "/static/sucrose.js", "/static/uPlot.iife.min.js", "/nope"} {
		if w := get(h, path); w.Code != 401 {
			t.Errorf("%s without login: %d", path, w.Code)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	h, _ := newPage(t)
	w := get(h, "/")
	csp := w.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "script-src 'self'", "frame-ancestors 'none'", "object-src 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP allows inline code: %q", csp)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("headers: %v", w.Header())
	}
}

func TestHomePageLoadsTheDesign(t *testing.T) {
	h, data := newPage(t)
	data.ranges = store.Ranges{VeryLow: 55, Low: 72, High: 160, VeryHigh: 240}
	body := get(h, "/").Body.String()
	for _, want := range []string{`src="/static/uPlot.iife.min.js"`, `src="/static/sucrose.js"`, `href="/static/sucrose.css"`,
		`id="view-now"`, `id="view-days"`, `id="view-stats"`, `href="/settings"`,
		`data-very-low="55" data-low="72" data-high="160" data-very-high="240"`} {
		if !strings.Contains(body, want) {
			t.Errorf("home lacks %s", want)
		}
	}
	if strings.Contains(body, "sample.js") || strings.Contains(body, "<script>") || strings.Contains(body, " onclick=") || strings.Contains(body, ` style="`) {
		t.Error("sample data, inline script or style attribute on the page")
	}
}

// dataURL asks for the time span from..to (durations before pageNow).
func dataURL(from, to time.Duration) string {
	sec := func(d time.Duration) string { return strconv.FormatInt(pageNow.Add(-d).Unix(), 10) }
	return "/data?from=" + sec(from) + "&to=" + sec(to)
}

func TestData(t *testing.T) {
	h, data := newPage(t)
	w := get(h, dataURL(6*time.Hour, 0))
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
	}
	if data.askedFrom != ms(6*time.Hour) {
		t.Errorf("asked from %d, want 6 h ago", data.askedFrom)
	}
	// pairs of [Unix seconds, value]; SMBs apart from boluses
	want := `{"glucose":[[` + secs(10*time.Minute) + `,117],[` + secs(5*time.Minute) + `,121]],` +
		`"carbs":[[` + secs(2*time.Hour) + `,45]],"bolus":[[` + secs(2*time.Hour) + `,4.5]],"smb":[[` + secs(time.Hour) + `,0.25]]}`
	if got := strings.TrimSpace(w.Body.String()); got != want {
		t.Errorf("/data\n got %s\nwant %s", got, want)
	}
}

func secs(ago time.Duration) string { return strconv.FormatInt(pageNow.Add(-ago).Unix(), 10) }

func TestDataToIsExcluded(t *testing.T) {
	h, _ := newPage(t)
	// to = the newest reading's time: it is not included
	body := get(h, dataURL(6*time.Hour, 5*time.Minute)).Body.String()
	if strings.Contains(body, ",121]") || !strings.Contains(body, ",117]") {
		t.Errorf("to must be excluded: %s", body)
	}
}

func TestDataRefusals(t *testing.T) {
	h, _ := newPage(t)
	for _, q := range []string{"", "from=1&to=x", "from=100&to=100", "from=200&to=100", "from=-5&to=100",
		"from=0&to=" + strconv.Itoa(401*86400)} {
		if w := get(h, "/data?"+q); w.Code != 400 {
			t.Errorf("%q: %d", q, w.Code)
		}
	}
	if w := get(h, "/data?from=0&to="+strconv.Itoa(400*86400)); w.Code != 200 {
		t.Errorf("400 days: %d", w.Code)
	}
}

func TestDataIsGzippedWhenAccepted(t *testing.T) {
	h, _ := newPage(t)
	w := get(h, dataURL(6*time.Hour, 0), "Accept-Encoding: gzip, deflate, br")
	if w.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(w.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("headers %v", w.Header())
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(zr)
	if !strings.Contains(string(b), `"glucose":[[`) {
		t.Errorf("unzipped: %s", b)
	}
}

func TestStatus(t *testing.T) {
	h, data := newPage(t)
	w := get(h, "/status")
	want := `{"iob":1.25,"cob":12,"loop":` + strconv.FormatInt(time.Date(2026, 12, 28, 11, 59, 0, 0, time.UTC).Unix(), 10) +
		`,"reservoir":120.5,"pumpBattery":80,"phoneBattery":87,"trend":"FortyFiveUp"}`
	if got := strings.TrimSpace(w.Body.String()); w.Code != 200 || got != want {
		t.Errorf("/status\n got %s\nwant %s", got, want)
	}
	// What is missing is left out.
	data.status, data.readings = nil, nil
	if got := strings.TrimSpace(get(h, "/status").Body.String()); got != `{}` {
		t.Errorf("nothing known: %s", got)
	}
}

func post(h http.Handler, form url.Values, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/settings", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, hdr := range headers {
		name, value, _ := strings.Cut(hdr, ": ")
		r.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestSettingsForm(t *testing.T) {
	h, data := newPage(t)
	body := get(h, "/settings").Body.String()
	for _, want := range []string{`name="veryLow"`, `value="54"`, `value="250"`, `name="unit"`, `method="post"`} {
		if !strings.Contains(body, want) {
			t.Errorf("form lacks %s", want)
		}
	}

	w := post(h, url.Values{"unit": {"mgdl"}, "veryLow": {"55"}, "low": {"72"}, "high": {"160"}, "veryHigh": {"240"}})
	if w.Code != 303 || w.Header().Get("Location") != "/settings?saved=1" {
		t.Fatalf("save: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if data.ranges != (store.Ranges{VeryLow: 55, Low: 72, High: 160, VeryHigh: 240}) || data.setBy != "alice" {
		t.Errorf("saved %+v by %q", data.ranges, data.setBy)
	}
	if !strings.Contains(get(h, "/settings?saved=1").Body.String(), "Saved.") {
		t.Error("no saved message")
	}

	// Entered in mmol/L, stored in mg/dL.
	post(h, url.Values{"unit": {"mmol"}, "veryLow": {"3.0"}, "low": {"3.9"}, "high": {"10.0"}, "veryHigh": {"13.9"}})
	if data.ranges != (store.Ranges{VeryLow: 54, Low: 70, High: 180, VeryHigh: 250}) {
		t.Errorf("from mmol/L: %+v", data.ranges)
	}
}

func TestSettingsRefusals(t *testing.T) {
	h, data := newPage(t)
	before := data.ranges
	cases := []url.Values{
		{"unit": {"mgdl"}, "veryLow": {"70"}, "low": {"54"}, "high": {"180"}, "veryHigh": {"250"}}, // order
		{"unit": {"mgdl"}, "veryLow": {"54"}, "low": {"70"}, "high": {"180"}, "veryHigh": {"180"}}, // equal
		{"unit": {"mgdl"}, "veryLow": {"10"}, "low": {"70"}, "high": {"180"}, "veryHigh": {"250"}}, // too low
		{"unit": {"mgdl"}, "veryLow": {"54"}, "low": {"70"}, "high": {"180"}, "veryHigh": {"900"}}, // too high
		{"unit": {"mgdl"}, "veryLow": {"x"}, "low": {"70"}, "high": {"180"}, "veryHigh": {"250"}},  // not a number
		{"unit": {"furlongs"}, "veryLow": {"54"}, "low": {"70"}, "high": {"180"}, "veryHigh": {"250"}},
	}
	for _, form := range cases {
		w := post(h, form)
		if w.Code != 400 || !strings.Contains(w.Body.String(), `class="error"`) {
			t.Errorf("%v: %d", form, w.Code)
		}
	}
	// Another site's form is refused (CrossOriginProtection).
	w := post(h, url.Values{"unit": {"mgdl"}, "veryLow": {"55"}, "low": {"72"}, "high": {"160"}, "veryHigh": {"240"}},
		"Sec-Fetch-Site: cross-site")
	if w.Code != 403 {
		t.Errorf("cross-site POST: %d", w.Code)
	}
	if data.ranges != before {
		t.Errorf("a refused form changed the ranges: %+v", data.ranges)
	}
}

func TestStaticFiles(t *testing.T) {
	h, _ := newPage(t)
	cases := map[string]string{
		"/static/sucrose.js":        "text/javascript; charset=utf-8",
		"/static/settings.js":       "text/javascript; charset=utf-8",
		"/static/uPlot.iife.min.js": "text/javascript; charset=utf-8",
		"/static/sucrose.css":       "text/css; charset=utf-8",
		"/static/icon.svg":          "image/svg+xml",
	}
	for path, ct := range cases {
		w := get(h, path)
		if w.Code != 200 || w.Header().Get("Content-Type") != ct || w.Body.Len() == 0 || w.Header().Get("ETag") == "" {
			t.Errorf("%s: %d %q", path, w.Code, w.Header().Get("Content-Type"))
			continue
		}
		if again := get(h, path, "If-None-Match: "+w.Header().Get("ETag")); again.Code != 304 {
			t.Errorf("%s with its ETag: %d", path, again.Code)
		}
	}
	for _, path := range []string{"/static/nope.js", "/static/", "/static/uPlot-LICENSE.txt.bak"} {
		if w := get(h, path); w.Code != 404 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	// A path that climbs out of /static/ is cleaned by the router (a redirect),
	// never served from outside the embedded files.
	if w := get(h, "/static/../web.go"); w.Code == 200 {
		t.Errorf("/static/../web.go served: %s", w.Body)
	}
}

func TestStats(t *testing.T) {
	h, data := newPage(t)
	w := get(h, "/stats?days=7&tz=Europe/Berlin")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// 2 × 7 whole days before today (local midnight in Berlin) are read
	berlin, _ := time.LoadLocation("Europe/Berlin")
	today := time.Date(2026, 12, 28, 0, 0, 0, 0, berlin)
	if data.askedFrom != today.AddDate(0, 0, -14).UnixMilli() {
		t.Errorf("asked from %d, want 14 days before Berlin's midnight", data.askedFrom)
	}
	body := w.Body.String()
	for _, want := range []string{`"days":7`, `"first":"2026-12-21"`, `"last":"2026-12-27"`, `"daily":[{"date":"2026-12-21"`, `"events":`} {
		if !strings.Contains(body, want) {
			t.Errorf("/stats lacks %s: %s", want, body)
		}
	}
	for _, q := range []string{"days=8&tz=UTC", "days=7", "days=7&tz=Mars/Olympus", "days=abc&tz=UTC"} {
		if w := get(h, "/stats?"+q); w.Code != 400 {
			t.Errorf("%s: %d", q, w.Code)
		}
	}
}
