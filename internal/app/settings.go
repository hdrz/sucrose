package app

// /settings: the glucose ranges, a server setting the same for every browser
// (docs/design.md, "Web page").

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"sucrose/internal/store"
)

const mmolFactor = 18.0182 // mg/dL per mmol/L, as Nightscout

// Limits for a sane range setting, in mg/dL.
const (
	minLimit = 30
	maxLimit = 400
)

type settingsView struct {
	User   string
	Ranges store.Ranges
	Saved  bool
	Error  string
}

func (p *pages) settings(w http.ResponseWriter, r *http.Request) {
	ranges, err := p.Data.Ranges()
	if err != nil {
		internalError(w, err)
		return
	}
	render(w, http.StatusOK, "settings.html", settingsView{User: p.User(r), Ranges: ranges, Saved: r.URL.Query().Get("saved") == "1"})
}

// saveSettings takes the form: four limits in the unit named by "unit"
// (mgdl or mmol), stored in whole mg/dL.
func (p *pages) saveSettings(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	ranges, err := parseRanges(r)
	if err != nil {
		current, _ := p.Data.Ranges()
		render(w, http.StatusBadRequest, "settings.html", settingsView{User: p.User(r), Ranges: current, Error: err.Error()})
		return
	}
	if err := p.Data.SetRanges(ranges, p.User(r)); err != nil {
		internalError(w, err)
		return
	}
	// Post/Redirect/Get: reloading the page does not send the form again.
	http.Redirect(w, r, "/settings?saved=1", http.StatusSeeOther)
}

func parseRanges(r *http.Request) (store.Ranges, error) {
	if err := r.ParseForm(); err != nil {
		return store.Ranges{}, fmt.Errorf("the form could not be read")
	}
	unit := r.PostForm.Get("unit")
	if unit != "mgdl" && unit != "mmol" {
		return store.Ranges{}, fmt.Errorf("unknown unit %q", unit)
	}
	read := func(name, label string) (int, error) {
		v, err := strconv.ParseFloat(strings.TrimSpace(r.PostForm.Get(name)), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("%s: not a number", label)
		}
		if unit == "mmol" {
			v *= mmolFactor
		}
		return int(math.Round(v)), nil
	}
	var rg store.Ranges
	var err error
	if rg.VeryLow, err = read("veryLow", "Very low"); err != nil {
		return rg, err
	}
	if rg.Low, err = read("low", "Low"); err != nil {
		return rg, err
	}
	if rg.High, err = read("high", "High"); err != nil {
		return rg, err
	}
	if rg.VeryHigh, err = read("veryHigh", "Very high"); err != nil {
		return rg, err
	}
	if !(rg.VeryLow < rg.Low && rg.Low < rg.High && rg.High < rg.VeryHigh) {
		return rg, fmt.Errorf("the limits must rise: very low < low < high < very high")
	}
	if rg.VeryLow < minLimit || rg.VeryHigh > maxLimit {
		return rg, fmt.Errorf("the limits must lie between %d and %d mg/dL", minLimit, maxLimit)
	}
	return rg, nil
}
