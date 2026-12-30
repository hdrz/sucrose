package app

// The Admin page (the page design's admin.html): the ranges form, and the
// JSON its script reads: /ranges, /profile, /log (docs/design.md, "Admin page").

import (
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"sucrose/internal/profile"
	"sucrose/internal/store"
)

const mmolFactor = 18.0182 // mg/dL per mmol/L, as Nightscout

// Limits for a sane range setting, in mg/dL.
const (
	minLimit = 30
	maxLimit = 400
)

// adminView fills admin.html: the server's message, and after an error the
// values as they were typed (the page script keeps filled-in fields).
type adminView struct {
	User    string
	Message string
	Values  map[string]string // form field → text; nil to let the script load /ranges
	Size    string            // the database size, "12.3 MB"; "" when unknown

	Curves       []curveView // the forecast curves form
	CurveMessage string      // its error or "Saved."

	Alarms       []alarmView // the alarms form
	AlarmMessage string      // its error or "Saved."
}

// alarmView is one row of the alarms form.
type alarmView struct {
	Key, Name, About string
	On               bool
}

// glucoseText writes mg/dL in the server's unit: "70 mg/dL" or "3.9 mmol/L".
func glucoseText(mgdl int, units string) string {
	if units == "mmol" {
		return fmt.Sprintf("%.1f mmol/L", float64(mgdl)/mmolFactor)
	}
	return fmt.Sprintf("%d mg/dL", mgdl)
}

// alarmRows lists the alarms as the form shows them; the limits come from the ranges.
func alarmRows(a store.AlarmSettings, r store.Ranges, units string) []alarmView {
	return []alarmView{
		{"urgentLow", "Urgent low", "below very low (" + glucoseText(r.VeryLow, units) + ")", a.UrgentLow},
		{"low", "Low", "below low (" + glucoseText(r.Low, units) + ")", a.Low},
		{"high", "High", "above high (" + glucoseText(r.High, units) + ")", a.High},
		{"urgentHigh", "Urgent high", "above very high (" + glucoseText(r.VeryHigh, units) + ")", a.UrgentHigh},
		{"staleWarn", "No data", "no new reading for 15 minutes", a.StaleWarn},
		{"staleUrgent", "No data, urgent", "no new reading for 30 minutes", a.StaleUrgent},
		{"loop", "Loop", "no loop run for 30 minutes (urgent after 60)", a.Loop},
		{"reservoir", "Reservoir", "below 10 U (urgent below 5)", a.Reservoir},
		{"pumpBattery", "Pump battery", "below 30% (urgent below 20%)", a.PumpBattery},
		{"phoneBattery", "Phone battery", "below 30% (urgent below 20%), not while charging", a.PhoneBattery},
	}
}

// curveView is one row of the forecast curves form.
type curveView struct {
	Key, Name, About string
	On               bool
	Color, Default   string // #rrggbb
}

// curveRows lists the curves as the form shows them.
func curveRows(f store.ForecastSettings) []curveView {
	d := store.DefaultForecast
	return []curveView{
		{"iob", "IOB", "insulin only", f.IOB.On, f.IOB.Color, d.IOB.Color},
		{"cob", "COB", "with the carbs on board", f.COB.On, f.COB.Color, d.COB.Color},
		{"uam", "UAM", "unannounced meal: a rise without carbs entered", f.UAM.On, f.UAM.Color, d.UAM.Color},
		{"zt", "ZT", "zero temp: if the loop stopped all basal now", f.ZT.On, f.ZT.Color, d.ZT.Color},
	}
}

// view is the page's view for a request: the user, the database size and the
// forecast settings. The size is only shown, so an error leaves it out; the
// settings fall back to the defaults with a note, so the page still opens.
func (p *pages) view(r *http.Request) adminView {
	v := adminView{User: p.User(r)}
	if n, err := p.Data.DatabaseSize(); err == nil {
		v.Size = fmt.Sprintf("%.1f MB", float64(n)/1e6)
	}
	f, err := p.Data.ForecastSettings()
	if err != nil {
		f, v.CurveMessage = store.DefaultForecast, "Your forecast settings could not be loaded; these are the defaults. Reload before you change anything."
	}
	v.Curves = curveRows(f)
	a, err := p.Data.AlarmSettings()
	if err != nil {
		a, v.AlarmMessage = store.DefaultAlarms, "Your alarm settings could not be loaded; these are the defaults. Reload before you change anything."
	}
	rg, err := p.Data.Ranges()
	if err != nil {
		rg = store.DefaultRanges
	}
	units, err := p.Data.Units()
	if err != nil {
		units = "mgdl"
	}
	v.Alarms = alarmRows(a, rg, units)
	return v
}

func (p *pages) admin(w http.ResponseWriter, r *http.Request) {
	v := p.view(r)
	switch r.URL.Query().Get("saved") {
	case "1":
		v.Message = "Saved."
	case "forecast":
		v.CurveMessage = "Saved."
	case "alarms":
		v.AlarmMessage = "Saved."
	}
	render(w, http.StatusOK, "admin.html", v)
}

// colorPattern is a color as the browser's color input sends it.
var colorPattern = regexp.MustCompile(`^#[0-9a-f]{6}$`)

// saveForecast takes the forecast curves form: for each curve a checkbox
// (sent only when ticked) and a color.
func (p *pages) saveForecast(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	r.ParseForm() // a body that is too big leaves the fields empty, so the colors are refused below
	read := func(key string) store.Curve {
		return store.Curve{On: r.PostForm.Get(key) == "on", Color: strings.ToLower(r.PostForm.Get(key + "Color"))}
	}
	f := store.ForecastSettings{IOB: read("iob"), COB: read("cob"), UAM: read("uam"), ZT: read("zt")}
	for _, c := range []store.Curve{f.IOB, f.COB, f.UAM, f.ZT} {
		if !colorPattern.MatchString(c.Color) {
			v := p.view(r)
			v.Curves, v.CurveMessage = curveRows(f), "The colors must be written as #rrggbb."
			render(w, http.StatusBadRequest, "admin.html", v)
			return
		}
	}
	if err := p.Data.SetForecastSettings(f, p.User(r)); err != nil {
		internalError(w, err)
		return
	}
	http.Redirect(w, r, "/admin?saved=forecast#forecast", http.StatusSeeOther)
}

// alarmsChanged tells the phones' alarms that a setting they use was saved.
func (p *pages) alarmsChanged() {
	if p.AlarmsChanged != nil {
		p.AlarmsChanged()
	}
}

// saveAlarms takes the alarms form: a checkbox per alarm, sent only when ticked.
func (p *pages) saveAlarms(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	r.ParseForm()
	on := func(key string) bool { return r.PostForm.Get(key) == "on" }
	a := store.AlarmSettings{UrgentLow: on("urgentLow"), Low: on("low"), High: on("high"),
		UrgentHigh: on("urgentHigh"), StaleWarn: on("staleWarn"), StaleUrgent: on("staleUrgent"),
		Loop: on("loop"), Reservoir: on("reservoir"), PumpBattery: on("pumpBattery"), PhoneBattery: on("phoneBattery")}
	if err := p.Data.SetAlarmSettings(a, p.User(r)); err != nil {
		internalError(w, err)
		return
	}
	p.alarmsChanged()
	http.Redirect(w, r, "/admin?saved=alarms#alarms", http.StatusSeeOther)
}

// saveUnits takes the units form: unit is "mgdl" or "mmol". The page asks
// first, as the unit also writes the alarm texts the phones show.
func (p *pages) saveUnits(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	r.ParseForm()
	u := r.PostForm.Get("unit")
	if u != "mgdl" && u != "mmol" {
		http.Error(w, "unit must be mgdl or mmol", http.StatusBadRequest)
		return
	}
	if err := p.Data.SetUnits(u, p.User(r)); err != nil {
		internalError(w, err)
		return
	}
	p.alarmsChanged()
	http.Redirect(w, r, "/admin#ranges", http.StatusSeeOther)
}

// saveAdmin takes the ranges form: five values in the unit named by "unit"
// (mgdl or mmol), stored in whole mg/dL.
func (p *pages) saveAdmin(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	ranges, err := parseRanges(r)
	if err != nil {
		values := map[string]string{}
		for _, k := range []string{"veryLow", "low", "target", "high", "veryHigh"} {
			values[k] = r.PostForm.Get(k)
		}
		v := p.view(r)
		v.Message, v.Values = err.Error(), values
		render(w, http.StatusBadRequest, "admin.html", v)
		return
	}
	if err := p.Data.SetRanges(ranges, p.User(r)); err != nil {
		internalError(w, err)
		return
	}
	p.alarmsChanged()
	// Post/Redirect/Get: reloading the page does not send the form again.
	http.Redirect(w, r, "/admin?saved=1#ranges", http.StatusSeeOther)
}

func parseRanges(r *http.Request) (store.Ranges, error) {
	if err := r.ParseForm(); err != nil {
		return store.Ranges{}, fmt.Errorf("The form could not be read.")
	}
	unit := r.PostForm.Get("unit")
	if unit != "mgdl" && unit != "mmol" {
		return store.Ranges{}, fmt.Errorf("Unknown unit %q.", unit)
	}
	read := func(name, label string, dflt int) (int, error) {
		text := strings.TrimSpace(r.PostForm.Get(name))
		if text == "" && dflt > 0 {
			return dflt, nil // a form without the target (an older page) keeps the default line
		}
		v, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("%s: not a number.", label)
		}
		if unit == "mmol" {
			v *= mmolFactor
		}
		return int(math.Round(v)), nil
	}
	var rg store.Ranges
	var err error
	for _, f := range []struct {
		name, label string
		dst         *int
		dflt        int
	}{
		{"veryLow", "Very low", &rg.VeryLow, 0}, {"low", "Low", &rg.Low, 0},
		{"target", "Target level", &rg.Target, store.DefaultTarget},
		{"high", "High", &rg.High, 0}, {"veryHigh", "Very high", &rg.VeryHigh, 0},
	} {
		if *f.dst, err = read(f.name, f.label, f.dflt); err != nil {
			return rg, err
		}
	}
	if !(rg.VeryLow < rg.Low && rg.Low < rg.Target && rg.Target < rg.High && rg.High < rg.VeryHigh) {
		return rg, fmt.Errorf("The values must rise: very low < low < target level < high < very high.")
	}
	if rg.VeryLow < minLimit || rg.VeryHigh > maxLimit {
		return rg, fmt.Errorf("The limits must lie between %d and %d mg/dL.", minLimit, maxLimit)
	}
	return rg, nil
}

// rangesAnswer: GET /ranges, the setting in mg/dL, and the unit the pages
// show ("mgdl" or "mmol").
func (p *pages) rangesAnswer(w http.ResponseWriter, r *http.Request) {
	ranges, err := p.Data.Ranges()
	if err != nil {
		internalError(w, err)
		return
	}
	units, err := p.Data.Units()
	if err != nil {
		internalError(w, err)
		return
	}
	// The struct embeds store.Ranges: its fields appear at the top level of the
	// JSON, next to units.
	writeJSON(w, r, struct {
		store.Ranges
		Units string `json:"units"`
	}{ranges, units})
}

// profileAnswer: GET /profile, the stored profiles and the switches.
func (p *pages) profileAnswer(w http.ResponseWriter, r *http.Request) {
	doc, err := p.Data.LatestProfile()
	if err != nil {
		internalError(w, err)
		return
	}
	switches, err := p.Data.ProfileSwitches()
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, r, profile.Build(doc, switches, p.Now()))
}

// logAnswer: GET /log?limit=50[&before=<id>][&kind=data|admin], the audit
// log newest first.
func (p *pages) logAnswer(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, before := 50, int64(0)
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 200 {
			http.Error(w, "limit must be 1 to 200", http.StatusBadRequest)
			return
		}
		limit = n
	}
	if s := q.Get("before"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 1 {
			http.Error(w, "before must be an entry id", http.StatusBadRequest)
			return
		}
		before = n
	}
	kind := q.Get("kind")
	if kind != "" && kind != "data" && kind != "admin" {
		http.Error(w, "kind must be data or admin", http.StatusBadRequest)
		return
	}
	entries, more, err := p.Data.AuditLog(before, limit, kind)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, r, struct {
		Entries []store.AuditEntry `json:"entries"`
		More    bool               `json:"more"`
	}{entries, more})
}
