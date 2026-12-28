package app_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	for _, path := range []string{"/", "/data", "/settings", "/static/app.js", "/static/uPlot.iife.min.js", "/nope"} {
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

func TestHomePageLoadsTheScripts(t *testing.T) {
	h, _ := newPage(t)
	body := get(h, "/").Body.String()
	for _, want := range []string{`src="/static/uPlot.iife.min.js"`, `src="/static/app.js"`, `id="chart"`, `data-hours="168"`, `href="/settings"`} {
		if !strings.Contains(body, want) {
			t.Errorf("home lacks %s", want)
		}
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, " onclick=") {
		t.Error("inline script on the page")
	}
}

func TestData(t *testing.T) {
	h, data := newPage(t)
	w := get(h, "/data?hours=6")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
	}
	if data.askedFrom != ms(6*time.Hour) {
		t.Errorf("asked from %d, want 6 h ago", data.askedFrom)
	}
	var d struct {
		Now, From, To int64
		Glucose       struct {
			T []float64
			V []float64
		}
		Carbs struct {
			T []float64
			G []float64
		}
		Bolus struct {
			T, U []float64
			SMB  []bool
		}
		Current *struct {
			T         int64
			V         float64
			Direction string
			Delta     *float64
		}
		Status *struct {
			IOB, COB, Reservoir, PumpBattery, PhoneBattery *float64
			LoopAt                                         int64
		}
		Ranges store.Ranges
	}
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.From != ms(6*time.Hour) || d.To != pageNow.UnixMilli() || d.Now != pageNow.UnixMilli() {
		t.Errorf("window %d–%d now %d", d.From, d.To, d.Now)
	}
	// times in seconds (uPlot's unit), values in mg/dL
	if len(d.Glucose.T) != 2 || d.Glucose.T[1] != float64(ms(5*time.Minute))/1000 || d.Glucose.V[1] != 121 {
		t.Errorf("glucose %+v", d.Glucose)
	}
	if len(d.Carbs.T) != 1 || d.Carbs.G[0] != 45 || len(d.Bolus.T) != 2 || d.Bolus.U[1] != 0.25 || !d.Bolus.SMB[1] || d.Bolus.SMB[0] {
		t.Errorf("carbs %+v bolus %+v", d.Carbs, d.Bolus)
	}
	if d.Current == nil || d.Current.V != 121 || d.Current.Direction != "FortyFiveUp" || d.Current.Delta == nil || *d.Current.Delta != 4 {
		t.Errorf("current %+v", d.Current)
	}
	s := d.Status
	if s == nil || *s.IOB != 1.25 || *s.COB != 12 || *s.Reservoir != 120.5 || *s.PumpBattery != 80 || *s.PhoneBattery != 87 ||
		s.LoopAt != time.Date(2026, 12, 28, 11, 59, 0, 0, time.UTC).UnixMilli() {
		t.Errorf("status %+v", s)
	}
	if d.Ranges != store.DefaultRanges {
		t.Errorf("ranges %+v", d.Ranges)
	}
}

func TestDataEdgeCases(t *testing.T) {
	h, data := newPage(t)
	for _, q := range []string{"hours=5", "hours=abc", "hours=0"} {
		if w := get(h, "/data?"+q); w.Code != 400 {
			t.Errorf("%s: %d", q, w.Code)
		}
	}
	get(h, "/data") // default 6 h
	if data.askedFrom != ms(6*time.Hour) {
		t.Errorf("default window from %d", data.askedFrom)
	}
	// A gap of more than 15 minutes: no delta. No device status: no status.
	data.readings = []store.Reading{{Date: ms(40 * time.Minute), SGV: 100}, {Date: ms(5 * time.Minute), SGV: 130}}
	data.status = nil
	body := get(h, "/data?hours=3").Body.String()
	if !strings.Contains(body, `"delta":null`) || !strings.Contains(body, `"status":null`) {
		t.Errorf("gap / no status: %s", body)
	}
	data.readings = nil
	if body := get(h, "/data?hours=3").Body.String(); !strings.Contains(body, `"current":null`) || !strings.Contains(body, `"t":[]`) {
		t.Errorf("no readings: %s", body)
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
		"/static/app.js":            "text/javascript; charset=utf-8",
		"/static/uPlot.iife.min.js": "text/javascript; charset=utf-8",
		"/static/app.css":           "text/css; charset=utf-8",
		"/static/uPlot.min.css":     "text/css; charset=utf-8",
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
