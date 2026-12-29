package app

// The Admin page (the page design's admin.html): the ranges form, and the
// JSON its script reads: /ranges, /profile, /log (docs/design.md, "Admin page").

import (
	"fmt"
	"math"
	"net/http"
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
}

// view is the page's view for a request: the user and the database size. The
// size is only shown, so an error leaves it out instead of failing the page.
func (p *pages) view(r *http.Request) adminView {
	v := adminView{User: p.User(r)}
	if n, err := p.Data.DatabaseSize(); err == nil {
		v.Size = fmt.Sprintf("%.1f MB", float64(n)/1e6)
	}
	return v
}

func (p *pages) admin(w http.ResponseWriter, r *http.Request) {
	v := p.view(r)
	if r.URL.Query().Get("saved") == "1" {
		v.Message = "Saved."
	}
	render(w, http.StatusOK, "admin.html", v)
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

// rangesAnswer: GET /ranges, the setting in mg/dL.
func (p *pages) rangesAnswer(w http.ResponseWriter, r *http.Request) {
	ranges, err := p.Data.Ranges()
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, r, ranges)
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
