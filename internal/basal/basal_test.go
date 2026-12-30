package basal_test

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"sucrose/internal/basal"
)

// day is 2026-12-30 00:00 UTC; times below are minutes after it.
var day = time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC).UnixMilli()

func at(minutes int) int64 { return day + int64(minutes)*60000 }

// luli: 0.7 U/h from midnight, 0.9 from 06:00, 0.8 from 12:00 (UTC).
const luli = `{"timezone":"UTC","basal":[{"time":"00:00","timeAsSeconds":0,"value":0.7},{"time":"06:00","timeAsSeconds":21600,"value":0.9},{"time":"12:00","value":0.8}]}`

func profileDoc(def string) []byte {
	return []byte(`{"defaultProfile":"` + def + `","store":{"luli":` + luli + `,"buli":{"timezone":"UTC","basal":[{"time":"00:00","value":1.2}]}}}`)
}

func doc(format string, a ...any) []byte { return []byte(fmt.Sprintf(format, a...)) }

// rateAt finds the segment holding t.
func rateAt(t *testing.T, segs []basal.Segment, when int64) basal.Segment {
	t.Helper()
	for _, s := range segs {
		if s.From <= when && when < s.To {
			return s
		}
	}
	t.Fatalf("no segment at %d", when)
	return basal.Segment{}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestTheDefaultProfileRunsBeforeAnySwitch(t *testing.T) {
	segs := basal.Build(basal.Sources{Profile: profileDoc("luli")}, at(0), at(24*60))
	for _, c := range []struct {
		min  int
		want float64
	}{{0, 0.7}, {359, 0.7}, {360, 0.9}, {12 * 60, 0.8}} {
		if s := rateAt(t, segs, at(c.min)); !near(s.Rate, c.want) || !near(s.Scheduled, c.want) || s.Temp {
			t.Errorf("%d min: %+v, want %v", c.min, s, c.want)
		}
	}
	// Equal minutes are joined: three blocks, three segments.
	if len(segs) != 3 {
		t.Errorf("%d segments: %+v", len(segs), segs)
	}
	// A day of luli: 6 h × 0.7 + 6 h × 0.9 + 12 h × 0.8 = 19.2 U.
	if u := basal.Total(segs, at(0), at(24*60)); !near(u, 19.2) {
		t.Errorf("total %v", u)
	}
}

func TestProfileSwitches(t *testing.T) {
	src := basal.Sources{Profile: profileDoc("luli"), Switches: [][]byte{
		doc(`{"date":%d,"eventType":"Profile Switch","profile":"buli","percentage":100,"duration":0}`, at(60)),
		// luli at 120 %, shifted 1 h later, carrying its profile.
		doc(`{"date":%d,"eventType":"Profile Switch","profile":"luli (120%%,1h)","originalProfileName":"luli","percentage":120,"timeshift":3600000,"duration":0,"profileJson":%q}`, at(120), luli),
		// A timed switch for 30 minutes at 50 %.
		doc(`{"date":%d,"eventType":"Profile Switch","profile":"luli (50%%)","percentage":50,"duration":30,"profileJson":%q}`, at(600), luli),
		// A deleted switch counts for nothing.
		doc(`{"date":%d,"eventType":"Profile Switch","profile":"buli","isValid":false}`, at(400)),
	}}
	segs := basal.Build(src, at(0), at(24*60))
	for _, c := range []struct {
		min  int
		want float64
	}{
		{30, 0.7},           // before any switch: the default profile
		{90, 1.2},           // buli, by name from the stored profiles
		{150, 0.7 * 1.2},    // luli 120 %
		{6 * 60, 0.7 * 1.2}, // shifted an hour later: 06:00 still runs the midnight block
		{7 * 60, 0.9 * 1.2},
		{610, 0.9 * 0.5}, // the timed switch
		{640, 0.9 * 1.2}, // over: back to luli 120 %
		{13 * 60, 0.8 * 1.2},
	} {
		if s := rateAt(t, segs, at(c.min)); !near(s.Rate, c.want) {
			t.Errorf("%d min: %v, want %v", c.min, s.Rate, c.want)
		}
	}
}

func TestTempBasals(t *testing.T) {
	src := basal.Sources{Profile: profileDoc("luli"), Events: [][]byte{
		doc(`{"date":%d,"eventType":"Temp Basal","absolute":2.5,"rate":2.5,"duration":30}`, at(60)),
		doc(`{"date":%d,"eventType":"Temp Basal","percent":-50,"rate":0.35,"durationInMilliseconds":3600000}`, at(120)),
		// A newer one ends the one before it.
		doc(`{"date":%d,"eventType":"Temp Basal","absolute":1.5,"duration":60}`, at(200)),
		doc(`{"date":%d,"eventType":"Temp Basal","absolute":0.4,"duration":60}`, at(220)),
		// A suspend counts as zero, whatever the rate says.
		doc(`{"date":%d,"eventType":"Temp Basal","absolute":0.7,"type":"PUMP_SUSPEND","duration":20}`, at(300)),
		// Without a length or a rate: no temp basal, as AAPS.
		doc(`{"date":%d,"eventType":"Temp Basal","absolute":3,"duration":0}`, at(330)),
		doc(`{"date":%d,"eventType":"Temp Basal","duration":10}`, at(340)),
	}}
	segs := basal.Build(src, at(0), at(24*60))
	for _, c := range []struct {
		min  int
		want float64
		temp bool
	}{
		{59, 0.7, false}, {60, 2.5, true}, {89, 2.5, true}, {90, 0.7, false},
		{130, 0.35, true}, // -50 % of 0.7
		{210, 1.5, true}, {220, 0.4, true}, {280, 0.7, false},
		{310, 0, true}, {335, 0.7, false}, {345, 0.7, false},
	} {
		s := rateAt(t, segs, at(c.min))
		if !near(s.Rate, c.want) || s.Temp != c.temp || !near(s.Scheduled, 0.7) {
			t.Errorf("%d min: %+v, want %v temp %v", c.min, s, c.want, c.temp)
		}
	}
}

func TestExtendedBolusesAndDisconnects(t *testing.T) {
	src := basal.Sources{Profile: profileDoc("luli"), Events: [][]byte{
		// 2 U over 2 hours: +1 U/h.
		doc(`{"date":%d,"eventType":"Combo Bolus","enteredinsulin":2,"duration":120}`, at(60)),
		// Emulated by a temp basal (also uploaded): not counted twice.
		doc(`{"date":%d,"eventType":"Combo Bolus","enteredinsulin":5,"duration":60,"isEmulatingTempBasal":true}`, at(240)),
		doc(`{"date":%d,"eventType":"OpenAPS Offline","mode":"DISCONNECTED_PUMP","duration":0,"originalDuration":1800000}`, at(120)),
		// The loop suspended: the pump still runs the profile.
		doc(`{"date":%d,"eventType":"OpenAPS Offline","mode":"SUSPENDED_BY_USER","duration":60}`, at(300)),
		doc(`{"date":%d,"eventType":"OpenAPS Offline","reason":"DISCONNECT_PUMP","duration":15}`, at(400)),
	}}
	segs := basal.Build(src, at(0), at(24*60))
	for _, c := range []struct {
		min  int
		want float64
	}{{90, 1.7}, {130, 0}, {160, 1.7}, {250, 0.7}, {310, 0.7}, {405, 0}, {420, 0.9}} {
		if s := rateAt(t, segs, at(c.min)); !near(s.Rate, c.want) {
			t.Errorf("%d min: %v, want %v", c.min, s.Rate, c.want)
		}
	}
}

// Without any profile: no scheduled rate, but absolute temp basals still count.
func TestWithoutAProfile(t *testing.T) {
	src := basal.Sources{Events: [][]byte{doc(`{"date":%d,"eventType":"Temp Basal","absolute":1,"duration":60}`, at(60))}}
	segs := basal.Build(src, at(0), at(180))
	if s := rateAt(t, segs, at(0)); s.Rate != 0 || s.Scheduled != -1 {
		t.Errorf("before: %+v", s)
	}
	if s := rateAt(t, segs, at(90)); s.Rate != 1 || s.Scheduled != -1 || !s.Temp {
		t.Errorf("temp: %+v", s)
	}
	if u := basal.Total(segs, at(0), at(180)); !near(u, 1) {
		t.Errorf("total %v", u)
	}
}

func TestProfileTimeZone(t *testing.T) {
	berlin := strings.Replace(luli, `"timezone":"UTC"`, `"timezone":"Europe/Berlin"`, 1)
	src := basal.Sources{Profile: []byte(`{"defaultProfile":"luli","store":{"luli":` + berlin + `}}`)}
	// 05:30 UTC is 06:30 in Berlin in winter: the 06:00 block.
	if s := rateAt(t, basal.Build(src, at(0), at(24*60)), at(5*60+30)); !near(s.Rate, 0.9) {
		t.Errorf("Berlin: %v", s.Rate)
	}
}

// 180 days with a temp basal every 30 minutes, as AAPS: quick enough for a page.
func TestHalfAYearIsQuick(t *testing.T) {
	var events [][]byte
	for m := 0; m < 180*24*60; m += 30 {
		events = append(events, doc(`{"date":%d,"eventType":"Temp Basal","absolute":%.2f,"duration":30}`, at(m-180*24*60), float64(m%90)/100))
	}
	start := time.Now()
	segs := basal.Build(basal.Sources{Profile: profileDoc("luli"), Events: events}, at(-180*24*60), at(0))
	if d := time.Since(start); d > 2*time.Second || len(segs) == 0 {
		t.Errorf("%d segments in %v", len(segs), d)
	}
}
