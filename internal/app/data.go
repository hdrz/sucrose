package app

// GET /data: what the daily view draws, as compact arrays (docs/design.md,
// "Web page").

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"time"

	"sucrose/internal/store"
)

// allowedHours are the time ranges the page offers.
var allowedHours = map[int]bool{3: true, 6: true, 12: true, 24: true, 48: true, 168: true}

// maxDeltaGap: the change since the last reading is shown only when the two
// readings are at most this far apart.
const maxDeltaGap = 15 * time.Minute

// series are times (epoch seconds, as uPlot wants them) and values.
type glucoseSeries struct {
	T []float64 `json:"t"`
	V []float64 `json:"v"`
}

type carbSeries struct {
	T []float64 `json:"t"`
	G []float64 `json:"g"`
}

type bolusSeries struct {
	T   []float64 `json:"t"`
	U   []float64 `json:"u"`
	SMB []bool    `json:"smb"`
}

type current struct {
	T         int64    `json:"t"` // epoch ms
	V         float64  `json:"v"` // mg/dL
	Direction string   `json:"direction"`
	Delta     *float64 `json:"delta"` // mg/dL since the reading before; null after a gap
}

// status is the summary of the latest device status; a field is null when the
// document does not have it.
type status struct {
	IOB          *float64 `json:"iob"`
	COB          *float64 `json:"cob"`
	LoopAt       int64    `json:"loopAt"` // epoch ms of the last loop, 0 when unknown
	Reservoir    *float64 `json:"reservoir"`
	PumpBattery  *float64 `json:"pumpBattery"`
	PhoneBattery *float64 `json:"phoneBattery"`
}

type pageData struct {
	Now     int64         `json:"now"`
	From    int64         `json:"from"`
	To      int64         `json:"to"`
	Glucose glucoseSeries `json:"glucose"`
	Carbs   carbSeries    `json:"carbs"`
	Bolus   bolusSeries   `json:"bolus"`
	Current *current      `json:"current"`
	Status  *status       `json:"status"`
	Ranges  store.Ranges  `json:"ranges"`
}

func seconds(ms int64) float64 { return float64(ms) / 1000 }

func (p *pages) data(w http.ResponseWriter, r *http.Request) {
	hours := 6
	if s := r.URL.Query().Get("hours"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || !allowedHours[n] {
			http.Error(w, "hours must be 3, 6, 12, 24, 48 or 168", http.StatusBadRequest)
			return
		}
		hours = n
	}
	now := p.Now()
	d := pageData{
		Now: now.UnixMilli(), From: now.Add(-time.Duration(hours) * time.Hour).UnixMilli(), To: now.UnixMilli(),
		// Empty, not null, when there is nothing: the page can loop over them.
		Glucose: glucoseSeries{T: []float64{}, V: []float64{}},
		Carbs:   carbSeries{T: []float64{}, G: []float64{}},
		Bolus:   bolusSeries{T: []float64{}, U: []float64{}, SMB: []bool{}},
	}

	readings, err := p.Data.Glucose(d.From, d.To)
	if err != nil {
		internalError(w, err)
		return
	}
	for _, rd := range readings {
		d.Glucose.T = append(d.Glucose.T, seconds(rd.Date))
		d.Glucose.V = append(d.Glucose.V, rd.SGV)
	}

	treatments, err := p.Data.Treatments(d.From, d.To)
	if err != nil {
		internalError(w, err)
		return
	}
	for _, t := range treatments {
		if t.Carbs > 0 {
			d.Carbs.T = append(d.Carbs.T, seconds(t.Date))
			d.Carbs.G = append(d.Carbs.G, t.Carbs)
		}
		if t.Insulin > 0 {
			d.Bolus.T = append(d.Bolus.T, seconds(t.Date))
			d.Bolus.U = append(d.Bolus.U, t.Insulin)
			d.Bolus.SMB = append(d.Bolus.SMB, t.SMB)
		}
	}

	latest, err := p.Data.LatestGlucose(2)
	if err != nil {
		internalError(w, err)
		return
	}
	if len(latest) > 0 {
		c := &current{T: latest[0].Date, V: latest[0].SGV, Direction: latest[0].Direction}
		if len(latest) == 2 && time.Duration(latest[0].Date-latest[1].Date)*time.Millisecond <= maxDeltaGap {
			delta := latest[0].SGV - latest[1].SGV
			c.Delta = &delta
		}
		d.Current = c
	}

	doc, err := p.Data.LatestDeviceStatus()
	if err != nil {
		internalError(w, err)
		return
	}
	if doc != nil {
		d.Status = statusOf(doc)
	}

	if d.Ranges, err = p.Data.Ranges(); err != nil {
		internalError(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(d)
}

// statusOf reads the summary out of an AAPS devicestatus document. Missing or
// odd fields stay null; a document that is not JSON gives an empty summary.
func statusOf(doc []byte) *status {
	var m map[string]any
	json.Unmarshal(doc, &m)
	s := &status{
		IOB:         number(m, "openaps", "iob", "iob"),
		COB:         first(number(m, "openaps", "suggested", "COB"), number(m, "openaps", "enacted", "COB")),
		Reservoir:   number(m, "pump", "reservoir"),
		PumpBattery: number(m, "pump", "battery", "percent"),
		PhoneBattery: first(number(m, "uploaderBattery"),
			number(m, "uploader", "battery")),
	}
	// The last loop: when AAPS last enacted, or else last suggested.
	for _, path := range [][]string{{"openaps", "enacted", "timestamp"}, {"openaps", "suggested", "timestamp"}} {
		if t, ok := lookup(m, path...).(string); ok {
			if when, err := time.Parse(time.RFC3339Nano, t); err == nil {
				s.LoopAt = when.UnixMilli()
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
