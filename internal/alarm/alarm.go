// Package alarm decides which alarms the server sends the phones over the
// /alarm socket (docs/design.md, "Alarms"; background in docs/alarms.md). It
// has no HTTP and no SQL: Check turns the latest data into the alarms in force,
// and a Tracker remembers what was sent and the snoozes.
//
// The payloads follow Nightscout's (lib/plugins/simplealarms.js, timeago.js,
// lib/notifications.js), so AAPS reads them as it reads Nightscout's.
package alarm

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"sucrose/internal/store"
)

// Levels, as Nightscout's (lib/levels.js).
const (
	Announcement = 0
	Warn         = 1
	Urgent       = 2
)

// Groups: one alarm at a time in each, so a low reservoir does not replace a
// low glucose.
const (
	GroupGlucose      = "default"
	GroupStale        = "Time Ago"
	GroupLoop         = "Loop"
	GroupReservoir    = "Reservoir"
	GroupPumpBattery  = "Pump battery"
	GroupPhoneBattery = "Phone battery"
)

// groups lists them in the order events are sent.
var groups = []string{GroupGlucose, GroupStale, GroupLoop, GroupReservoir, GroupPumpBattery, GroupPhoneBattery}

const (
	mmolFactor = 18.0182          // mg/dL per mmol/L, as Nightscout
	freshFor   = 10 * time.Minute // an older reading gives no glucose alarm (as Nightscout)
	staleWarn  = 15 * time.Minute // no reading for this long: a warning
	staleUrg   = 30 * time.Minute // … and this long: urgent
	loopFresh  = 15 * time.Minute // IOB, COB, pump and phone from an older device status are left out
	loopWarn   = 30 * time.Minute // no loop run for this long: a warning (Nightscout's OPENAPS_WARN)
	loopUrg    = 60 * time.Minute // … and this long: urgent (OPENAPS_URGENT)
)

// The pump and phone limits, Nightscout's defaults (PUMP_WARN_RES and the like):
// below the first a warning, below the second urgent.
const (
	reservoirWarn, reservoirUrg = 10, 5  // units
	batteryWarn, batteryUrg     = 30, 20 // percent, for the pump and the phone
)

// Plugin names the Nightscout plugin an alarm comes from, as AAPS expects it.
type Plugin struct {
	Name       string `json:"name"`
	Label      string `json:"label"`
	PluginType string `json:"pluginType"`
	Enabled    bool   `json:"enabled"`
}

var (
	simpleAlarms    = Plugin{"simplealarms", "Simple Alarms", "notification", true}
	timeAgo         = Plugin{"timeago", "Time Ago", "notification", true}
	loopPlugin      = Plugin{"openaps", "OpenAPS", "pill-status", true}
	pumpPlugin      = Plugin{"pump", "Pump", "pill-status", true}
	upbatPlugin     = Plugin{"upbat", "Uploader Battery", "pill-status", true}
	treatmentNotify = Plugin{"treatmentnotify", "Treatment Notifications", "notification", true}
	directionArrows = map[string]string{"DoubleUp": "⇈", "SingleUp": "↑", "FortyFiveUp": "↗", "Flat": "→", "FortyFiveDown": "↘", "SingleDown": "↓", "DoubleDown": "⇊"}
	levelWords      = map[int]string{Warn: "Warning", Urgent: "Urgent"}
)

// Notice is one alarm, announcement or clear, as the socket sends it.
type Notice struct {
	Level          int     `json:"level"`
	Title          string  `json:"title"`
	Message        string  `json:"message"`
	EventName      string  `json:"eventName,omitempty"` // low, high or timeago
	Group          string  `json:"group"`
	Plugin         *Plugin `json:"plugin,omitempty"`
	Key            string  `json:"key,omitempty"`
	IsAnnouncement bool    `json:"isAnnouncement,omitempty"`
	Clear          bool    `json:"clear,omitempty"`
}

// Input is what Check looks at.
type Input struct {
	Readings []store.Reading // newest first; the first two are used
	Status   *Status         // the newest device status; nil when there is none
	Ranges   store.Ranges
	Settings store.AlarmSettings
	Units    string // "mgdl" or "mmol"
}

// Status is what the alarms read from an AAPS device status.
type Status struct {
	Date         time.Time
	IOB, COB     *float64
	Loop         *time.Time // the last loop run: the newer of suggested and enacted
	Reservoir    *float64   // units
	PumpBattery  *float64   // percent
	PhoneBattery *float64   // percent
	Charging     bool       // the phone is charging
}

// fresh tells whether st is at most 15 minutes old at now: only then do its
// IOB, COB, pump and phone figures say something about now.
func (st *Status) fresh(now time.Time) bool {
	return st != nil && now.Sub(st.Date) <= loopFresh
}

// Check returns the alarms in force at now: at most one in each group.
func Check(in Input, now time.Time) []Notice {
	if len(in.Readings) == 0 {
		return nil // nothing ever received: nothing to say
	}
	var out []Notice
	last := in.Readings[0]
	age := now.Sub(time.UnixMilli(last.Date))
	if age < freshFor && last.SGV > 39 {
		if n, ok := glucoseAlarm(in, last, now); ok {
			out = append(out, n)
		}
	}
	level := 0
	if age >= staleUrg && in.Settings.StaleUrgent {
		level = Urgent
	} else if age >= staleWarn && in.Settings.StaleWarn {
		level = Warn
	}
	if level != 0 {
		ago := ageText(age)
		out = append(out, Notice{
			Level:     level,
			Title:     fmt.Sprintf("%s: no data for %s", levelWords[level], ago),
			Message:   fmt.Sprintf("Last received: %s ago\n%s", ago, message(in, now)),
			EventName: "timeago", Group: GroupStale, Plugin: &timeAgo,
			Key: fmt.Sprintf("timeago_%d", level),
		})
	}
	return append(out, deviceAlarms(in, now)...)
}

// deviceAlarms are the loop, reservoir and battery alarms, from the device status.
func deviceAlarms(in Input, now time.Time) []Notice {
	st, set := in.Status, in.Settings
	if st == nil {
		return nil
	}
	var out []Notice
	add := func(level int, group, what string, p *Plugin, key string) {
		out = append(out, Notice{Level: level, Title: levelWords[level] + ": " + what, Message: message(in, now),
			Group: group, Plugin: p, Key: fmt.Sprintf("%s_%d", key, level)})
	}
	// The loop: also when the device status itself is old, as the phone may
	// have stopped altogether.
	if st.Loop != nil && set.Loop {
		if ago := now.Sub(*st.Loop); ago >= loopUrg {
			add(Urgent, GroupLoop, "loop not running for "+ageText(ago), &loopPlugin, "openaps")
		} else if ago >= loopWarn {
			add(Warn, GroupLoop, "loop not running for "+ageText(ago), &loopPlugin, "openaps")
		}
	}
	if !st.fresh(now) {
		return out // an old status says nothing about the pump and phone now
	}
	below := func(v *float64, on bool, warn, urg float64) int {
		switch {
		case v == nil || !on:
			return 0
		case *v < urg:
			return Urgent
		case *v < warn:
			return Warn
		}
		return 0
	}
	if l := below(st.Reservoir, set.Reservoir, reservoirWarn, reservoirUrg); l != 0 {
		add(l, GroupReservoir, "reservoir "+trimNumber(*st.Reservoir)+" U", &pumpPlugin, "pump_reservoir")
	}
	if l := below(st.PumpBattery, set.PumpBattery, batteryWarn, batteryUrg); l != 0 {
		add(l, GroupPumpBattery, fmt.Sprintf("pump battery %.0f%%", *st.PumpBattery), &pumpPlugin, "pump_battery")
	}
	if l := below(st.PhoneBattery, set.PhoneBattery && !st.Charging, batteryWarn, batteryUrg); l != 0 {
		add(l, GroupPhoneBattery, fmt.Sprintf("phone battery %.0f%%", *st.PhoneBattery), &upbatPlugin, "upbat")
	}
	return out
}

// trimNumber writes 9.5 as "9.5" and 4 as "4".
func trimNumber(v float64) string {
	return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64)
}

// ageText writes a time without readings: "16 min", or "19 h 36 min" from an hour on.
func ageText(d time.Duration) string {
	m := int(d / time.Minute)
	if m < 60 {
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// glucoseAlarm compares the reading with the ranges, as Nightscout's simple
// alarms: below very low or above very high is urgent, below low or above
// high a warning. A switched-off urgent alarm falls back to the warning.
func glucoseAlarm(in Input, r store.Reading, now time.Time) (Notice, bool) {
	rg, set := in.Ranges, in.Settings
	level, event := 0, ""
	switch {
	case r.SGV > float64(rg.VeryHigh) && set.UrgentHigh:
		level, event = Urgent, "high"
	case r.SGV > float64(rg.High) && set.High:
		level, event = Warn, "high"
	case r.SGV < float64(rg.VeryLow) && set.UrgentLow:
		level, event = Urgent, "low"
	case r.SGV < float64(rg.Low) && set.Low:
		level, event = Warn, "low"
	default:
		return Notice{}, false
	}
	// AAPS shows only the title, so it carries the value.
	title := fmt.Sprintf("%s %s %s %s", levelWords[level], strings.ToUpper(event), glucose(r.SGV, in.Units), unitLabel(in.Units))
	return Notice{
		Level: level, Title: title, Message: message(in, now), EventName: event,
		Group: GroupGlucose, Plugin: &simpleAlarms, Key: fmt.Sprintf("simplealarms_%d", level),
	}, true
}

// message is Nightscout's default alarm text: "BG Now: <value> <delta> <arrow>
// <unit>", then IOB and COB when known.
func message(in Input, now time.Time) string {
	r := in.Readings[0]
	parts := []string{"BG Now:", glucose(r.SGV, in.Units)}
	if len(in.Readings) > 1 {
		prev := in.Readings[1]
		if gap := r.Date - prev.Date; gap > 0 && gap <= freshFor.Milliseconds() {
			parts = append(parts, delta(r.SGV-prev.SGV, in.Units))
		}
	}
	if a, ok := directionArrows[r.Direction]; ok {
		parts = append(parts, a)
	}
	lines := []string{strings.Join(append(parts, unitLabel(in.Units)), " ")}
	if st := in.Status; st.fresh(now) {
		if st.IOB != nil {
			lines = append(lines, fmt.Sprintf("IOB: %.2fU", *st.IOB))
		}
		if st.COB != nil {
			lines = append(lines, fmt.Sprintf("COB: %.0fg", *st.COB))
		}
	}
	return strings.Join(lines, "\n")
}

func unitLabel(units string) string {
	if units == "mmol" {
		return "mmol/L"
	}
	return "mg/dL"
}

func glucose(mgdl float64, units string) string {
	if units == "mmol" {
		return fmt.Sprintf("%.1f", mgdl/mmolFactor)
	}
	return fmt.Sprintf("%.0f", mgdl)
}

func delta(mgdl float64, units string) string {
	if units == "mmol" {
		return fmt.Sprintf("%+.1f", mgdl/mmolFactor)
	}
	return fmt.Sprintf("%+.0f", math.Round(mgdl))
}

// Source is where Load reads from; *store.Store has these methods (and so has
// the web pages' Data). An interface, so this package needs no SQL.
type Source interface {
	LatestGlucose(n int) ([]store.Reading, error)
	LatestDeviceStatus() ([]byte, error)
	Ranges() (store.Ranges, error)
	AlarmSettings() (store.AlarmSettings, error)
	Units() (string, error)
}

// Load reads what the alarms look at: the two newest readings, the newest
// device status, the ranges, the alarm switches and the unit.
func Load(src Source, now time.Time) (Input, error) {
	var in Input
	var err error
	if in.Readings, err = src.LatestGlucose(2); err != nil {
		return in, err
	}
	if doc, err := src.LatestDeviceStatus(); err == nil && doc != nil {
		in.Status = StatusOf(doc)
	}
	if in.Ranges, err = src.Ranges(); err != nil {
		return in, err
	}
	if in.Settings, err = src.AlarmSettings(); err != nil {
		return in, err
	}
	in.Units, err = src.Units()
	return in, err
}

// StatusOf reads an AAPS device status; nil when it is not JSON or has no date.
func StatusOf(doc []byte) *Status {
	var m struct {
		Date            float64  `json:"date"`
		UploaderBattery *float64 `json:"uploaderBattery"`
		IsCharging      bool     `json:"isCharging"`
		Pump            struct {
			Reservoir *float64 `json:"reservoir"`
			Battery   struct {
				Percent *float64 `json:"percent"`
			} `json:"battery"`
		} `json:"pump"`
		OpenAPS struct {
			IOB struct {
				IOB *float64 `json:"iob"`
			} `json:"iob"`
			Suggested struct {
				COB       *float64 `json:"COB"`
				Timestamp string   `json:"timestamp"`
			} `json:"suggested"`
			Enacted struct {
				COB       *float64 `json:"COB"`
				Timestamp string   `json:"timestamp"`
			} `json:"enacted"`
		} `json:"openaps"`
	}
	if json.Unmarshal(doc, &m) != nil || m.Date <= 0 {
		return nil
	}
	o := m.OpenAPS
	st := &Status{Date: time.UnixMilli(int64(m.Date)), IOB: o.IOB.IOB, COB: o.Suggested.COB,
		Reservoir: m.Pump.Reservoir, PumpBattery: m.Pump.Battery.Percent, PhoneBattery: m.UploaderBattery, Charging: m.IsCharging}
	if st.COB == nil {
		st.COB = o.Enacted.COB
	}
	for _, ts := range []string{o.Suggested.Timestamp, o.Enacted.Timestamp} {
		if t, err := time.Parse(time.RFC3339Nano, ts); err == nil && (st.Loop == nil || t.After(*st.Loop)) {
			st.Loop = &t
		}
	}
	return st
}

// AnnouncementOf turns an Announcement treatment into the notice Nightscout's
// treatmentnotify sends; ok is false for any other document.
func AnnouncementOf(doc []byte) (n Notice, ok bool) {
	var t struct {
		EventType string `json:"eventType"`
		Notes     string `json:"notes"`
	}
	if json.Unmarshal(doc, &t) != nil || t.EventType != "Announcement" {
		return Notice{}, false
	}
	return Notice{Level: Announcement, Title: "Announcement", Message: t.Notes, Group: "Announcement",
		Plugin: &treatmentNotify, IsAnnouncement: true}, true
}
