package store_test

// The demo database generator, run by ./make-demo.sh. It is a test only so it
// can use the store's own helpers; "go test ./..." skips it, since DEMO_DB is
// not set.
//
// It writes a year of made-up AAPS data ending now, straight into the docs
// table in one transaction (no API, no audit rows): glucose every 5 minutes,
// meals and boluses, a temp basal every 30 minutes, corrections, 7 days of
// device status, pod and sensor changes, two profiles (luli and buli, with
// luli running at 120 %) and a few foods. The same seed gives the same shapes.

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"testing"
	"time"

	"sucrose/internal/nsdoc"
	"sucrose/internal/store"
)

// TestMakeDemo fills the new database named by DEMO_DB.
func TestMakeDemo(t *testing.T) {
	path := os.Getenv("DEMO_DB")
	if path == "" {
		t.Skip()
	}
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	db := rawDB(t, path)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	ins, err := tx.Prepare(`INSERT INTO docs (collection, identifier, date, created_at, srv_created,
		srv_modified, is_valid, type, event_type, doc) VALUES (?,?,?,?,?,?,1,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	put := func(col string, d map[string]any) {
		nsdoc.NormalizeDate(d, time.Local)
		nsdoc.ResolveIdentifier(d)
		ms := d["date"].(int64)
		srv := ms + 3000 + int64(counts[col]%1000) // uploaded a few seconds later; unique
		d["srvCreated"], d["srvModified"], d["subject"] = srv, srv, "phone"
		b, _ := json.Marshal(d)
		var typ, ev any
		if s, ok := d["type"].(string); ok {
			typ = s
		}
		if s, ok := d["eventType"].(string); ok {
			ev = s
		}
		if _, err := ins.Exec(col, d["identifier"], ms, d["created_at"], srv, srv, typ, ev, string(b)); err != nil {
			t.Fatal(err)
		}
		counts[col]++
	}

	rng := rand.New(rand.NewSource(42))
	const step = 5 * 60 * 1000
	end := time.Now().UnixMilli() / step * step
	start := end - 365*86400000
	device := "AndroidAPS-DexcomG6"
	pumpID := int64(4100000)

	// Meals: breakfast, lunch, dinner at varying times; each raises glucose.
	type meal struct {
		at    int64
		carbs float64
	}
	var meals []meal
	for day := start - start%86400000; day < end; day += 86400000 {
		for _, h := range []float64{7.5, 12.5, 19} {
			at := day + int64((h+rng.Float64()*1.5-0.75)*3600000)/step*step + 60000
			if at > start && at < end {
				meals = append(meals, meal{at, float64(20 + rng.Intn(9)*5)})
			}
		}
	}
	for _, m := range meals {
		insulin := math.Round(m.carbs/10*100) / 100
		pumpID++
		put("treatments", map[string]any{"date": m.at, "app": "AAPS", "device": device,
			"eventType": "Meal Bolus", "carbs": m.carbs, "insulin": insulin, "isSMB": false,
			"type": "NORMAL", "pumpId": pumpID, "pumpType": "OMNIPOD_DASH", "pumpSerial": "4241"})
	}

	// Glucose every 5 min: daily rhythm, meal bumps, slow drift and noise.
	sgv, prev := 110.0, 110.0
	mi := 0
	drift := 0.0
	var lastHigh int64
	for ms := start; ms <= end; ms += step {
		for mi < len(meals) && meals[mi].at+4*3600000 < ms {
			mi++
		}
		target := 105 + 15*math.Sin(float64(ms%86400000)/86400000*2*math.Pi-1.2)
		for j := mi; j < len(meals) && meals[j].at <= ms; j++ {
			h := float64(ms-meals[j].at) / 3600000
			target += meals[j].carbs * 2.2 * h * math.Exp(1-h*1.3) * 1.3
		}
		drift += rng.NormFloat64()*1.5 - drift*0.02
		sgv += (target+drift*4-sgv)*0.25 + rng.NormFloat64()*2
		sgv = math.Max(40, math.Min(400, sgv))
		v := math.Round(sgv)
		delta := v - prev
		dir := "Flat"
		switch {
		case delta > 15:
			dir = "DoubleUp"
		case delta > 10:
			dir = "SingleUp"
		case delta > 5:
			dir = "FortyFiveUp"
		case delta < -15:
			dir = "DoubleDown"
		case delta < -10:
			dir = "SingleDown"
		case delta < -5:
			dir = "FortyFiveDown"
		}
		put("entries", map[string]any{"date": ms, "app": "AAPS", "device": device, "type": "sgv",
			"sgv": v, "direction": dir, "noise": 1, "units": "mg/dl", "isValid": true})
		prev = v

		// AAPS reacts: a temp basal every 30 min, a correction when high.
		if (ms/step)%6 == 0 {
			rate := math.Round(math.Max(0, math.Min(3, 0.8+(v-110)/80))*100) / 100
			pumpID++
			put("treatments", map[string]any{"date": ms + 20000, "app": "AAPS", "device": device,
				"eventType": "Temp Basal", "rate": rate, "absolute": rate, "duration": 30, "durationInMilliseconds": 1800000,
				"type": "NORMAL", "isAbsolute": true, "pumpId": pumpID, "pumpType": "OMNIPOD_DASH", "pumpSerial": "4241"})
		}
		if v > 200 && ms-lastHigh > 2*3600000 {
			lastHigh = ms
			pumpID++
			put("treatments", map[string]any{"date": ms + 40000, "app": "AAPS", "device": device,
				"eventType": "Correction Bolus", "insulin": math.Round((v-120)/50*10) / 10,
				"isSMB": true, "type": "SMB", "pumpId": pumpID, "pumpType": "OMNIPOD_DASH", "pumpSerial": "4241"})
		}
		// Device status for the last 7 days only (they are big).
		if ms > end-7*86400000 {
			put("devicestatus", map[string]any{"date": ms + 10000, "app": "AAPS", "device": "openaps://samsung SM-G970F",
				"uploaderBattery": 30 + rng.Intn(70), "isCharging": false,
				"openaps": map[string]any{"iob": map[string]any{"iob": math.Round(rng.Float64()*400) / 100, "basaliob": 0.1},
					"suggested": map[string]any{"bg": v, "eventualBG": v - 5, "reason": "demo", "timestamp": time.UnixMilli(ms).UTC().Format(time.RFC3339)}},
				"pump": map[string]any{"battery": map[string]any{"percent": 80}, "reservoir": 120.5, "status": map[string]any{"status": "normal"}}})
		}
	}
	// Site and sensor changes, a note now and then.
	for ms := start + 3600000; ms < end; ms += 3 * 86400000 {
		put("treatments", map[string]any{"date": ms, "app": "AAPS", "device": device, "eventType": "Site Change", "notes": "pod change"})
	}
	for ms := start + 7200000; ms < end; ms += 10 * 86400000 {
		put("treatments", map[string]any{"date": ms, "app": "AAPS", "device": device, "eventType": "Sensor Change"})
	}

	// Two stored profiles, luli and buli; buli was switched on 10 days ago, luli
	// 2 days ago at 120% (so luli runs now), each switch carrying its profile as AAPS does.
	sched := func(pairs ...any) []any { // "HH:MM", value, …
		var out []any
		for k := 0; k < len(pairs); k += 2 {
			hm := pairs[k].(string)
			h, m := int(hm[0]-'0')*10+int(hm[1]-'0'), int(hm[3]-'0')*10+int(hm[4]-'0')
			out = append(out, map[string]any{"time": hm, "timeAsSeconds": h*3600 + m*60, "value": pairs[k+1]})
		}
		return out
	}
	profiles := map[string]any{
		"luli": map[string]any{"dia": 5, "timezone": "UTC", "units": "mg/dl",
			"basal":      sched("00:00", 0.7, "06:00", 0.9, "12:00", 0.8, "18:00", 0.85),
			"carbratio":  sched("00:00", 10, "11:00", 12, "17:00", 10),
			"sens":       sched("00:00", 50, "06:00", 45),
			"target_low": sched("00:00", 100), "target_high": sched("00:00", 110)},
		"buli": map[string]any{"dia": 5, "timezone": "UTC", "units": "mg/dl",
			"basal":      sched("00:00", 0.8, "06:00", 1.05, "12:00", 0.9, "18:00", 1.0),
			"carbratio":  sched("00:00", 9, "11:00", 11, "17:00", 9),
			"sens":       sched("00:00", 45, "06:00", 40),
			"target_low": sched("00:00", 110), "target_high": sched("00:00", 120)},
	}
	put("profile", map[string]any{"date": start, "app": "AAPS", "defaultProfile": "luli", "startDate": time.UnixMilli(start).UTC().Format("2006-01-02T15:04:05.000Z"),
		"units": "mg/dl", "store": profiles})
	// luli runs at 120%: AAPS then names the switch "luli (120%)".
	for _, sw := range []struct {
		name    string
		daysAgo int64
		pct     int
	}{{"buli", 10, 100}, {"luli", 2, 120}} {
		pj, _ := json.Marshal(profiles[sw.name])
		label := sw.name
		if sw.pct != 100 {
			label = fmt.Sprintf("%s (%d%%)", sw.name, sw.pct)
		}
		put("treatments", map[string]any{"date": end - sw.daysAgo*86400000 + 7*3600000, "app": "AAPS", "device": device,
			"eventType": "Profile Switch", "profile": label, "originalProfileName": sw.name, "percentage": sw.pct,
			"timeshift": 0, "duration": 0, "profileJson": string(pj)})
	}
	for i, f := range []struct {
		name  string
		carbs float64
	}{{"apple", 15}, {"slice of bread", 12}, {"pasta portion", 60}} {
		put("food", map[string]any{"date": start + int64(i)*1000, "app": "AAPS", "type": "food", "name": f.name,
			"category": "demo", "carbs": f.carbs, "portion": 1, "unit": "pcs"})
	}

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	fmt.Println("demo:", counts)
}
