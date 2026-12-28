// Package stats computes the glucose statistics of the Statistics page
// (docs/design.md, "Statistics"): figures, time in ranges, the typical day
// (AGP percentiles), events, and the same per time of day, weekday and day.
// It has no HTTP and no SQL; it works on readings and treatments.
//
// The rules follow the international consensus on CGM metrics (2019):
// shares of readings per range (limits from the range setting, the high
// limit counted as in range), population standard deviation, CV = SD/mean,
// GMI = 3.31 + 0.02392 × mean mg/dL, and events of at least 15 minutes.
package stats

import (
	"math"
	"sort"
	"time"

	"sucrose/internal/store"
)

// Point is [Unix seconds, mg/dL].
type Point [2]float64

// Shares are the percentages of readings in each range.
type Shares struct {
	VeryLow  float64 `json:"very-low"`
	Low      float64 `json:"low"`
	Target   float64 `json:"target"`
	High     float64 `json:"high"`
	VeryHigh float64 `json:"very-high"`
}

// Summary describes a set of readings.
type Summary struct {
	N     int     `json:"n"`
	Mean  float64 `json:"mean"`
	SD    float64 `json:"sd"`
	CV    float64 `json:"cv"`  // percent
	GMI   float64 `json:"gmi"` // percent
	Share Shares  `json:"share"`
	Lo    Point   `json:"lo"` // the lowest reading
	Hi    Point   `json:"hi"` // the highest reading
}

// rangeOf names the range of v as the page does: below very low, below low,
// up to high (included), up to very high (included), above.
func rangeOf(v float64, r store.Ranges) int {
	switch {
	case v < float64(r.VeryLow):
		return 0
	case v < float64(r.Low):
		return 1
	case v <= float64(r.High):
		return 2
	case v <= float64(r.VeryHigh):
		return 3
	}
	return 4
}

// Summarize returns the summary of g, or nil when g is empty.
func Summarize(g []store.Reading, r store.Ranges) *Summary {
	if len(g) == 0 {
		return nil
	}
	n := float64(len(g))
	var sum float64
	var count [5]int
	lo, hi := g[0], g[0]
	for _, rd := range g {
		sum += rd.SGV
		count[rangeOf(rd.SGV, r)]++
		if rd.SGV < lo.SGV {
			lo = rd
		}
		if rd.SGV > hi.SGV {
			hi = rd
		}
	}
	mean := sum / n
	var sq float64
	for _, rd := range g {
		sq += (rd.SGV - mean) * (rd.SGV - mean)
	}
	sd := math.Sqrt(sq / n) // population SD: all readings of the period, not a sample
	pct := func(i int) float64 { return float64(count[i]) / n * 100 }
	return &Summary{
		N: len(g), Mean: mean, SD: sd, CV: sd / mean * 100, GMI: 3.31 + 0.02392*mean,
		Share: Shares{VeryLow: pct(0), Low: pct(1), Target: pct(2), High: pct(3), VeryHigh: pct(4)},
		Lo:    Point{seconds(lo.Date), lo.SGV}, Hi: Point{seconds(hi.Date), hi.SGV},
	}
}

func seconds(ms int64) float64 { return float64(ms) / 1000 }

// GMIHasEnoughData: the consensus asks for at least 14 days with at least 70 %
// sensor wear before GMI means much.
func GMIHasEnoughData(days int, sensorPercent float64) bool {
	return days >= 14 && sensorPercent >= 70
}

// Quantile of sorted a at q (0–1), interpolating between neighbours.
func Quantile(a []float64, q float64) float64 {
	i := float64(len(a)-1) * q
	f := int(math.Floor(i))
	next := a[f]
	if f+1 < len(a) {
		next = a[f+1]
	}
	return a[f] + (next-a[f])*(i-float64(f))
}

// Profile returns, for each quantile in qs, 97 values: one per quarter hour of
// the day in loc (the 97th repeats midnight, closing the curve). Each quarter
// hour is pooled with the one before and after it, to steady short periods;
// a quarter hour with fewer than 5 readings is nil.
func Profile(g []store.Reading, loc *time.Location, qs []float64) [][]*float64 {
	var bins [96][]float64
	for _, rd := range g {
		t := time.UnixMilli(rd.Date).In(loc)
		i := t.Hour()*4 + t.Minute()/15
		for _, j := range []int{i + 95, i, i + 1} {
			bins[j%96] = append(bins[j%96], rd.SGV)
		}
	}
	for i := range bins {
		sort.Float64s(bins[i])
	}
	out := make([][]*float64, len(qs))
	for k, q := range qs {
		out[k] = make([]*float64, 97)
		for i := 0; i < 97; i++ {
			if b := bins[i%96]; len(b) > 4 {
				v := Quantile(b, q)
				out[k][i] = &v
			}
		}
	}
	return out
}

// EventSet describes the events of one kind.
type EventSet struct {
	Count      int     `json:"count"`
	Minutes    float64 `json:"minutes"`    // all events together
	AvgMinutes float64 `json:"avgMinutes"` // per event, 0 when none
	Block      int     `json:"block"`      // the 4-hour block (0 = 00–04 … 5 = 20–24) most of them start in; -1 when none
}

// Events are the episodes below and above the range limits.
type Events struct {
	VeryLow  EventSet `json:"very-low"`  // below very low
	Low      EventSet `json:"low"`       // below low (very low ones included)
	High     EventSet `json:"high"`      // above high (very high ones included)
	VeryHigh EventSet `json:"very-high"` // above very high
}

const (
	eventMin = 15 * time.Minute // an event lasts at least this, and ends after this long back in range
	gapMax   = 30 * time.Minute // a longer gap without readings ends an event
	sample   = 5 * time.Minute  // a reading stands for this long when the data stops
)

// FindEvents finds the events in g (sorted by time). An event starts at the
// first reading beyond the limit and ends at the first reading back, once the
// readings have stayed back for 15 minutes, or at a gap of more than 30
// minutes; it counts when it lasted at least 15 minutes.
func FindEvents(g []store.Reading, r store.Ranges, loc *time.Location) Events {
	find := func(beyond func(float64) bool) EventSet {
		var set EventSet
		var blocks [6]int
		active := false
		var start, lastIn, backSince int64 // epoch ms; backSince 0 = not back
		var prev int64
		closeAt := func(end int64) {
			if d := time.Duration(end-start) * time.Millisecond; d >= eventMin {
				set.Count++
				set.Minutes += d.Minutes()
				blocks[time.UnixMilli(start).In(loc).Hour()/4]++
			}
			active, backSince = false, 0
		}
		for i, rd := range g {
			if active && i > 0 && time.Duration(rd.Date-prev)*time.Millisecond > gapMax {
				closeAt(lastIn + sample.Milliseconds())
			}
			prev = rd.Date
			if beyond(rd.SGV) {
				if !active {
					active, start = true, rd.Date
				}
				lastIn, backSince = rd.Date, 0
				continue
			}
			if !active {
				continue
			}
			if backSince == 0 {
				backSince = rd.Date
			}
			if time.Duration(rd.Date-backSince)*time.Millisecond >= eventMin {
				closeAt(backSince)
			}
		}
		if active {
			if backSince != 0 {
				closeAt(backSince)
			} else {
				closeAt(lastIn + sample.Milliseconds())
			}
		}
		set.Block = -1
		best := 0
		for b, n := range blocks {
			if n > best {
				set.Block, best = b, n
			}
		}
		if set.Count > 0 {
			set.AvgMinutes = set.Minutes / float64(set.Count)
		}
		return set
	}
	return Events{
		VeryLow:  find(func(v float64) bool { return v < float64(r.VeryLow) }),
		Low:      find(func(v float64) bool { return v < float64(r.Low) }),
		High:     find(func(v float64) bool { return v > float64(r.High) }),
		VeryHigh: find(func(v float64) bool { return v > float64(r.VeryHigh) }),
	}
}
