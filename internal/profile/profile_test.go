package profile_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"sucrose/internal/profile"
)

var now = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

// at is a switch's date, h hours before now, in epoch ms.
func at(h float64) int64 { return now.Add(-time.Duration(h * float64(time.Hour))).UnixMilli() }

func sw(h float64, fields string) []byte {
	return []byte(`{"eventType":"Profile Switch","date":` + itoa(at(h)) + `,` + fields + `}`)
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

const store = `{"Default":{"dia":5,"units":"mg/dl","timezone":"Europe/Berlin","basal":[{"time":"00:00","value":0.8}]},
	"Weekend":{"units":"mmol","sens":[{"time":"00:00","value":2.8}],"iCfg":{"insulinEndTime":18000000}}}`

const profileDoc = `{"date":1798000000000,"startDate":"2026-12-21T07:00:00.000Z","defaultProfile":"Default","store":` + store + `}`

func TestStoredProfilesPassThrough(t *testing.T) {
	a := profile.Build([]byte(profileDoc), nil, now)
	if a.StartDate != "2026-12-21T07:00:00.000Z" || a.DefaultProfile != "Default" || a.Active != nil || len(a.Switches) != 0 {
		t.Errorf("answer %+v", a)
	}
	var p map[string]map[string]any
	json.Unmarshal(a.Profiles, &p)
	if p["Weekend"]["units"] != "mmol" || p["Default"]["timezone"] != "Europe/Berlin" || p["Weekend"]["iCfg"] == nil {
		t.Errorf("profiles changed: %s", a.Profiles)
	}
	if e := profile.Build(nil, nil, now); e.Profiles != nil || e.Active != nil {
		t.Errorf("no profile: %+v", e)
	}
}

func TestSwitchesAsAAPSReadsThem(t *testing.T) {
	docs := [][]byte{ // newest first
		sw(2, `"profile":"Default (110%,2h)","originalProfileName":"Default","percentage":110,"timeshift":7200000,"duration":0,"profileJson":"{\"dia\":5,\"basal\":[{\"time\":\"00:00\",\"value\":0.9}]}","icfg":{"insulinEndTime":18000000}`),
		sw(10, `"profile":"Weekend","percentage":100,"timeshift":0,"duration":120,"originalDuration":3600000`), // originalDuration wins: 60 min
		sw(20, `"profile":"Default","percentage":100,"timeshift":0,"duration":0,"isValid":false`),              // deleted: left out
		sw(30, `"profile":"Default","percentage":90,"durationInMilliseconds":1800000`),                         // 30 min
		sw(24*40, `"profile":"Old","percentage":100,"duration":0`),                                             // before the 30 days, no end: kept
		sw(24*45, `"profile":"Older","percentage":100,"duration":0`),                                           // older still: left out
	}
	a := profile.Build([]byte(profileDoc), docs, now)
	got := []string{}
	for _, s := range a.Switches {
		got = append(got, s.Profile)
	}
	if strings.Join(got, " ") != "Default Weekend Default Old" {
		t.Fatalf("switches %v", got)
	}
	first := a.Switches[0]
	if first.T != float64(at(2))/1000 || first.Percentage != 110 || first.Timeshift != 2 || first.Duration != 0 {
		t.Errorf("first %+v", first)
	}
	if a.Switches[1].Duration != 60 || a.Switches[2].Duration != 30 || a.Switches[2].Percentage != 90 {
		t.Errorf("durations %+v %+v", a.Switches[1], a.Switches[2])
	}
	if a.Active == nil || a.Active.Profile != "Default" || a.Active.Percentage != 110 || a.Active.Timeshift != 2 ||
		a.Active.Since != first.T || !strings.Contains(string(a.Active.Values), `"value":0.9`) ||
		!strings.Contains(string(a.Active.ICfg), "insulinEndTime") {
		t.Errorf("active %+v", a.Active)
	}
}

func TestARunningTimedSwitchWins(t *testing.T) {
	docs := [][]byte{
		sw(1, `"profile":"Default","percentage":100,"duration":0`),
		sw(2, `"profile":"Sport","percentage":70,"duration":180`), // 2 h ago for 3 h: still running
	}
	if a := profile.Build(nil, docs, now); a.Active == nil || a.Active.Profile != "Sport" || a.Active.Duration != 180 {
		t.Errorf("active %+v", a.Active)
	}
	docs = [][]byte{
		sw(3, `"profile":"Sport","percentage":70,"duration":60`), // ended 2 h ago
		sw(5, `"profile":"Default","percentage":100,"duration":0`),
	}
	if a := profile.Build(nil, docs, now); a.Active == nil || a.Active.Profile != "Default" {
		t.Errorf("after the timed one ended: %+v", a.Active)
	}
}

func TestOddSwitches(t *testing.T) {
	docs := [][]byte{
		sw(1, `"profile":"Default","profileJson":"not json"`), // no values, no percentage: 100
		[]byte(`not a document`),
	}
	a := profile.Build(nil, docs, now)
	if len(a.Switches) != 1 || a.Active == nil || a.Active.Values != nil || a.Active.Percentage != 100 {
		t.Errorf("%+v %+v", a.Switches, a.Active)
	}
}
