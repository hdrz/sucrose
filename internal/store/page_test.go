package store_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"sucrose/internal/store"
)

func TestRangesDefaultThenSetAndAudited(t *testing.T) {
	st, path := openTemp(t)
	r, err := st.Ranges()
	if err != nil || r != store.DefaultRanges || r != (store.Ranges{VeryLow: 54, Low: 70, Target: 100, High: 180, VeryHigh: 250}) {
		t.Fatalf("default: %+v %v", r, err)
	}
	want := store.Ranges{VeryLow: 55, Low: 72, Target: 110, High: 160, VeryHigh: 240}
	if err := st.SetRanges(want, "alice"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Ranges(); got != want {
		t.Errorf("after set: %+v", got)
	}
	st.SetRanges(store.Ranges{VeryLow: 54, Low: 70, Target: 100, High: 170, VeryHigh: 250}, "alice")
	rows := auditRows(t, path)
	if len(rows) != 2 || rows[0].action != "config.ranges" || rows[0].who != "alice" || rows[0].before != "" ||
		!strings.Contains(rows[0].after, `"high":160`) || !strings.Contains(rows[1].before, `"high":160`) {
		t.Errorf("audit: %+v", rows)
	}
}

func TestGlucoseForThePage(t *testing.T) {
	st, _ := openTemp(t)
	seed(t, st, "entries",
		`{"identifier":"a","date":1000,"type":"sgv","sgv":100,"direction":"Flat"}`,
		`{"identifier":"b","date":2000,"type":"sgv","sgv":110.5,"direction":"FortyFiveUp"}`,
		`{"identifier":"m","date":2500,"type":"mbg","mbg":118}`,
		`{"identifier":"c","date":3000,"type":"sgv","sgv":120}`,
		`{"identifier":"d","date":4000,"type":"sgv","sgv":130,"isValid":false}`,
		`{"identifier":"e","date":5000,"type":"sgv","sgv":"140"}`,   // a number as text counts
		`{"identifier":"f","date":6000,"type":"sgv","sgv":"error"}`, // other text does not
	)
	got, err := st.Glucose(1500, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0] != (store.Reading{Date: 2000, SGV: 110.5, Direction: "FortyFiveUp"}) ||
		got[1] != (store.Reading{Date: 3000, SGV: 120}) || got[2] != (store.Reading{Date: 5000, SGV: 140}) {
		t.Errorf("Glucose = %+v", got)
	}
	last, err := st.LatestGlucose(2)
	if err != nil || len(last) != 2 || last[0].Date != 5000 || last[1].Date != 3000 {
		t.Errorf("LatestGlucose = %+v %v", last, err)
	}
}

func TestTreatmentsForThePage(t *testing.T) {
	st, _ := openTemp(t)
	seed(t, st, "treatments",
		`{"identifier":"meal","date":1000,"eventType":"Meal Bolus","carbs":45,"insulin":4.5,"type":"NORMAL"}`,
		`{"identifier":"smb","date":2000,"eventType":"Correction Bolus","insulin":0.25,"type":"SMB","isSMB":true}`,
		`{"identifier":"carbs","date":3000,"eventType":"Carb Correction","carbs":10}`,
		`{"identifier":"note","date":3500,"eventType":"Note","notes":"hi"}`,
		`{"identifier":"temp","date":3600,"eventType":"Temp Basal","rate":0.8,"duration":30}`,
		`{"identifier":"gone","date":3700,"eventType":"Correction Bolus","insulin":1,"isValid":false}`,
		`{"identifier":"late","date":9000,"eventType":"Correction Bolus","insulin":1}`,
	)
	got, err := st.Treatments(0, 5000)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.Treatment{
		{Date: 1000, EventType: "Meal Bolus", Carbs: 45, Insulin: 4.5},
		{Date: 2000, EventType: "Correction Bolus", Insulin: 0.25, SMB: true},
		{Date: 3000, EventType: "Carb Correction", Carbs: 10},
	}
	if len(got) != len(want) {
		t.Fatalf("Treatments = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Treatments[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestLatestDeviceStatus(t *testing.T) {
	st, _ := openTemp(t)
	if doc, err := st.LatestDeviceStatus(); err != nil || doc != nil {
		t.Fatalf("none: %s %v", doc, err)
	}
	seed(t, st, "devicestatus",
		`{"identifier":"d1","date":1000,"pump":{"reservoir":100}}`,
		`{"identifier":"d2","date":3000,"pump":{"reservoir":99.5}}`,
		`{"identifier":"d3","date":5000,"isValid":false}`,
	)
	doc, err := st.LatestDeviceStatus()
	if err != nil || !strings.Contains(string(doc), `"d2"`) || !strings.Contains(string(doc), `99.5`) {
		t.Errorf("latest: %s %v", doc, err)
	}
}

func TestRangesTarget(t *testing.T) {
	st, path := openTemp(t)
	if r, _ := st.Ranges(); r.Target != 100 {
		t.Errorf("default target %d, want 100", r.Target)
	}
	// A setting saved before the target existed reads with 100.
	rawDB(t, path).Exec(`INSERT INTO config (name, value) VALUES ('ranges', '{"veryLow":55,"low":72,"high":160,"veryHigh":240}')`)
	if r, _ := st.Ranges(); r != (store.Ranges{VeryLow: 55, Low: 72, Target: 100, High: 160, VeryHigh: 240}) {
		t.Errorf("old setting: %+v", r)
	}
	st.SetRanges(store.Ranges{VeryLow: 54, Low: 70, Target: 110, High: 180, VeryHigh: 250}, "alice")
	if r, _ := st.Ranges(); r.Target != 110 {
		t.Errorf("after set: %+v", r)
	}
}

func TestAuditLog(t *testing.T) {
	st, _ := openTemp(t)
	st.SetUser("alice", "hash", "cli")
	st.CreateDoc("treatments", newDoc(t, `{"identifier":"t1","date":1,"carbs":45}`), "phone", allow)
	st.PatchDoc("treatments", "t1", newDoc(t, `{"carbs":50}`), "phone", allow)
	st.SetRanges(store.DefaultRanges, "alice")
	st.DeleteDoc("treatments", "t1", "phone", false, allow)

	all, more, err := st.AuditLog(0, 10, "")
	if err != nil || more || len(all) != 4 {
		t.Fatalf("all: %d more %v %v", len(all), more, err)
	}
	if all[0].Action != "doc.delete" || all[3].Action != "user.add" || all[0].ID <= all[1].ID {
		t.Errorf("not newest first: %+v", all)
	}
	if !strings.Contains(string(all[1].After), `"veryLow":54`) || all[1].Before != nil || all[1].Who != "alice" {
		t.Errorf("config entry: %+v", all[1])
	}
	if !strings.Contains(string(all[2].Before), `"carbs":45`) || !strings.Contains(string(all[2].After), `"carbs":50`) {
		t.Errorf("patch entry: %+v", all[2])
	}

	data, _, _ := st.AuditLog(0, 10, "data")
	admin, _, _ := st.AuditLog(0, 10, "admin")
	if len(data) != 2 || data[0].Action != "doc.delete" || len(admin) != 2 || admin[1].Action != "user.add" {
		t.Errorf("data %d admin %d", len(data), len(admin))
	}

	page, more, _ := st.AuditLog(0, 2, "")
	older, more2, _ := st.AuditLog(page[1].ID, 2, "")
	if len(page) != 2 || !more || len(older) != 2 || more2 || older[0].ID >= page[1].ID {
		t.Errorf("paging: %+v more %v / %+v more %v", page, more, older, more2)
	}
}

func TestProfileDocuments(t *testing.T) {
	st, _ := openTemp(t)
	if p, err := st.LatestProfile(); p != nil || err != nil {
		t.Errorf("none: %s %v", p, err)
	}
	seed(t, st, "profile", `{"identifier":"p1","date":1000,"defaultProfile":"A"}`, `{"identifier":"p2","date":2000,"defaultProfile":"B"}`)
	seed(t, st, "treatments",
		`{"identifier":"s1","date":1000,"eventType":"Profile Switch","profile":"A"}`,
		`{"identifier":"s2","date":3000,"eventType":"Profile Switch","profile":"B"}`,
		`{"identifier":"n","date":2000,"eventType":"Note"}`)
	if p, _ := st.LatestProfile(); !strings.Contains(string(p), `"B"`) {
		t.Errorf("latest profile %s", p)
	}
	sw, err := st.ProfileSwitches()
	if err != nil || len(sw) != 2 || !strings.Contains(string(sw[0]), `"s2"`) {
		t.Errorf("switches %s %v", sw, err)
	}
}

func TestDataQuarters(t *testing.T) {
	st, _ := openTemp(t)
	const q = 900_000 // a quarter hour in ms
	base := int64(1798000000000) / q * q
	seed(t, st, "entries", `{"identifier":"e1","date":`+strconv.FormatInt(base+60_000, 10)+`,"type":"sgv","sgv":100}`,
		`{"identifier":"e2","date":`+strconv.FormatInt(base+120_000, 10)+`,"type":"sgv","sgv":101}`) // the same quarter
	seed(t, st, "treatments", `{"identifier":"t1","date":`+strconv.FormatInt(base+5*q, 10)+`,"eventType":"Note"}`,
		`{"identifier":"t2","date":`+strconv.FormatInt(base+9*q, 10)+`,"eventType":"Note"}`)
	seed(t, st, "devicestatus", `{"identifier":"d1","date":`+strconv.FormatInt(base+2*q+1, 10)+`}`)
	seed(t, st, "profile", `{"identifier":"p1","date":`+strconv.FormatInt(base+20*q, 10)+`}`) // not data of a day
	st.DeleteDoc("treatments", "t2", "phone", false, allow)                                   // deleted: gone

	got, err := st.DataQuarters()
	if err != nil {
		t.Fatal(err)
	}
	want := []int64{base, base + 2*q, base + 5*q}
	if len(got) != len(want) {
		t.Fatalf("quarters %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("quarters %v, want %v", got, want)
		}
	}
}

func TestForecastSettingsDefaultThenSetAndAudited(t *testing.T) {
	st, path := openTemp(t)
	f, err := st.ForecastSettings()
	want := store.ForecastSettings{
		IOB: store.Curve{On: true, Color: "#1e88e5"}, COB: store.Curve{On: true, Color: "#fb8c00"},
		UAM: store.Curve{On: false, Color: "#c9bd60"}, ZT: store.Curve{On: false, Color: "#00d2d2"},
	}
	if err != nil || f != want || f != store.DefaultForecast {
		t.Fatalf("default: %+v %v", f, err)
	}
	set := store.ForecastSettings{
		IOB: store.Curve{On: false, Color: "#112233"}, COB: store.Curve{On: true, Color: "#fb8c00"},
		UAM: store.Curve{On: true, Color: "#c9bd60"}, ZT: store.Curve{On: false, Color: "#00d2d2"},
	}
	if err := st.SetForecastSettings(set, "alice"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.ForecastSettings(); got != set {
		t.Errorf("after set: %+v", got)
	}
	rows := auditRows(t, path)
	if len(rows) != 1 || rows[0].action != "config.forecast" || rows[0].who != "alice" || rows[0].before != "" ||
		!strings.Contains(rows[0].after, `"uam":{"on":true,"color":"#c9bd60"}`) {
		t.Errorf("audit: %+v", rows)
	}
	// The ranges are a separate setting.
	if r, _ := st.Ranges(); r != store.DefaultRanges {
		t.Errorf("ranges changed: %+v", r)
	}
}

// The glucose unit is a server setting (it also writes the alarm texts):
// mg/dL until set, audited as config.units.
func TestUnitsDefaultThenSetAndAudited(t *testing.T) {
	st, path := openTemp(t)
	if u, err := st.Units(); err != nil || u != "mgdl" {
		t.Fatalf("default: %q %v", u, err)
	}
	if err := st.SetUnits("mmol", "alice"); err != nil {
		t.Fatal(err)
	}
	if u, _ := st.Units(); u != "mmol" {
		t.Errorf("after set: %q", u)
	}
	rows := auditRows(t, path)
	if len(rows) != 1 || rows[0].action != "config.units" || rows[0].who != "alice" || rows[0].after != `"mmol"` {
		t.Errorf("audit: %+v", rows)
	}
}

// Which alarms the server sends: all on until set (as Nightscout), audited as
// config.alarms.
func TestAlarmSettingsDefaultThenSetAndAudited(t *testing.T) {
	st, path := openTemp(t)
	a, err := st.AlarmSettings()
	all := store.AlarmSettings{UrgentLow: true, Low: true, High: true, UrgentHigh: true, StaleWarn: true, StaleUrgent: true,
		Loop: true, Reservoir: true, PumpBattery: true, PhoneBattery: true}
	if err != nil || a != all || a != store.DefaultAlarms {
		t.Fatalf("default: %+v %v", a, err)
	}
	set := all
	set.High = false
	if err := st.SetAlarmSettings(set, "alice"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.AlarmSettings(); got != set {
		t.Errorf("after set: %+v", got)
	}
	// A setting saved before an alarm existed keeps that alarm on.
	if err := st.SetAlarmSettings(store.AlarmSettings{}, "alice"); err != nil {
		t.Fatal(err)
	}
	rawDB(t, path).Exec(`UPDATE config SET value = '{"urgentLow":false}' WHERE name = 'alarms'`)
	if got, _ := st.AlarmSettings(); got.UrgentLow || !got.Loop || !got.Low {
		t.Errorf("an older setting: %+v", got)
	}
	rows := auditRows(t, path)
	if len(rows) != 2 || rows[0].action != "config.alarms" || rows[0].who != "alice" || !strings.Contains(rows[0].after, `"high":false`) {
		t.Errorf("audit: %+v", rows)
	}
}

// A snooze from a phone writes one Admin log line: who, which alarm, how long.
func TestLogSnooze(t *testing.T) {
	st, path := openTemp(t)
	if err := st.LogSnooze("parent", 2, "default", 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	rows := auditRows(t, path)
	if len(rows) != 1 || rows[0].action != "alarm.snooze" || rows[0].who != "parent" ||
		rows[0].after != `{"group":"default","level":2,"minutes":30}` {
		t.Errorf("audit: %+v", rows)
	}
}

// BasalEvents gives the temp basals, extended boluses and running-mode events
// of a time span, and those up to a day before it (one may still be running).
func TestBasalEvents(t *testing.T) {
	st, _ := openTemp(t)
	const day = 86400000
	seed(t, st, "treatments",
		`{"identifier":"old","date":1000,"eventType":"Temp Basal","absolute":1,"duration":30}`,
		`{"identifier":"before","date":`+strconv.Itoa(2*day-3600000)+`,"eventType":"Temp Basal","absolute":1,"duration":120}`,
		`{"identifier":"temp","date":`+strconv.Itoa(2*day+1000)+`,"eventType":"Temp Basal","absolute":2,"duration":30}`,
		`{"identifier":"combo","date":`+strconv.Itoa(2*day+2000)+`,"eventType":"Combo Bolus","enteredinsulin":2,"duration":60}`,
		`{"identifier":"off","date":`+strconv.Itoa(2*day+3000)+`,"eventType":"OpenAPS Offline","mode":"DISCONNECTED_PUMP","duration":30}`,
		`{"identifier":"meal","date":`+strconv.Itoa(2*day+4000)+`,"eventType":"Meal Bolus","insulin":3}`,
		`{"identifier":"gone","date":`+strconv.Itoa(2*day+5000)+`,"eventType":"Temp Basal","absolute":3,"duration":30,"isValid":false}`,
		`{"identifier":"later","date":`+strconv.Itoa(4*day)+`,"eventType":"Temp Basal","absolute":1,"duration":30}`,
	)
	docs, err := st.BasalEvents(2*day, 3*day)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, d := range docs {
		ids = append(ids, strings.SplitN(strings.SplitN(string(d), `"identifier":"`, 2)[1], `"`, 2)[0])
	}
	if got := strings.Join(ids, " "); got != "before temp combo off" {
		t.Errorf("events: %s", got)
	}
}
