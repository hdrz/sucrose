package app

// The forecast curves of the latest loop run, for the Timeline (docs/design.md,
// "Forecast").

import (
	"encoding/json"
	"time"
)

// forecastMaxAge: an older forecast is not shown; the loop has stopped and its
// prediction no longer describes now.
const forecastMaxAge = 15 * time.Minute

// forecast is what /status sends: the curves in mg/dL, one value every 5
// minutes from At (Unix seconds). A curve AAPS did not send is left out.
type forecast struct {
	At  float64   `json:"at"`
	IOB []float64 `json:"iob,omitempty"`
	COB []float64 `json:"cob,omitempty"`
	UAM []float64 `json:"uam,omitempty"`
	ZT  []float64 `json:"zt,omitempty"`
}

// forecastOf reads the curves out of an AAPS device status: predBGs of the
// newer of openaps.suggested and openaps.enacted, as Nightscout does. nil when
// there are none, or when they are older than forecastMaxAge at now.
func forecastOf(doc []byte, now time.Time) *forecast {
	var m map[string]any
	if json.Unmarshal(doc, &m) != nil {
		return nil
	}
	var best map[string]any
	var bestAt time.Time
	for _, part := range []string{"suggested", "enacted"} {
		result, _ := lookup(m, "openaps", part).(map[string]any)
		stamp, _ := result["timestamp"].(string)
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if _, hasCurves := result["predBGs"].(map[string]any); err != nil || !hasCurves {
			continue
		}
		if best == nil || at.After(bestAt) {
			best, bestAt = result, at
		}
	}
	if best == nil || now.Sub(bestAt) > forecastMaxAge {
		return nil
	}
	pred := best["predBGs"].(map[string]any) // checked above
	f := &forecast{At: seconds(bestAt.UnixMilli()), IOB: curve(pred["IOB"]), COB: curve(pred["COB"]),
		UAM: curve(pred["UAM"]), ZT: curve(pred["ZT"])}
	if f.IOB == nil && f.COB == nil && f.UAM == nil && f.ZT == nil {
		return nil
	}
	return f
}

// curve is one predBGs list; nil when it is missing or holds something that
// is not a number.
func curve(v any) []float64 {
	list, _ := v.([]any)
	var out []float64
	for _, x := range list {
		f, ok := x.(float64)
		if !ok {
			return nil
		}
		out = append(out, f)
	}
	return out
}
