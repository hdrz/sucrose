package app

// GET /days: the local dates that have data, for the date chooser.

import (
	"net/http"
	"time"
)

// daysAnswer: GET /days?tz=Area/City: {"days": ["2026-03-01", …]}, every local
// date with a reading, treatment or device status, oldest first. A day with
// treatments but no readings counts: it shows when the sensor was off.
func (p *pages) daysAnswer(w http.ResponseWriter, r *http.Request) {
	loc, ok := zoneOf(w, r)
	if !ok {
		return
	}
	quarters, err := p.Data.DataQuarters()
	if err != nil {
		internalError(w, err)
		return
	}
	days := []string{} // not nil: an empty database answers [], not null
	for _, q := range quarters {
		d := time.UnixMilli(q).In(loc).Format("2006-01-02")
		if len(days) == 0 || days[len(days)-1] != d { // oldest first, so a date's quarters follow each other
			days = append(days, d)
		}
	}
	writeJSON(w, r, map[string][]string{"days": days})
}

// zoneOf reads the tz parameter, the browser's time zone; on a bad one it
// answers 400 and returns false.
func zoneOf(w http.ResponseWriter, r *http.Request) (*time.Location, bool) {
	name := r.URL.Query().Get("tz")
	loc, err := time.LoadLocation(name)
	if err != nil || name == "" {
		http.Error(w, "tz must be a time zone name such as Europe/Berlin", http.StatusBadRequest)
		return nil, false
	}
	return loc, true
}
