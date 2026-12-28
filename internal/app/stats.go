package app

// GET /stats: the Statistics page's report, computed in Go (internal/stats).

import (
	"net/http"
	"strconv"
	"time"
	_ "time/tzdata" // the time zone table is compiled in, so any server (or Windows) knows every zone

	"sucrose/internal/stats"
)

// statPeriods are the periods the page offers, in days.
var statPeriods = map[int]bool{7: true, 14: true, 30: true, 90: true}

// statsAnswer: GET /stats?days=7|14|30|90&tz=Area/City. tz is the browser's
// time zone: days, hours and weekdays are the user's local ones.
func (p *pages) statsAnswer(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	days, err := strconv.Atoi(q.Get("days"))
	if err != nil || !statPeriods[days] {
		http.Error(w, "days must be 7, 14, 30 or 90", http.StatusBadRequest)
		return
	}
	loc, err := time.LoadLocation(q.Get("tz"))
	if err != nil || q.Get("tz") == "" {
		http.Error(w, "tz must be a time zone name such as Europe/Berlin", http.StatusBadRequest)
		return
	}
	now := p.Now().In(loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	before := today.AddDate(0, 0, -2*days)

	readings, err := p.Data.Glucose(before.UnixMilli(), today.UnixMilli()-1)
	if err != nil {
		internalError(w, err)
		return
	}
	treatments, err := p.Data.Treatments(before.UnixMilli(), today.UnixMilli()-1)
	if err != nil {
		internalError(w, err)
		return
	}
	ranges, err := p.Data.Ranges()
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, r, stats.BuildReport(readings, treatments, ranges, loc, today, days))
}
