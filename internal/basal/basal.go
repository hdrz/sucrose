// Package basal works out the basal insulin rate over time from the documents
// AAPS uploads (docs/design.md, "Basal"): the profile's basal schedule, with
// the Profile Switch percentage and time shift, replaced by temp basals,
// raised by extended boluses, and zero while the pump is disconnected. No HTTP,
// no SQL.
//
// It works minute by minute, as Nightscout draws basal (lib/profilefunctions.js,
// getTempBasal): plain to follow, and a 180-day window is only 260 000 steps.
package basal

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

const minute = int64(time.Minute / time.Millisecond)

// Segment is a stretch of time with one rate.
type Segment struct {
	From, To  int64   // epoch ms, To excluded
	Rate      float64 // U/h actually running
	Scheduled float64 // U/h from the profile, after percentage and shift; -1 when no profile is known
	Temp      bool    // a temp basal, extended bolus or disconnect sets the rate
}

// Sources are the documents the rate comes from.
type Sources struct {
	Profile  []byte   // the newest profile document; nil when there is none
	Switches [][]byte // Profile Switch treatments, any order
	Events   [][]byte // Temp Basal, Combo Bolus and OpenAPS Offline treatments, any order
}

// schedule is one profile's basal: blocks from a second of the local day.
type schedule struct {
	blocks []block // sorted by start
	loc    *time.Location
}

type block struct {
	start int // seconds after local midnight
	rate  float64
}

// rateAt is the schedule's rate at t, shifted by shift (positive = later).
func (s *schedule) rateAt(t, shift int64) float64 {
	if s == nil || len(s.blocks) == 0 {
		return -1
	}
	local := time.UnixMilli(t - shift).In(s.loc)
	sec := local.Hour()*3600 + local.Minute()*60 + local.Second()
	r := s.blocks[0].rate
	for _, b := range s.blocks {
		if b.start <= sec {
			r = b.rate
		}
	}
	return r
}

// profileJSON is the part of a profile that is read.
type profileJSON struct {
	Basal []struct {
		Time          string   `json:"time"`
		TimeAsSeconds *float64 `json:"timeAsSeconds"`
		Value         float64  `json:"value"`
	} `json:"basal"`
	Timezone string `json:"timezone"`
}

func parseSchedule(raw []byte) *schedule {
	var p profileJSON
	if json.Unmarshal(raw, &p) != nil || len(p.Basal) == 0 {
		return nil
	}
	s := &schedule{loc: time.UTC}
	if loc, err := time.LoadLocation(p.Timezone); err == nil && p.Timezone != "" {
		s.loc = loc
	}
	for _, b := range p.Basal {
		start := 0
		if b.TimeAsSeconds != nil {
			start = int(*b.TimeAsSeconds)
		} else if h, m, ok := strings.Cut(b.Time, ":"); ok {
			hh, _ := strconv.Atoi(h)
			mm, _ := strconv.Atoi(m)
			start = hh*3600 + mm*60
		}
		s.blocks = append(s.blocks, block{start, b.Value})
	}
	sort.Slice(s.blocks, func(i, j int) bool { return s.blocks[i].start < s.blocks[j].start })
	return s
}

// profileSwitch is a switch, with the schedule it runs.
type profileSwitch struct {
	start, end int64 // end 0: until the next switch
	percent    float64
	shift      int64 // ms, positive = later
	sched      *schedule
}

// event is a temp basal, extended bolus or disconnect.
type event struct {
	kind       int // tempBasal, extended, disconnect
	start, end int64
	absolute   *float64 // temp basal: U/h
	percent    *float64 // temp basal: +/- percent of the scheduled rate
	rate       float64  // extended bolus: U/h added
}

const (
	tempBasal = iota
	extended
	disconnect
)

// treatment is the part of a treatment that is read.
type treatment struct {
	Date                   float64  `json:"date"`
	EventType              string   `json:"eventType"`
	IsValid                *bool    `json:"isValid"`
	Duration               *float64 `json:"duration"` // minutes
	DurationInMilliseconds *float64 `json:"durationInMilliseconds"`
	OriginalDuration       *float64 `json:"originalDuration"`

	// Profile Switch
	Profile             string   `json:"profile"`
	OriginalProfileName string   `json:"originalProfileName"`
	Percentage          *float64 `json:"percentage"`
	Timeshift           float64  `json:"timeshift"` // ms
	ProfileJSON         string   `json:"profileJson"`

	// Temp Basal
	Absolute *float64 `json:"absolute"`
	Percent  *float64 `json:"percent"`
	Type     string   `json:"type"`

	// Combo Bolus
	EnteredInsulin       *float64 `json:"enteredinsulin"`
	Rate                 *float64 `json:"rate"`
	IsEmulatingTempBasal bool     `json:"isEmulatingTempBasal"`

	// OpenAPS Offline
	Mode   string `json:"mode"`
	Reason string `json:"reason"`
}

// length is the treatment's duration in ms, as AAPS reads it.
func (t treatment) length() int64 {
	switch {
	case t.DurationInMilliseconds != nil:
		return int64(*t.DurationInMilliseconds)
	case t.Duration != nil:
		return int64(*t.Duration * float64(minute))
	}
	return 0
}

// Build returns the segments of [from, to) (epoch ms, whole minutes), each
// minute evaluated at its start and equal neighbours joined.
func Build(src Sources, from, to int64) []Segment {
	stored := map[string]*schedule{}
	var fallback *schedule // the default profile: what runs before any switch
	if src.Profile != nil {
		var p struct {
			DefaultProfile string                     `json:"defaultProfile"`
			Store          map[string]json.RawMessage `json:"store"`
		}
		if json.Unmarshal(src.Profile, &p) == nil {
			for name, raw := range p.Store {
				stored[name] = parseSchedule(raw)
			}
			fallback = stored[p.DefaultProfile]
		}
	}

	var switches []profileSwitch
	for _, raw := range src.Switches {
		var t treatment
		if json.Unmarshal(raw, &t) != nil || (t.IsValid != nil && !*t.IsValid) {
			continue
		}
		s := profileSwitch{start: int64(t.Date), percent: 100, shift: int64(t.Timeshift), sched: parseSchedule([]byte(t.ProfileJSON))}
		if t.Percentage != nil {
			s.percent = *t.Percentage
		}
		d := t.length()
		if t.OriginalDuration != nil {
			d = int64(*t.OriginalDuration)
		}
		if d > 0 {
			s.end = s.start + d
		}
		if s.sched == nil { // an older switch without profileJson: the stored profile of its name
			name := t.OriginalProfileName
			if name == "" {
				name = t.Profile
			}
			s.sched = stored[name]
		}
		switches = append(switches, s)
	}
	sort.Slice(switches, func(i, j int) bool { return switches[i].start < switches[j].start })

	var temps, extras, offs []event
	for _, raw := range src.Events {
		var t treatment
		if json.Unmarshal(raw, &t) != nil || (t.IsValid != nil && !*t.IsValid) {
			continue
		}
		start := int64(t.Date)
		switch t.EventType {
		case "Temp Basal":
			d := t.length()
			if d <= 0 || (t.Absolute == nil && t.Percent == nil) {
				continue // as AAPS: no rate or no length is no temp basal
			}
			e := event{kind: tempBasal, start: start, end: start + d, absolute: t.Absolute, percent: t.Percent}
			if t.Type == "PUMP_SUSPEND" || t.Type == "EMULATED_PUMP_SUSPEND" {
				zero := 0.0
				e.absolute, e.percent = &zero, nil
			}
			temps = append(temps, e)
		case "Combo Bolus":
			d := t.length()
			if t.EnteredInsulin == nil || d <= 0 || t.IsEmulatingTempBasal {
				continue // emulated by a temp basal, which AAPS uploads as well
			}
			rate := *t.EnteredInsulin / (float64(d) / float64(time.Hour/time.Millisecond))
			if t.Rate != nil {
				rate = *t.Rate
			}
			extras = append(extras, event{kind: extended, start: start, end: start + d, rate: rate})
		case "OpenAPS Offline":
			d := t.length()
			if t.OriginalDuration != nil && *t.OriginalDuration > 0 {
				d = int64(*t.OriginalDuration) // AAPS's running mode may send a fake zero duration
			}
			off := t.Mode == "DISCONNECTED_PUMP" || t.Mode == "SUSPENDED_BY_PUMP" || (t.Mode == "" && t.Reason == "DISCONNECT_PUMP")
			if off && d > 0 {
				offs = append(offs, event{kind: disconnect, start: start, end: start + d})
			}
		}
	}
	// As Nightscout: a newer temp basal ends the one before it.
	sort.Slice(temps, func(i, j int) bool { return temps[i].start < temps[j].start })
	for i := 0; i+1 < len(temps); i++ {
		if temps[i+1].start < temps[i].end {
			temps[i].end = temps[i+1].start
		}
	}

	from -= ((from % minute) + minute) % minute // whole minutes
	var out []Segment
	// t only grows, so next* are the first switch not yet started and the first
	// temp basal not yet over: each list is walked once, not every minute.
	nextSwitch, nextTemp := 0, 0
	for t := from; t < to; t += minute {
		seg := Segment{From: t, To: min(t+minute, to), Scheduled: -1}
		for nextSwitch < len(switches) && switches[nextSwitch].start <= t {
			nextSwitch++
		}
		for nextTemp < len(temps) && temps[nextTemp].end <= t {
			nextTemp++
		}
		sw := switchAt(switches[:nextSwitch], t)
		sched, percent, shift := fallback, 100.0, int64(0)
		if sw != nil {
			sched, percent, shift = sw.sched, sw.percent, sw.shift
		}
		if r := sched.rateAt(t, shift); r >= 0 {
			seg.Scheduled = r * percent / 100
		}
		seg.Rate = math.Max(seg.Scheduled, 0)
		if nextTemp < len(temps) && temps[nextTemp].start <= t { // the temp basals no longer overlap
			e := &temps[nextTemp]
			seg.Temp = true
			switch {
			case e.absolute != nil:
				seg.Rate = *e.absolute
			case seg.Scheduled >= 0:
				seg.Rate = seg.Scheduled * (100 + *e.percent) / 100
			default:
				seg.Rate = 0 // a percent of an unknown schedule
			}
		}
		for i := range extras {
			if extras[i].start <= t && t < extras[i].end {
				seg.Rate += extras[i].rate
				seg.Temp = true
			}
		}
		if activeAt(offs, t) != nil {
			seg.Rate, seg.Temp = 0, true
		}
		if n := len(out); n > 0 && out[n-1].Rate == seg.Rate && out[n-1].Scheduled == seg.Scheduled && out[n-1].Temp == seg.Temp {
			out[n-1].To = seg.To
			continue
		}
		out = append(out, seg)
	}
	return out
}

// switchAt is the switch in force at t among switches started by t: the newest
// one still running (a timed switch ends; one without an end runs until replaced).
func switchAt(switches []profileSwitch, t int64) *profileSwitch {
	for i := len(switches) - 1; i >= 0; i-- {
		s := &switches[i]
		if s.start <= t && (s.end == 0 || t < s.end) {
			return s
		}
	}
	return nil
}

// activeAt is the event running at t, or nil. Only for the short lists of
// disconnects; temp basals are walked in order.
func activeAt(events []event, t int64) *event {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].start <= t && t < events[i].end {
			return &events[i]
		}
	}
	return nil
}

// Total is the insulin of segs in [from, to), in units.
func Total(segs []Segment, from, to int64) float64 {
	var u float64
	for _, s := range segs {
		a, b := max(s.From, from), min(s.To, to)
		if b > a {
			u += s.Rate * float64(b-a) / float64(time.Hour/time.Millisecond)
		}
	}
	return u
}
