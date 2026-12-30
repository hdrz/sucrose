package stats_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"sucrose/internal/basal"
	"sucrose/internal/stats"
	"sucrose/internal/store"
)

// day fills one local day with a reading every 5 minutes at value v.
func day(date time.Time, v float64) []store.Reading { return readings(date, repeat(v, 288)...) }

func repeat(v float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func TestReport(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	today := time.Date(2026, 12, 28, 0, 0, 0, 0, loc)
	first := today.AddDate(0, 0, -7)  // Dec 21
	before := first.AddDate(0, 0, -7) // Dec 14
	var g []store.Reading
	for d := 0; d < 7; d++ { // the period before: every day at 150
		g = append(g, day(before.AddDate(0, 0, d), 150)...)
	}
	for d := 0; d < 7; d++ { // this period: 120, except Dec 24 (no sensor) and Dec 25 at 60
		date := first.AddDate(0, 0, d)
		switch date.Day() {
		case 24:
		case 25:
			g = append(g, day(date, 60)...)
		default:
			g = append(g, day(date, 120)...)
		}
	}
	tr := []store.Treatment{
		{Date: first.Add(8 * time.Hour).UnixMilli(), Carbs: 40, Insulin: 4},
		{Date: first.Add(9 * time.Hour).UnixMilli(), Insulin: 0.5, SMB: true},
		{Date: before.Add(8 * time.Hour).UnixMilli(), Carbs: 70}, // the period before
		{Date: today.Add(8 * time.Hour).UnixMilli(), Carbs: 999}, // today: left out
	}
	r := stats.BuildReport(g, tr, nil, store.DefaultRanges, loc, today, 7)

	if r.Days != 7 || r.First != "2026-12-21" || r.Last != "2026-12-27" {
		t.Errorf("period %d %s–%s", r.Days, r.First, r.Last)
	}
	now := r.Now
	if now == nil || now.DaysWithData != 6 || now.N != 6*288 || !near(now.Sensor, 6.0/7*100) {
		t.Fatalf("now %+v", now)
	}
	if !near(now.Share.Target, 5.0/6*100) || !near(now.Share.Low, 1.0/6*100) || !near(now.Mean, (5*120+60)/6.0) {
		t.Errorf("now shares %+v mean %v", now.Share, now.Mean)
	}
	// per day with data: 40 g, 4 U bolus, 0.5 U SMB over 6 days
	if !near(now.CarbsPerDay, 40.0/6) || !near(now.BolusPerDay, 4.0/6) || !near(now.SMBPerDay, 0.5/6) {
		t.Errorf("per day %+v", now)
	}
	if r.Was == nil || r.Was.Mean != 150 || r.Was.DaysWithData != 7 || !near(r.Was.CarbsPerDay, 10) || !r.OK {
		t.Errorf("was %+v ok %v", r.Was, r.OK)
	}
	if r.GMIOK { // 7 days is not enough
		t.Error("GMI ok for 7 days")
	}

	if len(r.Daily) != 7 || r.Daily[0].Date != "2026-12-21" || r.Daily[3].Date != "2026-12-24" || r.Daily[3].N != 0 ||
		r.Daily[3].Summary != nil || r.Daily[4].Summary.Share.Low != 100 || r.Daily[0].Carbs != 40 || r.Daily[0].SMB != 0.5 {
		t.Errorf("daily %+v", r.Daily)
	}
	if r.Daily[0].From != float64(first.Unix()) {
		t.Errorf("daily from %v", r.Daily[0].From)
	}

	if len(r.ByHour) != 6 || r.ByHour[0].Key != 0 || r.ByHour[5].Key != 20 || r.ByHour[2].Summary.N != 6*48 {
		t.Errorf("by hour %+v", r.ByHour)
	}
	// weekdays Monday first; Dec 25 2026 is a Friday (all low)
	if len(r.ByWeekday) != 7 || r.ByWeekday[0].Key != 1 || r.ByWeekday[6].Key != 0 || r.ByWeekday[4].Summary.Share.Low != 100 {
		t.Errorf("by weekday %+v", r.ByWeekday)
	}
	// Dec 24 (Thursday) has no readings
	if r.ByWeekday[3].Summary != nil {
		t.Errorf("Thursday %+v", r.ByWeekday[3])
	}

	if len(r.Profile) != 5 || len(r.Profile[2]) != 97 || *r.Profile[2][40] != 120 || r.ProfileWas == nil || *r.ProfileWas[40] != 150 {
		t.Errorf("profiles")
	}
	if r.Events.Low.Count != 1 || r.Events.Low.Minutes != 24*60 {
		t.Errorf("events %+v", r.Events.Low)
	}

	b, _ := json.Marshal(r)
	for _, want := range []string{`"share":{"very-low":0,"low":`, `"daysWithData":6`, `"gmiOk":false`, `"profileWas":[`, `"byWeekday":[{"key":1,`, `{"key":0,"summary":`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("JSON lacks %s", want)
		}
	}
}

func TestReportWithoutReadings(t *testing.T) {
	today := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	r := stats.BuildReport(nil, nil, nil, store.DefaultRanges, time.UTC, today, 14)
	if r.Now != nil || r.Was != nil || r.OK || len(r.Daily) != 14 || r.ProfileWas != nil {
		t.Errorf("empty report %+v", r)
	}
}

func TestReportComparesOnlyWithEnoughEarlierDays(t *testing.T) {
	today := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	first := today.AddDate(0, 0, -10)
	var g []store.Reading
	for d := 0; d < 10; d++ {
		g = append(g, day(first.AddDate(0, 0, d), 120)...)
	}
	g = append(day(first.AddDate(0, 0, -1), 100), g...) // only 1 of 10 earlier days
	if r := stats.BuildReport(g, nil, nil, store.DefaultRanges, time.UTC, today, 10); r.OK || r.ProfileWas != nil {
		t.Errorf("compared with 1 of 10 days: ok %v", r.OK)
	}
}

// Basal: each day's units, and per day over the days with readings only, as
// bolus and SMB (a day without readings still has basal, but is not counted).
func TestReportBasal(t *testing.T) {
	today := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	first := today.AddDate(0, 0, -7)
	var g []store.Reading
	for d := 0; d < 6; d++ { // the 7th day has no readings
		g = append(g, day(first.AddDate(0, 0, d), 120)...)
	}
	segs := []basal.Segment{{From: first.AddDate(0, 0, -7).UnixMilli(), To: today.UnixMilli(), Rate: 1}} // 1 U/h throughout
	r := stats.BuildReport(g, nil, segs, store.DefaultRanges, time.UTC, today, 7)
	if r.Now == nil || !near(r.Now.BasalPerDay, 24) {
		t.Fatalf("basal per day: %+v", r.Now)
	}
	if len(r.Daily) != 7 || !near(r.Daily[0].Basal, 24) || !near(r.Daily[6].Basal, 24) {
		t.Errorf("daily basal: %+v", r.Daily)
	}
}
