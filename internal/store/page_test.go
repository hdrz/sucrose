package store_test

import (
	"strings"
	"testing"

	"sucrose/internal/store"
)

func TestRangesDefaultThenSetAndAudited(t *testing.T) {
	st, path := openTemp(t)
	r, err := st.Ranges()
	if err != nil || r != store.DefaultRanges || r != (store.Ranges{VeryLow: 54, Low: 70, High: 180, VeryHigh: 250}) {
		t.Fatalf("default: %+v %v", r, err)
	}
	want := store.Ranges{VeryLow: 55, Low: 72, High: 160, VeryHigh: 240}
	if err := st.SetRanges(want, "alice"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Ranges(); got != want {
		t.Errorf("after set: %+v", got)
	}
	st.SetRanges(store.Ranges{VeryLow: 54, Low: 70, High: 170, VeryHigh: 250}, "alice")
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
