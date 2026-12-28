package stats_test

import (
	"math"
	"testing"
	"time"

	"sucrose/internal/stats"
	"sucrose/internal/store"
)

var ranges = store.DefaultRanges

// readings makes 5-minute readings from start.
func readings(start time.Time, values ...float64) []store.Reading {
	out := make([]store.Reading, len(values))
	for i, v := range values {
		out[i] = store.Reading{Date: start.Add(time.Duration(i) * 5 * time.Minute).UnixMilli(), SGV: v}
	}
	return out
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestSummaryAsTheConsensusDefinesIt(t *testing.T) {
	// 2 very low, 1 low, 5 in range (180 included), 1 high (250 included), 1 very high
	g := readings(time.Unix(0, 0), 50, 52, 65, 100, 120, 140, 160, 180, 250, 300)
	s := stats.Summarize(g, ranges)
	mean := 141.7
	var sq float64
	for _, r := range g {
		sq += (r.SGV - mean) * (r.SGV - mean)
	}
	sd := math.Sqrt(sq / 10) // population SD, as Tidepool and the AGP
	if s.N != 10 || !near(s.Mean, mean) || !near(s.SD, sd) || !near(s.CV, sd/mean*100) || !near(s.GMI, 3.31+0.02392*mean) {
		t.Errorf("summary %+v", s)
	}
	want := stats.Shares{VeryLow: 20, Low: 10, Target: 50, High: 10, VeryHigh: 10}
	if !near(s.Share.VeryLow, want.VeryLow) || !near(s.Share.Low, want.Low) || !near(s.Share.Target, want.Target) ||
		!near(s.Share.High, want.High) || !near(s.Share.VeryHigh, want.VeryHigh) {
		t.Errorf("shares %+v", s.Share)
	}
	if s.Lo[1] != 50 || s.Hi[1] != 300 || s.Hi[0] != float64(g[9].Date)/1000 {
		t.Errorf("lo %v hi %v", s.Lo, s.Hi)
	}
	if stats.Summarize(nil, ranges) != nil {
		t.Error("no readings: want nil")
	}
}

func TestQuantileInterpolates(t *testing.T) {
	a := []float64{1, 2, 3, 4, 5}
	if stats.Quantile(a, 0.5) != 3 || stats.Quantile(a, 0.25) != 2 || stats.Quantile([]float64{10, 20}, 0.5) != 15 {
		t.Error("quantiles")
	}
}

func TestProfilePoolsEachQuarterHourWithItsNeighbours(t *testing.T) {
	loc := time.UTC
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, loc)
	// 08:00–08:59 on 3 days: values 100 on day 0, 110 on day 1, 120 on day 2
	var g []store.Reading
	for d := 0; d < 3; d++ {
		start := day.AddDate(0, 0, d).Add(8 * time.Hour)
		v := 100 + float64(d)*10
		g = append(g, readings(start, v, v, v, v, v, v, v, v, v, v, v, v)...)
	}
	p := stats.Profile(g, loc, []float64{0.5})
	median := p[0]
	if len(median) != 97 {
		t.Fatalf("%d points, want 97 (one per quarter hour, the last repeating midnight)", len(median))
	}
	at := func(h, m int) *float64 { return median[h*4+m/15] }
	if at(8, 15) == nil || *at(8, 15) != 110 {
		t.Errorf("08:15 median = %v, want 110", at(8, 15))
	}
	if at(7, 45) == nil { // pooled with 08:00
		t.Error("07:45 has no value though it pools with 08:00")
	}
	if at(12, 0) != nil || at(7, 30) != nil {
		t.Error("a quarter hour with fewer than 5 readings must be empty")
	}
}

func TestProfileUsesLocalTime(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	// 07:00 UTC is 08:00 in Berlin in winter.
	start := time.Date(2026, 12, 1, 7, 0, 0, 0, time.UTC)
	g := readings(start, 100, 100, 100, 100, 100, 100)
	p := stats.Profile(g, berlin, []float64{0.5})[0]
	if p[8*4] == nil || p[7*4] != nil {
		t.Errorf("08:00 Berlin %v, 07:00 %v", p[8*4], p[7*4])
	}
}

func TestEvents(t *testing.T) {
	start := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC) // in the 00–04 block
	// low for 20 min (5 readings 0,5,10,15,20), back; a 10-min dip (too short);
	// then a dip that comes back for only 10 min and goes low again: one event.
	v := []float64{
		65, 60, 55, 60, 68, 90, 95, 100, 105, // event 1: 02:00–02:25 (back at 02:25)
		66, 67, 90, 95, 100, 105, // 02:45–02:55: 10 min, not an event
		60, 60, 60, 80, 85, 60, 60, 90, 95, 100, 105, // event 2, back for 10 min in between
	}
	g := readings(start, v...)
	e := stats.FindEvents(g, ranges, time.UTC)
	if e.Low.Count != 2 {
		t.Errorf("low events = %d, want 2: %+v", e.Low.Count, e.Low)
	}
	// event 1: 02:00–02:25 = 25 min; event 2: 03:15 until back for good at 03:50 = 35 min
	if e.Low.Minutes != 60 || e.Low.AvgMinutes != 30 {
		t.Errorf("low minutes = %v, average %v; want 60 and 30", e.Low.Minutes, e.Low.AvgMinutes)
	}
	if e.Low.Block != 0 {
		t.Errorf("most low events start in block %d, want 0 (00–04)", e.Low.Block)
	}
	if e.VeryLow.Count != 0 || e.High.Count != 0 {
		t.Errorf("other events %+v", e)
	}

	// A gap of more than 30 minutes ends an event.
	g = append(readings(start, 60, 60, 60, 60), readings(start.Add(2*time.Hour), 60, 60, 60, 60, 100, 100, 100, 100)...)
	if e := stats.FindEvents(g, ranges, time.UTC); e.Low.Count != 2 {
		t.Errorf("gap: %d low events, want 2", e.Low.Count)
	}

	// High above 180 for 30 min, of which above 250 for 15 min.
	g = readings(start, 190, 200, 260, 270, 260, 200, 190, 150, 150, 150, 150)
	e = stats.FindEvents(g, ranges, time.UTC)
	if e.High.Count != 1 || e.VeryHigh.Count != 1 {
		t.Errorf("high %+v very high %+v", e.High, e.VeryHigh)
	}
}

func TestGMIHasEnoughData(t *testing.T) {
	if !stats.GMIHasEnoughData(14, 70) || stats.GMIHasEnoughData(13, 100) || stats.GMIHasEnoughData(30, 69.9) {
		t.Error("GMI needs 14 days and 70% sensor wear")
	}
}
