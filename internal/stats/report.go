package stats

// The Statistics page's report for one period of whole days.

import (
	"time"

	"sucrose/internal/basal"
	"sucrose/internal/store"
)

// Period is the summary of a period, with what the page shows per day.
type Period struct {
	*Summary             // embedded: its fields appear at this level in the JSON
	Sensor       float64 `json:"sensor"`       // percent of the readings a full sensor gives (288 a day)
	DaysWithData int     `json:"daysWithData"` // days with at least one reading
	BolusPerDay  float64 `json:"bolusPerDay"`  // U, over the days with data
	SMBPerDay    float64 `json:"smbPerDay"`
	BasalPerDay  float64 `json:"basalPerDay"` // U, over the days with data, as bolus and SMB
	CarbsPerDay  float64 `json:"carbsPerDay"` // g
}

// Group is the summary of one time-of-day block or weekday (nil when empty).
type Group struct {
	Key      int `json:"key"` // first hour of a 4-hour block, or weekday (0 = Sunday … 6 = Saturday)
	*Summary `json:"summary"`
}

// Day is one day of the period.
type Day struct {
	Date     string           `json:"date"` // local date, YYYY-MM-DD
	From     float64          `json:"from"` // Unix seconds of its local midnight
	N        int              `json:"n"`
	*Summary `json:"summary"` // nil without readings
	Bolus    float64          `json:"bolus"`
	SMB      float64          `json:"smb"`
	Basal    float64          `json:"basal"` // U
	Carbs    float64          `json:"carbs"`
}

// Report is everything the Statistics page shows for a period.
type Report struct {
	Days       int          `json:"days"`
	First      string       `json:"first"` // first day, YYYY-MM-DD
	Last       string       `json:"last"`  // last day (yesterday)
	Now        *Period      `json:"now"`   // nil without readings
	Was        *Period      `json:"was"`   // the same number of days before; nil without readings
	OK         bool         `json:"ok"`    // the period before has readings on at least 70 % of its days, so comparing means something
	GMIOK      bool         `json:"gmiOk"` // enough data for GMI (14 days, 70 % sensor)
	ByHour     []Group      `json:"byHour"`
	ByWeekday  []Group      `json:"byWeekday"` // Monday first
	Daily      []Day        `json:"daily"`
	Profile    [][]*float64 `json:"profile"`    // 5 %, 25 %, 50 %, 75 %, 95 %, 97 quarter hours each
	ProfileWas []*float64   `json:"profileWas"` // the median of the period before, when OK
	Events     Events       `json:"events"`
}

// percentiles of the typical day (the AGP's).
var percentiles = []float64{0.05, 0.25, 0.5, 0.75, 0.95}

// BuildReport makes the report for the days whole days before today (local
// midnight in loc), compared with the same number of days before that. g,
// treatments and the basal segments may cover more; they are cut to the two
// periods.
func BuildReport(g []store.Reading, treatments []store.Treatment, segs []basal.Segment, r store.Ranges, loc *time.Location, today time.Time, days int) Report {
	first := today.AddDate(0, 0, -days)
	before := first.AddDate(0, 0, -days)
	in := func(ms int64, from, to time.Time) bool { return ms >= from.UnixMilli() && ms < to.UnixMilli() }

	var now, was []store.Reading
	for _, rd := range g {
		switch {
		case in(rd.Date, first, today):
			now = append(now, rd)
		case in(rd.Date, before, first):
			was = append(was, rd)
		}
	}
	date := func(ms int64) string { return time.UnixMilli(ms).In(loc).Format("2006-01-02") }

	rep := Report{
		Days: days, First: first.Format("2006-01-02"), Last: today.AddDate(0, 0, -1).Format("2006-01-02"),
		Profile: Profile(now, loc, percentiles),
		Events:  FindEvents(now, r, loc),
	}
	rep.Now = period(now, treatments, segs, r, first, today, days, date)
	rep.Was = period(was, treatments, segs, r, before, first, days, date)
	rep.OK = rep.Was != nil && float64(rep.Was.DaysWithData) >= 0.7*float64(days)
	if rep.OK {
		rep.ProfileWas = Profile(was, loc, []float64{0.5})[0]
	}
	rep.GMIOK = rep.Now != nil && GMIHasEnoughData(days, rep.Now.Sensor)

	// By time of day (4-hour blocks) and weekday, in local time.
	var hours [6][]store.Reading
	var weekdays [7][]store.Reading
	for _, rd := range now {
		t := time.UnixMilli(rd.Date).In(loc)
		hours[t.Hour()/4] = append(hours[t.Hour()/4], rd)
		weekdays[t.Weekday()] = append(weekdays[t.Weekday()], rd)
	}
	for i, h := range hours {
		rep.ByHour = append(rep.ByHour, Group{Key: i * 4, Summary: Summarize(h, r)})
	}
	for _, wd := range []time.Weekday{1, 2, 3, 4, 5, 6, 0} {
		rep.ByWeekday = append(rep.ByWeekday, Group{Key: int(wd), Summary: Summarize(weekdays[wd], r)})
	}

	// Each day. AddDate keeps local midnight across daylight-saving changes
	// (a day is then 23 or 25 hours long).
	for d := 0; d < days; d++ {
		from, to := first.AddDate(0, 0, d), first.AddDate(0, 0, d+1)
		var dg []store.Reading
		for _, rd := range now {
			if in(rd.Date, from, to) {
				dg = append(dg, rd)
			}
		}
		day := Day{Date: from.Format("2006-01-02"), From: float64(from.Unix()), N: len(dg), Summary: Summarize(dg, r),
			Basal: basal.Total(segs, from.UnixMilli(), to.UnixMilli())}
		for _, t := range treatments {
			if !in(t.Date, from, to) {
				continue
			}
			day.Carbs += t.Carbs
			if t.SMB {
				day.SMB += t.Insulin
			} else {
				day.Bolus += t.Insulin
			}
		}
		rep.Daily = append(rep.Daily, day)
	}
	return rep
}

// period summarizes the readings g of [from, to), days long, with the
// treatments in it per day with data; nil without readings.
func period(g []store.Reading, treatments []store.Treatment, segs []basal.Segment, r store.Ranges, from, to time.Time, days int,
	date func(int64) string) *Period {

	s := Summarize(g, r)
	if s == nil {
		return nil
	}
	dates := map[string]bool{} // a set of the local dates with readings
	for _, rd := range g {
		dates[date(rd.Date)] = true
	}
	p := &Period{Summary: s, DaysWithData: len(dates), Sensor: min(100, float64(len(g))/float64(days*288)*100)}
	var bolus, smb, carbs float64
	for _, t := range treatments {
		if t.Date < from.UnixMilli() || t.Date >= to.UnixMilli() {
			continue
		}
		carbs += t.Carbs
		if t.SMB {
			smb += t.Insulin
		} else {
			bolus += t.Insulin
		}
	}
	// Basal of the days with readings only, so the per-day figures share their days.
	var basalU float64
	for d := from; d.Before(to); d = d.AddDate(0, 0, 1) {
		if dates[d.Format("2006-01-02")] {
			basalU += basal.Total(segs, d.UnixMilli(), d.AddDate(0, 0, 1).UnixMilli())
		}
	}
	n := float64(p.DaysWithData)
	p.BolusPerDay, p.SMBPerDay, p.BasalPerDay, p.CarbsPerDay = bolus/n, smb/n, basalU/n, carbs/n
	return p
}
