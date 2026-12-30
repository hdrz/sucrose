package app

// GET /data and GET /status: what the page draws (docs/design.md, "Web page").
// The format is the one the page design asks for: lists of [time, value]
// pairs, times in Unix seconds.

import (
	"compress/gzip"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"sucrose/internal/alarm"
	"sucrose/internal/basal"
	"sucrose/internal/store"
)

// maxSpan is the longest time span one /data request may ask for. The 90-day
// statistics compare with the 90 days before, so they ask for 180 days.
const maxSpan = 400 * 24 * time.Hour

// point is one [time, value] pair: Unix seconds and a number.
type point [2]float64

type rangeData struct {
	Glucose []point        `json:"glucose"` // mg/dL
	Carbs   []point        `json:"carbs"`   // g
	Bolus   []point        `json:"bolus"`   // U, without SMBs
	SMB     []point        `json:"smb"`     // U
	Basal   []basalSegment `json:"basal"`   // up to now
}

// basalSegment is [from s, to s, rate U/h, scheduled U/h (-1: no profile known),
// temp 1 when a temp basal, extended bolus or disconnect sets the rate, else 0].
type basalSegment [5]float64

// basalOf builds the basal of [from, to) epoch ms, cut at now: what ran, not
// what is planned.
func (p *pages) basalOf(from, to int64) ([]basal.Segment, error) {
	to = min(to, p.Now().UnixMilli())
	if to <= from {
		return nil, nil
	}
	prof, err := p.Data.LatestProfile()
	if err != nil {
		return nil, err
	}
	switches, err := p.Data.ProfileSwitches()
	if err != nil {
		return nil, err
	}
	events, err := p.Data.BasalEvents(from, to)
	if err != nil {
		return nil, err
	}
	return basal.Build(basal.Sources{Profile: prof, Switches: switches, Events: events}, from, to), nil
}

func seconds(ms int64) float64 { return float64(ms) / 1000 }

// parseSeconds reads a Unix time in seconds (fractions allowed) as epoch ms.
func parseSeconds(s string) (int64, bool) {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > 1e11 {
		return 0, false
	}
	return int64(math.Round(f * 1000)), true
}

// data: GET /data?from=<s>&to=<s>, from inclusive, to exclusive, every list
// sorted by time.
func (p *pages) data(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, ok1 := parseSeconds(q.Get("from"))
	to, ok2 := parseSeconds(q.Get("to"))
	if !ok1 || !ok2 || to <= from || time.Duration(to-from)*time.Millisecond > maxSpan {
		http.Error(w, "from and to must be Unix seconds, from before to, at most 400 days apart", http.StatusBadRequest)
		return
	}
	last := to - 1 // the store's ranges include both ends; to is excluded here

	// Empty lists, not null, when there is nothing: the page can loop over them.
	d := rangeData{Glucose: []point{}, Carbs: []point{}, Bolus: []point{}, SMB: []point{}, Basal: []basalSegment{}}
	segs, err := p.basalOf(from, to)
	if err != nil {
		internalError(w, err)
		return
	}
	for _, s := range segs {
		if s.Scheduled < 0 && !s.Temp {
			continue // no profile and no temp basal: the basal is not known, so not drawn
		}
		temp := 0.0
		if s.Temp {
			temp = 1
		}
		d.Basal = append(d.Basal, basalSegment{seconds(s.From), seconds(s.To), round2(s.Rate), round2(s.Scheduled), temp})
	}
	readings, err := p.Data.Glucose(from, last)
	if err != nil {
		internalError(w, err)
		return
	}
	for _, rd := range readings {
		d.Glucose = append(d.Glucose, point{seconds(rd.Date), rd.SGV})
	}
	treatments, err := p.Data.Treatments(from, last)
	if err != nil {
		internalError(w, err)
		return
	}
	for _, t := range treatments {
		if t.Carbs > 0 {
			d.Carbs = append(d.Carbs, point{seconds(t.Date), t.Carbs})
		}
		switch {
		case t.Insulin > 0 && t.SMB:
			d.SMB = append(d.SMB, point{seconds(t.Date), t.Insulin})
		case t.Insulin > 0:
			d.Bolus = append(d.Bolus, point{seconds(t.Date), t.Insulin})
		}
	}
	writeJSON(w, r, d)
}

// status is the loop's state, from the newest device status and reading.
// Fields the documents do not have are left out; the page shows a dash.
type status struct {
	IOB          *float64 `json:"iob,omitempty"`
	COB          *float64 `json:"cob,omitempty"`
	Loop         *float64 `json:"loop,omitempty"` // Unix seconds of the last loop
	Reservoir    *float64 `json:"reservoir,omitempty"`
	PumpBattery  *float64 `json:"pumpBattery,omitempty"`
	PhoneBattery *float64 `json:"phoneBattery,omitempty"`
	Trend        string   `json:"trend,omitempty"` // the newest reading's direction, e.g. "Flat"

	Forecast *forecast              `json:"forecast,omitempty"` // the latest loop run's curves, when fresh
	Curves   store.ForecastSettings `json:"curves"`             // which curves to draw, and their colors (Admin page)

	Alarms []alarmState `json:"alarms,omitempty"` // the alarms in force, as the phones get them
	Basal  *basalNow    `json:"basal,omitempty"`  // the basal running now; nil when none is known
}

// basalNow is the basal running now.
type basalNow struct {
	Rate      float64 `json:"rate"`      // U/h
	Scheduled float64 `json:"scheduled"` // U/h from the profile; -1 when none is known
	Temp      bool    `json:"temp"`
}

// round2 keeps two decimals, as the page shows them (and smaller JSON).
func round2(v float64) float64 { return math.Round(v*100) / 100 }

// alarmState is an alarm in force, for the Timeline's banner.
type alarmState struct {
	Level   int    `json:"level"` // 1 warning, 2 urgent
	Title   string `json:"title"`
	Snoozed bool   `json:"snoozed"`
}

// alarmsOf checks the alarms as the server sends them (internal/alarm). The
// banner is only shown, so an error leaves it out.
func (p *pages) alarmsOf() []alarmState {
	in, err := alarm.Load(p.Data, p.Now())
	if err != nil {
		return nil
	}
	var out []alarmState
	for _, n := range alarm.Check(in, p.Now()) {
		snoozed := p.AlarmSnoozed != nil && p.AlarmSnoozed(n.Level, n.Group)
		out = append(out, alarmState{n.Level, n.Title, snoozed})
	}
	return out
}

// statusAnswer: GET /status.
func (p *pages) statusAnswer(w http.ResponseWriter, r *http.Request) {
	s := &status{}
	doc, err := p.Data.LatestDeviceStatus()
	if err != nil {
		internalError(w, err)
		return
	}
	if doc != nil {
		s = statusOf(doc)
		s.Forecast = forecastOf(doc, p.Now())
	}
	s.Alarms = p.alarmsOf()
	now := p.Now().UnixMilli()
	if segs, err := p.basalOf(now-60000, now+1); err == nil && len(segs) > 0 { // only shown: an error leaves it out
		b := segs[len(segs)-1]
		if b.Scheduled >= 0 || b.Temp {
			s.Basal = &basalNow{round2(b.Rate), round2(b.Scheduled), b.Temp}
		}
	}
	if s.Curves, err = p.Data.ForecastSettings(); err != nil {
		internalError(w, err)
		return
	}
	latest, err := p.Data.LatestGlucose(1)
	if err != nil {
		internalError(w, err)
		return
	}
	if len(latest) == 1 {
		s.Trend = latest[0].Direction
	}
	writeJSON(w, r, s)
}

// writeJSON answers v as JSON, gzipped when the browser accepts it: 180 days
// of readings are about 1 MB as JSON, a quarter of that gzipped.
func writeJSON(w http.ResponseWriter, r *http.Request, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Add("Vary", "Accept-Encoding")
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		json.NewEncoder(w).Encode(v)
		return
	}
	h.Set("Content-Encoding", "gzip")
	gz := gzip.NewWriter(w)
	defer gz.Close() // defer: the gzip end is written when writeJSON returns
	json.NewEncoder(gz).Encode(v)
}

// statusOf reads the summary out of an AAPS devicestatus document. Missing or
// odd fields stay out; a document that is not JSON gives an empty summary.
func statusOf(doc []byte) *status {
	var m map[string]any
	json.Unmarshal(doc, &m)
	s := &status{
		IOB:          number(m, "openaps", "iob", "iob"),
		COB:          first(number(m, "openaps", "suggested", "COB"), number(m, "openaps", "enacted", "COB")),
		Reservoir:    number(m, "pump", "reservoir"),
		PumpBattery:  number(m, "pump", "battery", "percent"),
		PhoneBattery: first(number(m, "uploaderBattery"), number(m, "uploader", "battery")),
	}
	// The last loop: when AAPS last enacted, or else last suggested.
	for _, path := range [][]string{{"openaps", "enacted", "timestamp"}, {"openaps", "suggested", "timestamp"}} {
		if t, ok := lookup(m, path...).(string); ok {
			if when, err := time.Parse(time.RFC3339Nano, t); err == nil {
				loop := seconds(when.UnixMilli())
				s.Loop = &loop
				break
			}
		}
	}
	return s
}

// lookup follows keys through nested objects.
func lookup(m map[string]any, keys ...string) any {
	var v any = m
	for _, k := range keys {
		obj, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = obj[k]
	}
	return v
}

// number returns the number at keys, or nil.
func number(m map[string]any, keys ...string) *float64 {
	f, ok := lookup(m, keys...).(float64)
	if !ok || math.IsNaN(f) {
		return nil
	}
	return &f
}

func first(a, b *float64) *float64 {
	if a != nil {
		return a
	}
	return b
}
