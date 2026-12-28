// Package profile builds the Admin page's profile answer from the AAPS
// documents sucrose stores: the newest profile set, and the Profile Switch
// treatments (docs/design.md, "Admin page"). No HTTP, no SQL.
//
// AAPS rules, as the page design read them from AAPS's source:
//   - A switch copies the profile it starts into its own profileJson; that is
//     what runs, before percentage and time shift (sent as active.values).
//   - profile may be a decorated name ("Default (110%,2h)"); originalProfileName
//     is the plain one.
//   - timeshift is in milliseconds (sent in hours, positive = later).
//   - The length: originalDuration (ms) first, then durationInMilliseconds (ms),
//     then duration (minutes); 0 means until the next switch.
//   - A timed switch that is still running wins; otherwise the newest switch
//     without an end applies.
//   - Deleted switches (isValid false) are left out.
package profile

import (
	"bytes"
	"encoding/json"
	"time"
)

// Switch is one profile switch as the page wants it.
type Switch struct {
	T          float64 `json:"t"` // Unix seconds
	Profile    string  `json:"profile"`
	Percentage float64 `json:"percentage"`
	Timeshift  float64 `json:"timeshift"` // hours, positive = later
	Duration   float64 `json:"duration"`  // minutes, 0 = until the next switch
}

// Active is the switch in force now, with what it runs.
type Active struct {
	Profile    string          `json:"profile"`
	Percentage float64         `json:"percentage"`
	Timeshift  float64         `json:"timeshift"`
	Since      float64         `json:"since"` // Unix seconds
	Duration   float64         `json:"duration"`
	Values     json.RawMessage `json:"values,omitempty"` // the profile it carried (profileJson), before percentage and shift
	ICfg       json.RawMessage `json:"iCfg,omitempty"`   // its insulin (newer AAPS)
}

// Answer is GET /profile.
type Answer struct {
	StartDate      string          `json:"startDate,omitempty"`
	DefaultProfile string          `json:"defaultProfile,omitempty"`
	Profiles       json.RawMessage `json:"profiles"` // the stored profiles as AAPS sent them; null when none
	Active         *Active         `json:"active"`
	Switches       []Switch        `json:"switches"` // the last 30 days, newest first, plus the last one without an end before them
}

const recent = 30 * 24 * time.Hour

// switchDoc is the part of a Profile Switch treatment that is read.
type switchDoc struct {
	Date                   float64         `json:"date"`
	Profile                string          `json:"profile"`
	OriginalProfileName    string          `json:"originalProfileName"`
	Percentage             *float64        `json:"percentage"`
	Timeshift              float64         `json:"timeshift"`
	Duration               *float64        `json:"duration"`
	DurationInMilliseconds *float64        `json:"durationInMilliseconds"`
	OriginalDuration       *float64        `json:"originalDuration"`
	ProfileJSON            string          `json:"profileJson"`
	ICfg                   json.RawMessage `json:"icfg"`
	IsValid                *bool           `json:"isValid"`
}

func (d switchDoc) minutes() float64 {
	switch {
	case d.OriginalDuration != nil:
		return *d.OriginalDuration / 60000
	case d.DurationInMilliseconds != nil:
		return *d.DurationInMilliseconds / 60000
	case d.Duration != nil:
		return *d.Duration
	}
	return 0
}

// Build makes the answer from the newest profile document (nil when there is
// none) and the Profile Switch documents, newest first, at time now.
func Build(profileDoc []byte, switchDocs [][]byte, now time.Time) Answer {
	var a Answer
	a.Switches = []Switch{} // [], not null, when there are none
	if profileDoc != nil {
		var p struct {
			StartDate      string          `json:"startDate"`
			DefaultProfile string          `json:"defaultProfile"`
			Store          json.RawMessage `json:"store"`
		}
		if json.Unmarshal(profileDoc, &p) == nil {
			a.StartDate, a.DefaultProfile, a.Profiles = p.StartDate, p.DefaultProfile, p.Store
		}
	}

	nowSec := float64(now.Unix())
	cutoff := float64(now.Add(-recent).Unix())
	var docs []switchDoc
	for _, raw := range switchDocs {
		var d switchDoc
		if json.Unmarshal(raw, &d) != nil || (d.IsValid != nil && !*d.IsValid) {
			continue
		}
		docs = append(docs, d)
	}
	toSwitch := func(d switchDoc) Switch {
		s := Switch{T: d.Date / 1000, Profile: d.OriginalProfileName, Percentage: 100,
			Timeshift: d.Timeshift / 3600000, Duration: d.minutes()}
		if s.Profile == "" {
			s.Profile = d.Profile
		}
		if d.Percentage != nil {
			s.Percentage = *d.Percentage
		}
		return s
	}
	for _, d := range docs {
		s := toSwitch(d)
		if s.T >= cutoff {
			a.Switches = append(a.Switches, s)
		} else if s.Duration <= 0 { // the one in force when the 30 days began
			a.Switches = append(a.Switches, s)
			break
		}
	}

	// The switch in force now: a timed one still running, else the newest without an end.
	pick := -1
	for i, d := range docs {
		if s := toSwitch(d); s.Duration > 0 && s.T <= nowSec && s.T+s.Duration*60 > nowSec {
			pick = i
			break
		}
	}
	if pick < 0 {
		for i, d := range docs {
			if s := toSwitch(d); s.Duration <= 0 && s.T <= nowSec {
				pick = i
				break
			}
		}
	}
	if pick >= 0 {
		d := docs[pick]
		s := toSwitch(d)
		act := &Active{Profile: s.Profile, Percentage: s.Percentage, Timeshift: s.Timeshift, Since: s.T, Duration: s.Duration}
		if v := []byte(d.ProfileJSON); json.Valid(v) && len(bytes.TrimSpace(v)) > 0 && v[0] == '{' {
			act.Values = v
		}
		if len(d.ICfg) > 0 && string(d.ICfg) != "null" {
			act.ICfg = d.ICfg
		}
		a.Active = act
	}
	return a
}
