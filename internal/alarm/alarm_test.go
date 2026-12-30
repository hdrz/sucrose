package alarm_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"sucrose/internal/alarm"
	"sucrose/internal/store"
)

var now = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

// at is a reading minutes ago.
func at(minutesAgo float64, sgv float64, dir string) store.Reading {
	return store.Reading{Date: now.Add(-time.Duration(minutesAgo * float64(time.Minute))).UnixMilli(), SGV: sgv, Direction: dir}
}

// fresh is an input with one reading taken at t.
func fresh(t time.Time, sgv float64) alarm.Input {
	return input(store.Reading{Date: t.UnixMilli(), SGV: sgv})
}

func input(readings ...store.Reading) alarm.Input {
	return alarm.Input{Readings: readings, Ranges: store.DefaultRanges, Settings: store.DefaultAlarms, Units: "mgdl"}
}

func only(t *testing.T, got []alarm.Notice) alarm.Notice {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("got %d notices, want 1: %+v", len(got), got)
	}
	return got[0]
}

// The four glucose alarms use the Admin ranges (54, 70, 180, 250 by default):
// below very low or above very high is urgent, below low or above high a warning.
func TestGlucoseLevels(t *testing.T) {
	cases := []struct {
		sgv       float64
		level     int
		eventName string
	}{
		{53, alarm.Urgent, "low"}, {54, alarm.Warn, "low"}, {69, alarm.Warn, "low"},
		{70, 0, ""}, {180, 0, ""},
		{181, alarm.Warn, "high"}, {250, alarm.Warn, "high"}, {251, alarm.Urgent, "high"},
	}
	for _, c := range cases {
		got := alarm.Check(input(at(1, c.sgv, "Flat")), now)
		if c.level == 0 {
			if len(got) != 0 {
				t.Errorf("%v: %+v, want none", c.sgv, got)
			}
			continue
		}
		n := only(t, got)
		if n.Level != c.level || n.EventName != c.eventName || n.Group != "default" || n.Plugin.Name != "simplealarms" {
			t.Errorf("%v: %+v", c.sgv, n)
		}
	}
}

func TestGlucoseTitleAndMessage(t *testing.T) {
	iob, cob := 1.234, 24.0
	in := input(at(1, 52, "SingleDown"), at(6, 56, "Flat"))
	in.IOB, in.COB = &iob, &cob
	n := only(t, alarm.Check(in, now))
	// AAPS shows only the title, so it carries the value.
	if n.Title != "Urgent LOW 52 mg/dL" || n.Key != "simplealarms_2" {
		t.Errorf("title %q key %q", n.Title, n.Key)
	}
	if n.Message != "BG Now: 52 -4 ↓ mg/dL\nIOB: 1.23U\nCOB: 24g" {
		t.Errorf("message %q", n.Message)
	}
	in.Units = "mmol"
	n = only(t, alarm.Check(in, now))
	if n.Title != "Urgent LOW 2.9 mmol/L" || !strings.HasPrefix(n.Message, "BG Now: 2.9 -0.2 ↓ mmol/L") {
		t.Errorf("mmol: %q %q", n.Title, n.Message)
	}
}

func TestSwitchedOffAlarmsAreNotSent(t *testing.T) {
	in := input(at(1, 52, ""))
	in.Settings.UrgentLow = false
	// Below very low with the urgent alarm off: still below low, so the warning.
	if n := only(t, alarm.Check(in, now)); n.Level != alarm.Warn {
		t.Errorf("urgent off: %+v", n)
	}
	in.Settings.Low = false
	if got := alarm.Check(in, now); len(got) != 0 {
		t.Errorf("both off: %+v", got)
	}
}

// As Nightscout: a reading 10 minutes old or more, or 39 and below (the
// sensor's "LOW"), gives no glucose alarm.
func TestOldOrSensorLowReadingsGiveNoGlucoseAlarm(t *testing.T) {
	for _, r := range []store.Reading{at(10, 40, ""), at(1, 39, "")} {
		for _, n := range alarm.Check(input(r), now) {
			if n.Group == "default" {
				t.Errorf("%+v: %+v", r, n)
			}
		}
	}
}

func TestNoData(t *testing.T) {
	if got := alarm.Check(input(at(14, 120, "")), now); len(got) != 0 {
		t.Errorf("14 min: %+v", got)
	}
	n := only(t, alarm.Check(input(at(16, 120, "Flat")), now))
	if n.Level != alarm.Warn || n.Group != "Time Ago" || n.EventName != "timeago" || n.Title != "Warning: no data for 16 min" ||
		!strings.HasPrefix(n.Message, "Last received: 16 min ago\nBG Now: 120") {
		t.Errorf("16 min: %+v", n)
	}
	if n := only(t, alarm.Check(input(at(31, 120, "")), now)); n.Level != alarm.Urgent || n.Title != "Urgent: no data for 31 min" {
		t.Errorf("31 min: %+v", n)
	}
	in := input(at(31, 120, ""))
	in.Settings.StaleUrgent = false
	if n := only(t, alarm.Check(in, now)); n.Level != alarm.Warn {
		t.Errorf("urgent off: %+v", n)
	}
	// A long gap is written in hours.
	if n := only(t, alarm.Check(input(at(19*60+36, 120, "")), now)); n.Title != "Urgent: no data for 19 h 36 min" ||
		!strings.HasPrefix(n.Message, "Last received: 19 h 36 min ago") {
		t.Errorf("19 h: %+v", n)
	}
	// Nothing ever received: nothing to say.
	if got := alarm.Check(input(), now); len(got) != 0 {
		t.Errorf("no readings: %+v", got)
	}
}

func names(events []alarm.Event) string {
	var s []string
	for _, e := range events {
		s = append(s, e.Name)
	}
	return strings.Join(s, " ")
}

// The tracker sends an alarm when it starts, again at most every 5 minutes
// while it lasts, and a clear when it ends.
func TestTrackerRepeatsAndClears(t *testing.T) {
	var tr alarm.Tracker
	low := input(at(0, 60, ""))
	if got := names(tr.Update(low, now)); got != "alarm" {
		t.Fatalf("start: %q", got)
	}
	if got := names(tr.Tick(now.Add(time.Minute))); got != "" {
		t.Errorf("a tick a minute later: %q", got)
	}
	if got := names(tr.Update(low, now.Add(5*time.Minute))); got != "alarm" {
		t.Errorf("5 minutes later: %q", got)
	}
	// Lower: urgent at once.
	if got := names(tr.Update(input(at(0, 50, "")), now.Add(6*time.Minute))); got != "urgent_alarm" {
		t.Errorf("worse: %q", got)
	}
	// Back up to low: the urgent one is cleared first.
	if got := names(tr.Update(input(at(0, 60, "")), now.Add(7*time.Minute))); got != "clear_alarm alarm" {
		t.Errorf("better: %q", got)
	}
	if got := names(tr.Update(input(at(0, 100, "")), now.Add(8*time.Minute))); got != "clear_alarm" {
		t.Errorf("in range: %q", got)
	}
	if got := names(tr.Tick(now.Add(9 * time.Minute))); got != "" {
		t.Errorf("nothing in force: %q", got)
	}
}

// The no-data alarm grows with time alone: the ticks find it.
func TestTrackerTickFindsNoData(t *testing.T) {
	var tr alarm.Tracker
	tr.Update(input(at(0, 120, "")), now)
	if got := names(tr.Tick(now.Add(14 * time.Minute))); got != "" {
		t.Errorf("14 min: %q", got)
	}
	if got := names(tr.Tick(now.Add(15 * time.Minute))); got != "alarm" {
		t.Errorf("15 min: %q", got)
	}
	if got := names(tr.Tick(now.Add(30 * time.Minute))); got != "urgent_alarm" {
		t.Errorf("30 min: %q", got)
	}
}

// A snooze silences that alarm (and lower levels of its group) for every
// client, and tells them with a clear.
func TestTrackerSnooze(t *testing.T) {
	var tr alarm.Tracker
	tr.Update(fresh(now, 50), now)
	if got := names(tr.Ack(alarm.Urgent, "default", 30*time.Minute, now)); got != "clear_alarm" {
		t.Errorf("ack: %q", got)
	}
	m := func(n int) time.Time { return now.Add(time.Duration(n) * time.Minute) }
	if got := names(tr.Update(fresh(m(10), 49), m(10))); got != "" {
		t.Errorf("snoozed urgent: %q", got)
	}
	if got := names(tr.Update(fresh(m(11), 60), m(11))); got != "" {
		t.Errorf("a warning is covered by the urgent snooze: %q", got)
	}
	if got := names(tr.Update(fresh(m(31), 49), m(31))); got != "urgent_alarm" {
		t.Errorf("after the snooze: %q", got)
	}
	// A warning snooze does not silence an urgent alarm.
	var tr2 alarm.Tracker
	tr2.Update(fresh(now, 60), now)
	tr2.Ack(alarm.Warn, "default", time.Hour, now)
	if got := names(tr2.Update(fresh(m(1), 50), m(1))); got != "urgent_alarm" {
		t.Errorf("warning snoozed, urgent: %q", got)
	}
	// Nonsense lengths and levels are ignored.
	for _, bad := range []struct {
		level int
		d     time.Duration
	}{{alarm.Urgent, 0}, {alarm.Urgent, 25 * time.Hour}, {5, time.Hour}} {
		if got := tr2.Ack(bad.level, "default", bad.d, now); got != nil {
			t.Errorf("ack %+v: %+v", bad, got)
		}
	}
}

func TestTrackerActive(t *testing.T) {
	var tr alarm.Tracker
	if got := tr.Active(now); len(got) != 0 {
		t.Errorf("nothing yet: %+v", got)
	}
	tr.Update(input(at(0, 60, "")), now)
	if got := names(tr.Active(now.Add(time.Minute))); got != "alarm" {
		t.Errorf("active: %q", got)
	}
	tr.Ack(alarm.Warn, "default", time.Hour, now)
	if got := tr.Active(now.Add(2 * time.Minute)); len(got) != 0 {
		t.Errorf("snoozed: %+v", got)
	}
}

func TestLoopFigures(t *testing.T) {
	doc := []byte(`{"date":` + itoa(now.Add(-5*time.Minute).UnixMilli()) + `,"openaps":{"iob":{"iob":1.5},"suggested":{"COB":12}}}`)
	iob, cob := alarm.LoopFigures(doc, now)
	if iob == nil || *iob != 1.5 || cob == nil || *cob != 12 {
		t.Errorf("fresh: %v %v", iob, cob)
	}
	old := []byte(`{"date":` + itoa(now.Add(-16*time.Minute).UnixMilli()) + `,"openaps":{"iob":{"iob":1.5}}}`)
	if iob, cob := alarm.LoopFigures(old, now); iob != nil || cob != nil {
		t.Errorf("16 min old: %v %v", iob, cob)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestAnnouncementOf(t *testing.T) {
	n, ok := alarm.AnnouncementOf([]byte(`{"eventType":"Announcement","notes":"Pump site changed"}`))
	if !ok || n.Level != alarm.Announcement || !n.IsAnnouncement || n.Message != "Pump site changed" || n.Group != "Announcement" {
		t.Errorf("announcement: %+v %v", n, ok)
	}
	if _, ok := alarm.AnnouncementOf([]byte(`{"eventType":"Note","notes":"x"}`)); ok {
		t.Error("a note is not an announcement")
	}
}
