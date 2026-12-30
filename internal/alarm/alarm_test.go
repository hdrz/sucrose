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
	in.Status = &alarm.Status{Date: now.Add(-2 * time.Minute), IOB: &iob, COB: &cob}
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

func TestStatusOf(t *testing.T) {
	doc := []byte(`{"date":` + itoa(now.Add(-5*time.Minute).UnixMilli()) + `,"uploaderBattery":25,"isCharging":true,
		"pump":{"reservoir":8.5,"battery":{"percent":40}},
		"openaps":{"iob":{"iob":1.5},"suggested":{"COB":12,"timestamp":"2026-12-30T11:50:00Z"},"enacted":{"timestamp":"2026-12-30T11:40:00.000Z"}}}`)
	st := alarm.StatusOf(doc)
	if st == nil || !st.Date.Equal(now.Add(-5*time.Minute)) || *st.IOB != 1.5 || *st.COB != 12 || *st.Reservoir != 8.5 ||
		*st.PumpBattery != 40 || *st.PhoneBattery != 25 || !st.Charging {
		t.Fatalf("status: %+v", st)
	}
	// The last loop run is the newer of suggested and enacted.
	if st.Loop == nil || !st.Loop.Equal(time.Date(2026, 12, 30, 11, 50, 0, 0, time.UTC)) {
		t.Errorf("loop: %v", st.Loop)
	}
	if alarm.StatusOf([]byte(`not json`)) != nil || alarm.StatusOf([]byte(`{"openaps":{}}`)) != nil {
		t.Error("a document without a date is no status")
	}
}

// IOB and COB from a device status older than 15 minutes stay out of the text.
func TestOldStatusLeavesIOBOut(t *testing.T) {
	iob := 1.5
	in := input(at(1, 52, ""))
	in.Status = &alarm.Status{Date: now.Add(-16 * time.Minute), IOB: &iob}
	if n := only(t, alarm.Check(in, now)); strings.Contains(n.Message, "IOB") {
		t.Errorf("message: %q", n.Message)
	}
}

func f(v float64) *float64 { return &v }

// withStatus is an input with a reading in range now and the device status st.
func withStatus(st alarm.Status) alarm.Input {
	in := input(at(1, 120, ""))
	in.Status = &st
	return in
}

// The loop: a warning after 30 minutes without a loop run, urgent after 60.
func TestLoopAlarm(t *testing.T) {
	loop := func(ago time.Duration) alarm.Status {
		l := now.Add(-ago)
		return alarm.Status{Date: now.Add(-time.Minute), Loop: &l}
	}
	if got := alarm.Check(withStatus(loop(29*time.Minute)), now); len(got) != 0 {
		t.Errorf("29 min: %+v", got)
	}
	n := only(t, alarm.Check(withStatus(loop(35*time.Minute)), now))
	if n.Level != alarm.Warn || n.Group != "Loop" || n.Title != "Warning: loop not running for 35 min" {
		t.Errorf("35 min: %+v", n)
	}
	if n := only(t, alarm.Check(withStatus(loop(65*time.Minute)), now)); n.Level != alarm.Urgent || n.Title != "Urgent: loop not running for 1 h 5 min" {
		t.Errorf("65 min: %+v", n)
	}
	in := withStatus(loop(65 * time.Minute))
	in.Settings.Loop = false
	if got := alarm.Check(in, now); len(got) != 0 {
		t.Errorf("switched off: %+v", got)
	}
	// No loop run known (no device status, or one without): nothing to say.
	if got := alarm.Check(withStatus(alarm.Status{Date: now}), now); len(got) != 0 {
		t.Errorf("no loop known: %+v", got)
	}
}

// Reservoir and batteries, from a device status at most 15 minutes old.
func TestPumpAndPhoneAlarms(t *testing.T) {
	cases := []struct {
		st    alarm.Status
		group string
		level int
		title string
	}{
		{alarm.Status{Reservoir: f(9.5)}, "Reservoir", alarm.Warn, "Warning: reservoir 9.5 U"},
		{alarm.Status{Reservoir: f(4)}, "Reservoir", alarm.Urgent, "Urgent: reservoir 4 U"},
		{alarm.Status{Reservoir: f(10)}, "", 0, ""},
		{alarm.Status{PumpBattery: f(29)}, "Pump battery", alarm.Warn, "Warning: pump battery 29%"},
		{alarm.Status{PumpBattery: f(19)}, "Pump battery", alarm.Urgent, "Urgent: pump battery 19%"},
		{alarm.Status{PhoneBattery: f(25)}, "Phone battery", alarm.Warn, "Warning: phone battery 25%"},
		{alarm.Status{PhoneBattery: f(15)}, "Phone battery", alarm.Urgent, "Urgent: phone battery 15%"},
		{alarm.Status{PhoneBattery: f(15), Charging: true}, "", 0, ""}, // charging: no alarm
	}
	for _, c := range cases {
		c.st.Date = now.Add(-time.Minute)
		got := alarm.Check(withStatus(c.st), now)
		if c.level == 0 {
			if len(got) != 0 {
				t.Errorf("%+v: %+v", c.st, got)
			}
			continue
		}
		n := only(t, got)
		if n.Group != c.group || n.Level != c.level || n.Title != c.title {
			t.Errorf("%+v: %+v", c.st, n)
		}
	}
	// A device status older than 15 minutes says nothing about the pump now.
	if got := alarm.Check(withStatus(alarm.Status{Date: now.Add(-16 * time.Minute), Reservoir: f(2)}), now); len(got) != 0 {
		t.Errorf("old status: %+v", got)
	}
	in := withStatus(alarm.Status{Date: now, Reservoir: f(2), PumpBattery: f(5), PhoneBattery: f(5)})
	in.Settings.Reservoir, in.Settings.PumpBattery, in.Settings.PhoneBattery = false, false, false
	if got := alarm.Check(in, now); len(got) != 0 {
		t.Errorf("switched off: %+v", got)
	}
}

// Each alarm has its own group: a low reservoir does not replace a low glucose.
func TestTrackerKeepsGroupsApart(t *testing.T) {
	var tr alarm.Tracker
	in := input(at(0, 60, ""))
	in.Status = &alarm.Status{Date: now, Reservoir: f(4)}
	if got := names(tr.Update(in, now)); got != "alarm urgent_alarm" {
		t.Errorf("both: %q", got)
	}
	in.Status = &alarm.Status{Date: now, Reservoir: f(50)}
	if got := names(tr.Update(in, now.Add(time.Minute))); got != "clear_alarm" {
		t.Errorf("reservoir filled: %q", got)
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
