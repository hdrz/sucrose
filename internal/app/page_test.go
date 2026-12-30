package app_test

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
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
	profile    []byte
	switches   [][]byte
	logAsked   string
	quarters   []int64
	forecast   store.ForecastSettings
	forecastBy string
	size       int64
	units      string // "" reads as mgdl
	unitsBy    string
	alarms     *store.AlarmSettings // nil reads as the default
	alarmsBy   string
	basal      [][]byte // Temp Basal and the like, any time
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
func (f *fakeData) LatestProfile() ([]byte, error)                    { return f.profile, nil }
func (f *fakeData) ProfileSwitches() ([][]byte, error)                { return f.switches, nil }
func (f *fakeData) DataQuarters() ([]int64, error)                    { return f.quarters, nil }
func (f *fakeData) ForecastSettings() (store.ForecastSettings, error) { return f.forecast, nil }
func (f *fakeData) SetForecastSettings(s store.ForecastSettings, who string) error {
	f.forecast, f.forecastBy = s, who
	return nil
}
func (f *fakeData) DatabaseSize() (int64, error) { return f.size, nil }
func (f *fakeData) Units() (string, error) {
	if f.units == "" {
		return "mgdl", nil
	}
	return f.units, nil
}
func (f *fakeData) AlarmSettings() (store.AlarmSettings, error) {
	if f.alarms == nil {
		return store.DefaultAlarms, nil
	}
	return *f.alarms, nil
}
func (f *fakeData) SetAlarmSettings(a store.AlarmSettings, who string) error {
	f.alarms, f.alarmsBy = &a, who
	return nil
}
func (f *fakeData) BasalEvents(from, to int64) ([][]byte, error) { return f.basal, nil }
func (f *fakeData) SetUnits(u, who string) error {
	f.units, f.unitsBy = u, who
	return nil
}
func (f *fakeData) AuditLog(before int64, limit int, kind string) ([]store.AuditEntry, bool, error) {
	f.logAsked = fmt.Sprint(before, " ", limit, " ", kind)
	return []store.AuditEntry{{ID: 7, At: 1798463847337, Who: "cli", Action: "subject.token", Collection: "subjects",
		Identifier: "parent", Before: []byte(`{"name":"parent","role":"follower"}`), After: []byte(`{"name":"parent","role":"follower"}`)}}, true, nil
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
		ranges:   store.DefaultRanges,
		forecast: store.DefaultForecast,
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
	for _, path := range []string{"/", "/data", "/status", "/stats", "/admin", "/ranges", "/profile", "/log", "/settings", "/static/sucrose.js", "/static/uPlot.iife.min.js", "/nope"} {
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
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Referrer-Policy") != "same-origin" {
		t.Errorf("headers: %v", w.Header())
	}
}

func TestHomePageLoadsTheDesign(t *testing.T) {
	h, _ := newPage(t)
	body := get(h, "/").Body.String()
	for _, want := range []string{`src="/static/uPlot.iife.min.js"`, `src="/static/sucrose.js"`, `href="/static/sucrose.css"`,
		`id="view-now"`, `id="view-days"`, `id="view-stats"`, `href="/admin"`, `id="goalNote"`, `id="eventRows"`} {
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
		`"carbs":[[` + secs(2*time.Hour) + `,45]],"bolus":[[` + secs(2*time.Hour) + `,4.5]],"smb":[[` + secs(time.Hour) + `,0.25]],"basal":[]}` // no profile: no basal known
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
		`,"reservoir":120.5,"pumpBattery":80,"phoneBattery":87,"trend":"FortyFiveUp",` + defaultCurves + `}`
	if got := strings.TrimSpace(w.Body.String()); w.Code != 200 || got != want {
		t.Errorf("/status\n got %s\nwant %s", got, want)
	}
	// What is missing is left out.
	data.status, data.readings = nil, nil
	if got := strings.TrimSpace(get(h, "/status").Body.String()); got != `{`+defaultCurves+`}` {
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

func postAdmin(h http.Handler, form url.Values, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/admin", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, hdr := range headers {
		name, value, _ := strings.Cut(hdr, ": ")
		r.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func rangesForm(unit, veryLow, low, target, high, veryHigh string) url.Values {
	f := url.Values{"unit": {unit}, "veryLow": {veryLow}, "low": {low}, "high": {high}, "veryHigh": {veryHigh}}
	if target != "" {
		f.Set("target", target)
	}
	return f
}

func TestAdminPage(t *testing.T) {
	h, data := newPage(t)
	body := get(h, "/admin").Body.String()
	for _, want := range []string{`action="/admin"`, `name="target"`, `src="/static/admin.js"`, `id="view-profile"`, `id="view-log"`, `<p id="message" class="message" role="status"></p>`} {
		if !strings.Contains(body, want) {
			t.Errorf("admin page lacks %s", want)
		}
	}
	if strings.Contains(body, "sample.js") || strings.Contains(body, `required value="`) {
		t.Error("sample data, or values filled in without an error")
	}
	w := postAdmin(h, rangesForm("mgdl", "55", "72", "110", "160", "240"))
	if w.Code != 303 || w.Header().Get("Location") != "/admin?saved=1#ranges" {
		t.Fatalf("save: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if data.ranges != (store.Ranges{VeryLow: 55, Low: 72, Target: 110, High: 160, VeryHigh: 240}) || data.setBy != "alice" {
		t.Errorf("saved %+v by %q", data.ranges, data.setBy)
	}
	if !strings.Contains(get(h, "/admin?saved=1").Body.String(), `role="status">Saved.</p>`) {
		t.Error("no saved message")
	}
	// Entered in mmol/L, stored in whole mg/dL; a missing target is 100.
	postAdmin(h, rangesForm("mmol", "3.0", "3.9", "", "10.0", "13.9"))
	if data.ranges != store.DefaultRanges {
		t.Errorf("from mmol/L without a target: %+v", data.ranges)
	}
	data.size = 123_456_789
	if !strings.Contains(get(h, "/admin").Body.String(), "Database size 123.5 MB") {
		t.Error("no database size at the bottom")
	}
	if w := get(h, "/settings"); w.Code != 301 || w.Header().Get("Location") != "/admin" {
		t.Errorf("old address: %d %v", w.Code, w.Header())
	}
}

func TestAdminRefusals(t *testing.T) {
	h, data := newPage(t)
	before := data.ranges
	cases := []url.Values{
		rangesForm("mgdl", "70", "54", "100", "180", "250"), // order
		rangesForm("mgdl", "54", "70", "60", "180", "250"),  // target below low
		rangesForm("mgdl", "54", "70", "190", "180", "250"), // target above high
		rangesForm("mgdl", "54", "70", "100", "180", "180"), // equal
		rangesForm("mgdl", "10", "70", "100", "180", "250"), // too low
		rangesForm("mgdl", "54", "70", "100", "180", "900"), // too high
		rangesForm("mgdl", "x", "70", "100", "180", "250"),  // not a number
		rangesForm("furlongs", "54", "70", "100", "180", "250"),
	}
	for _, form := range cases {
		w := postAdmin(h, form)
		if w.Code != 400 || strings.Contains(w.Body.String(), `id="message" class="message" role="status"></p>`) {
			t.Errorf("%v: %d (want 400 with a message)", form, w.Code)
		}
	}
	// After an error the inputs keep what was typed.
	body := postAdmin(h, rangesForm("mgdl", "54", "70", "60", "180", "250")).Body.String()
	if !strings.Contains(body, `name="target" type="number" inputmode="decimal" required value="60"`) ||
		!strings.Contains(body, "The values must rise") {
		t.Errorf("error page: %s", body)
	}
	if w := postAdmin(h, rangesForm("mgdl", "55", "72", "110", "160", "240"), "Sec-Fetch-Site: cross-site"); w.Code != 403 {
		t.Errorf("cross-site POST: %d", w.Code)
	}
	if data.ranges != before {
		t.Errorf("a refused form changed the ranges: %+v", data.ranges)
	}
	if w := postAdmin(h, rangesForm("mgdl", "55", "72", "110", "160", "240")); w.Code != 303 {
		t.Errorf("valid after refusals: %d", w.Code)
	}
}

func TestRangesProfileAndLog(t *testing.T) {
	h, data := newPage(t)
	if got := strings.TrimSpace(get(h, "/ranges").Body.String()); got != `{"veryLow":54,"low":70,"target":100,"high":180,"veryHigh":250,"units":"mgdl"}` {
		t.Errorf("/ranges %s", got)
	}
	if got := strings.TrimSpace(get(h, "/profile").Body.String()); got != `{"profiles":null,"active":null,"switches":[]}` {
		t.Errorf("/profile without one: %s", got)
	}
	data.profile = []byte(`{"date":1,"defaultProfile":"Default","startDate":"2026-12-21T07:00:00.000Z","store":{"Default":{"dia":5}}}`)
	data.switches = [][]byte{[]byte(`{"date":` + strconv.FormatInt(ms(2*time.Hour), 10) + `,"eventType":"Profile Switch","profile":"Default","percentage":110,"duration":0}`)}
	body := get(h, "/profile").Body.String()
	for _, want := range []string{`"defaultProfile":"Default"`, `"profiles":{"Default":{"dia":5}}`, `"active":{"profile":"Default","percentage":110`} {
		if !strings.Contains(body, want) {
			t.Errorf("/profile lacks %s: %s", want, body)
		}
	}

	w := get(h, "/log?limit=20&before=99&kind=admin")
	if data.logAsked != "99 20 admin" || !strings.Contains(w.Body.String(), `"more":true`) ||
		!strings.Contains(w.Body.String(), `"before":{"name":"parent","role":"follower"}`) {
		t.Errorf("/log asked %q: %s", data.logAsked, w.Body)
	}
	get(h, "/log")
	if data.logAsked != "0 50 " {
		t.Errorf("/log defaults: %q", data.logAsked)
	}
	for _, q := range []string{"limit=0", "limit=500", "before=x", "kind=other"} {
		if w := get(h, "/log?"+q); w.Code != 400 {
			t.Errorf("/log?%s: %d", q, w.Code)
		}
	}
}

func TestStaticFiles(t *testing.T) {
	h, _ := newPage(t)
	cases := map[string]string{
		"/static/sucrose.js":        "text/javascript; charset=utf-8",
		"/static/admin.js":          "text/javascript; charset=utf-8",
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

func TestDaysWithData(t *testing.T) {
	h, data := newPage(t)
	at := func(s string) int64 { // a local time in Israel, as epoch ms
		loc, _ := time.LoadLocation("Asia/Jerusalem")
		d, _ := time.ParseInLocation("2006-01-02 15:04", s, loc)
		return d.UnixMilli()
	}
	data.quarters = []int64{
		at("2026-03-01 00:00"), at("2026-03-01 23:45"), // one day, its first and last quarter
		at("2026-03-03 01:30"),                         // 2 March has nothing
		at("2026-03-27 23:45"), at("2026-03-28 00:15"), // around the night of the change to summer time
	}
	w := get(h, "/days?tz=Asia/Jerusalem")
	want := `{"days":["2026-03-01","2026-03-03","2026-03-27","2026-03-28"]}`
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
		t.Errorf("days: %d %s, want %s", w.Code, w.Body, want)
	}
	// The same moments seen from UTC: 1 March 00:00 in Israel is still 28 February there.
	if body := get(h, "/days?tz=UTC").Body.String(); !strings.HasPrefix(body, `{"days":["2026-02-28",`) {
		t.Errorf("in UTC: %s", body)
	}
	data.quarters = nil
	if body := strings.TrimSpace(get(h, "/days?tz=UTC").Body.String()); body != `{"days":[]}` {
		t.Errorf("an empty database: %s", body)
	}
	for _, q := range []string{"", "tz=", "tz=Mars/Olympus"} {
		if w := get(h, "/days?"+q); w.Code != 400 {
			t.Errorf("/days?%s: %d, want 400", q, w.Code)
		}
	}
}

func TestTimelineTabOnEveryPage(t *testing.T) {
	h, _ := newPage(t)
	for _, path := range []string{"/", "/admin"} {
		body := get(h, path).Body.String()
		if !strings.Contains(body, "#timeline\"") || !strings.Contains(body, "</svg>Timeline</a>") || strings.Contains(body, "</svg>Now</a>") {
			t.Errorf("%s: the first tab must be Timeline (#timeline), not Now", path)
		}
	}
}

func TestOneMenuOnEveryPage(t *testing.T) {
	h, _ := newPage(t)
	menu := func(path string) string {
		body := get(h, path).Body.String()
		start, end := strings.Index(body, "<nav"), strings.Index(body, "</nav>")
		if start < 0 || end < start {
			t.Fatalf("%s has no menu", path)
		}
		return strings.ReplaceAll(body[start:end], ` aria-current="page"`, "") // the only allowed difference
	}
	if home, admin := menu("/"), menu("/admin"); home != admin {
		t.Errorf("the menus differ:\n/      %s\n/admin %s", home, admin)
	}
	if !strings.Contains(get(h, "/admin").Body.String(), `href="/admin" data-nav="admin" aria-current="page"`) {
		t.Error("on the admin page, Admin is not marked as the current tab")
	}
}

func TestUnitSwitchIsOnTheAdminPage(t *testing.T) {
	h, _ := newPage(t)
	if strings.Contains(get(h, "/").Body.String(), `id="units"`) {
		t.Error("the main page still has the unit switch")
	}
	admin := get(h, "/admin").Body.String()
	if !strings.Contains(admin, `id="units"`) || !strings.Contains(admin, `data-v="mmol"`) {
		t.Error("the admin page has no unit switch")
	}
}

// defaultCurves is how /status sends the default forecast settings.
const defaultCurves = `"curves":{"iob":{"on":true,"color":"#1e88e5"},"cob":{"on":true,"color":"#fb8c00"},` +
	`"uam":{"on":false,"color":"#c9bd60"},"zt":{"on":false,"color":"#00d2d2"}}`

func TestStatusForecast(t *testing.T) {
	h, data := newPage(t)
	forecastOf := func(status string) string {
		t.Helper()
		data.status = []byte(status)
		body := get(h, "/status").Body.String()
		var answer struct{ Forecast json.RawMessage }
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
		return string(answer.Forecast)
	}
	at := strconv.FormatInt(time.Date(2026, 12, 28, 11, 58, 0, 0, time.UTC).Unix(), 10)

	// AAPS's curves are in suggested.predBGs, from suggested.timestamp; aCOB (old AMA) is left out.
	got := forecastOf(`{"openaps":{"suggested":{"timestamp":"2026-12-28T11:58:00Z",
		"predBGs":{"IOB":[121,118,115],"COB":[121,125,131],"aCOB":[1,2],"ZT":[121,110]}}}}`)
	if want := `{"at":` + at + `,"iob":[121,118,115],"cob":[121,125,131],"zt":[121,110]}`; got != want {
		t.Errorf("suggested:\n got %s\nwant %s", got, want)
	}
	// When the loop acted, enacted carries the newer curves.
	got = forecastOf(`{"openaps":{"suggested":{"timestamp":"2026-12-28T11:53:00Z","predBGs":{"IOB":[1]}},
		"enacted":{"timestamp":"2026-12-28T11:58:00.000Z","predBGs":{"IOB":[121,119],"UAM":[121,124]}}}}`)
	if want := `{"at":` + at + `,"iob":[121,119],"uam":[121,124]}`; got != want {
		t.Errorf("enacted:\n got %s\nwant %s", got, want)
	}
	// A curve with something that is not a number is left out.
	got = forecastOf(`{"openaps":{"suggested":{"timestamp":"2026-12-28T11:58:00Z","predBGs":{"IOB":[121,"x"],"COB":[121]}}}}`)
	if want := `{"at":` + at + `,"cob":[121]}`; got != want {
		t.Errorf("odd value:\n got %s\nwant %s", got, want)
	}
	// Older than 15 minutes (the loop has stopped), no curves, or no time: no forecast.
	for _, status := range []string{
		`{"openaps":{"suggested":{"timestamp":"2026-12-28T11:44:59Z","predBGs":{"IOB":[121]}}}}`,
		`{"openaps":{"suggested":{"timestamp":"2026-12-28T11:58:00Z"}}}`,
		`{"openaps":{"suggested":{"predBGs":{"IOB":[121]}}}}`,
		`not json`,
	} {
		if got := forecastOf(status); got != "" {
			t.Errorf("%s: forecast %s, want none", status, got)
		}
	}
}

func postTo(h http.Handler, path string, form url.Values, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, hdr := range headers {
		name, value, _ := strings.Cut(hdr, ": ")
		r.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func curvesForm(on []string, colors ...string) url.Values {
	f := url.Values{}
	for _, k := range on {
		f.Set(k, "on")
	}
	for i, k := range []string{"iob", "cob", "uam", "zt"} {
		f.Set(k+"Color", colors[i])
	}
	return f
}

func TestForecastSettingsOnTheAdminPage(t *testing.T) {
	h, data := newPage(t)
	body := get(h, "/admin").Body.String()
	for _, want := range []string{`action="/admin/forecast"`,
		`name="iob" checked`, `name="cob" checked`, `name="uam">`, `name="zt">`, // IOB and COB on by default
		`name="iobColor" value="#1e88e5" data-default="#1e88e5"`, `name="ztColor" value="#00d2d2"`} {
		if !strings.Contains(body, want) {
			t.Errorf("admin page lacks %s", want)
		}
	}
	w := postTo(h, "/admin/forecast", curvesForm([]string{"iob", "uam"}, "#112233", "#FB8C00", "#c9bd60", "#00d2d2"))
	if w.Code != 303 || w.Header().Get("Location") != "/admin?saved=forecast#forecast" {
		t.Fatalf("save: %d %v %s", w.Code, w.Header(), w.Body)
	}
	want := store.ForecastSettings{IOB: store.Curve{On: true, Color: "#112233"}, COB: store.Curve{On: false, Color: "#fb8c00"},
		UAM: store.Curve{On: true, Color: "#c9bd60"}, ZT: store.Curve{On: false, Color: "#00d2d2"}}
	if data.forecast != want || data.forecastBy != "alice" {
		t.Errorf("saved %+v by %q", data.forecast, data.forecastBy)
	}
	if body := get(h, "/admin?saved=forecast").Body.String(); !strings.Contains(body, `id="curveMessage" class="message" role="status">Saved.</p>`) ||
		strings.Contains(body, `id="message" class="message" role="status">Saved.`) {
		t.Error("the saved message is not by the curves")
	}
	// A color that is not #rrggbb is refused, and nothing is saved.
	for _, bad := range []string{"red", "#12345", "#12345g", ""} {
		w := postTo(h, "/admin/forecast", curvesForm(nil, bad, "#fb8c00", "#c9bd60", "#00d2d2"))
		if w.Code != 400 || !strings.Contains(w.Body.String(), "colors must be") {
			t.Errorf("color %q: %d", bad, w.Code)
		}
	}
	if data.forecast != want {
		t.Errorf("a refused form changed the setting: %+v", data.forecast)
	}
	if w := postTo(h, "/admin/forecast", curvesForm(nil, "#000000", "#000000", "#000000", "#000000"), "Sec-Fetch-Site: cross-site"); w.Code != 403 {
		t.Errorf("cross-site post: %d, want 403", w.Code)
	}
}

// Over plain HTTP from another device (a phone on the home network) browsers
// send no Sec-Fetch-Site, so the cross-site check compares Origin with Host.
// Referrer-Policy same-origin lets a form post carry its real Origin there (with
// no-referrer, browsers send "Origin: null", and saving was refused).
func TestFormPostOverPlainHTTPFromAnotherDevice(t *testing.T) {
	h, _ := newPage(t)
	if p := get(h, "/admin").Header().Get("Referrer-Policy"); p != "same-origin" {
		t.Errorf("Referrer-Policy %q, want same-origin", p)
	}
	form := curvesForm([]string{"iob"}, "#1e88e5", "#fb8c00", "#c9bd60", "#00d2d2")
	r := httptest.NewRequest("POST", "http://192.168.1.23:8081/admin/forecast", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://192.168.1.23:8081")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 303 {
		t.Errorf("same origin, no Sec-Fetch-Site: %d %s, want 303", w.Code, w.Body)
	}
	r = httptest.NewRequest("POST", "http://192.168.1.23:8081/admin/forecast", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://evil.example")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Errorf("another site's origin: %d, want 403", w.Code)
	}
}

// The AGPL asks a changed version run for others to offer its source: every
// page links to it.
func TestEveryPageLinksToTheSource(t *testing.T) {
	h, _ := newPage(t)
	for _, path := range []string{"/", "/admin"} {
		if !strings.Contains(get(h, path).Body.String(), `<a href="https://github.com/hdrz/sucrose">Source</a>`) {
			t.Errorf("%s has no link to the source", path)
		}
	}
}

// The glucose unit is chosen on the Admin page for every browser: POST
// /admin/units, then /ranges carries it to both pages.
func TestUnitsOnTheAdminPage(t *testing.T) {
	h, data := newPage(t)
	if body := get(h, "/admin").Body.String(); !strings.Contains(body, `action="/admin/units"`) {
		t.Error("admin page has no units form")
	}
	w := postTo(h, "/admin/units", url.Values{"unit": {"mmol"}})
	if w.Code != 303 || w.Header().Get("Location") != "/admin#ranges" {
		t.Fatalf("save: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if data.units != "mmol" || data.unitsBy != "alice" {
		t.Errorf("saved %q by %q", data.units, data.unitsBy)
	}
	if got := get(h, "/ranges").Body.String(); !strings.Contains(got, `"units":"mmol"`) {
		t.Errorf("/ranges %s", got)
	}
	for _, bad := range []string{"", "mg", "MMOL"} {
		if w := postTo(h, "/admin/units", url.Values{"unit": {bad}}); w.Code != 400 {
			t.Errorf("unit %q: %d, want 400", bad, w.Code)
		}
	}
	if data.units != "mmol" {
		t.Errorf("a refused unit changed the setting: %q", data.units)
	}
	if w := postTo(h, "/admin/units", url.Values{"unit": {"mgdl"}}, "Sec-Fetch-Site: cross-site"); w.Code != 403 {
		t.Errorf("cross-site post: %d, want 403", w.Code)
	}
}

// The Alarms card: a checkbox per alarm, all on by default; POST /admin/alarms
// stores the ticked ones.
func TestAlarmSettingsOnTheAdminPage(t *testing.T) {
	h, data := newPage(t)
	body := get(h, "/admin").Body.String()
	for _, k := range []string{"urgentLow", "low", "high", "urgentHigh", "staleWarn", "staleUrgent", "loop", "reservoir", "pumpBattery", "phoneBattery"} {
		if !strings.Contains(body, `name="`+k+`" checked`) {
			t.Errorf("admin page: %s is not ticked", k)
		}
	}
	if !strings.Contains(body, "below low (70 mg/dL)") {
		t.Error("the low alarm does not name its limit")
	}
	data.units = "mmol"
	if !strings.Contains(get(h, "/admin").Body.String(), "below low (3.9 mmol/L)") {
		t.Error("the limit is not in the server's unit")
	}
	data.units = ""
	if !strings.Contains(body, `action="/admin/alarms"`) {
		t.Error("admin page has no alarms form")
	}
	form := url.Values{}
	for _, k := range []string{"urgentLow", "low", "urgentHigh", "staleUrgent", "reservoir"} {
		form.Set(k, "on")
	}
	w := postTo(h, "/admin/alarms", form)
	if w.Code != 303 || w.Header().Get("Location") != "/admin?saved=alarms#alarms" {
		t.Fatalf("save: %d %v %s", w.Code, w.Header(), w.Body)
	}
	want := store.AlarmSettings{UrgentLow: true, Low: true, UrgentHigh: true, StaleUrgent: true, Reservoir: true}
	if data.alarms == nil || *data.alarms != want || data.alarmsBy != "alice" {
		t.Errorf("saved %+v by %q", data.alarms, data.alarmsBy)
	}
	body = get(h, "/admin?saved=alarms").Body.String()
	if !strings.Contains(body, `id="alarmMessage" class="message" role="status">Saved.</p>`) || !strings.Contains(body, `name="high">`) {
		t.Error("after saving: no message by the alarms, or high still ticked")
	}
	if w := postTo(h, "/admin/alarms", form, "Sec-Fetch-Site: cross-site"); w.Code != 403 {
		t.Errorf("cross-site post: %d, want 403", w.Code)
	}
}

// /status carries the alarms in force, as the phones get them, and whether a
// phone snoozed them: the Timeline shows them as a banner.
func TestStatusAlarms(t *testing.T) {
	h, data := newPage(t)
	if got := get(h, "/status").Body.String(); strings.Contains(got, `"alarms"`) {
		t.Errorf("in range: %s", got)
	}
	data.readings = append(data.readings, store.Reading{Date: ms(time.Minute), SGV: 50, Direction: "SingleDown"})
	if got := get(h, "/status").Body.String(); !strings.Contains(got, `"alarms":[{"level":2,"title":"Urgent LOW 50 mg/dL","snoozed":false}]`) {
		t.Errorf("low: %s", got)
	}
	snoozed := app.New(app.Config{User: fixedUser("alice"), Now: func() time.Time { return pageNow }, Data: data,
		AlarmSnoozed: func(level int, group string) bool { return level == 2 && group == "default" }})
	if got := get(snoozed, "/status").Body.String(); !strings.Contains(got, `"snoozed":true`) {
		t.Errorf("snoozed: %s", got)
	}
}

// Saving the ranges, the unit or the alarm switches tells the alarms at once.
func TestSavingSettingsTellsTheAlarms(t *testing.T) {
	data := &fakeData{ranges: store.DefaultRanges}
	told := 0
	h := app.New(app.Config{User: fixedUser("alice"), Now: func() time.Time { return pageNow }, Data: data,
		AlarmsChanged: func() { told++ }})
	postTo(h, "/admin/alarms", url.Values{"low": {"on"}})
	postTo(h, "/admin/units", url.Values{"unit": {"mmol"}})
	postAdmin(h, url.Values{"unit": {"mgdl"}, "veryLow": {"55"}, "low": {"70"}, "target": {"100"}, "high": {"180"}, "veryHigh": {"250"}})
	postTo(h, "/admin/units", url.Values{"unit": {"bad"}}) // refused: nothing to tell
	if told != 3 {
		t.Errorf("told %d times, want 3", told)
	}
}

// The basal: /data sends it as segments [from, to, rate, scheduled, temp] up to
// now, /status the rate now.
func TestBasalOnTheTimeline(t *testing.T) {
	h, data := newPage(t)
	data.profile = []byte(`{"defaultProfile":"luli","store":{"luli":{"timezone":"UTC","basal":[{"time":"00:00","value":0.8}]}}}`)
	data.basal = [][]byte{[]byte(`{"date":` + strconv.FormatInt(ms(30*time.Minute), 10) + `,"eventType":"Temp Basal","absolute":1.5,"duration":60}`)}
	from, to := pageNow.Add(-2*time.Hour).Unix(), pageNow.Add(time.Hour).Unix()
	var d struct {
		Basal [][5]float64 `json:"basal"`
	}
	if err := json.Unmarshal(get(h, fmt.Sprintf("/data?from=%d&to=%d", from, to)).Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	want := [][5]float64{
		{float64(from), float64(pageNow.Add(-30 * time.Minute).Unix()), 0.8, 0.8, 0},
		{float64(pageNow.Add(-30 * time.Minute).Unix()), float64(pageNow.Unix()), 1.5, 0.8, 1}, // up to now, not the hour after
	}
	if fmt.Sprint(d.Basal) != fmt.Sprint(want) {
		t.Errorf("basal %v, want %v", d.Basal, want)
	}
	if got := get(h, "/status").Body.String(); !strings.Contains(got, `"basal":{"rate":1.5,"scheduled":0.8,"temp":true}`) {
		t.Errorf("status: %s", got)
	}
}
