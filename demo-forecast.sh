#!/bin/sh
# demo-forecast.sh: upload one AAPS-like device status with forecast curves,
# timed now, so the Timeline has a forecast to draw (only one from the last 15
# minutes is drawn). Run it after "source ./starter.sh", which sets B and JWT_UP:
#     ./demo-forecast.sh
#
# The curves start at the newest reading and follow simple made-up shapes, four
# hours long like AAPS's: IOB drifts down, COB rises after a meal and comes back,
# UAM rises a little and levels off, ZT dips and then climbs (no basal).

set -e
: "${B:?run source ./starter.sh first}" "${JWT_UP:?run source ./starter.sh first}"

bg=$(curl -sf -H "Authorization: Bearer $JWT_UP" "$B/entries?sort\$desc=date&limit=1&fields=sgv" | jq '.result[0].sgv // 120 | round')

# One value every 5 minutes for 4 hours (48), as whole mg/dL between 39 and 400.
curve() { # $1: an awk expression of bg and i (the step, 0 to 47)
    awk -v bg="$bg" "BEGIN { printf \"[\"; for (i = 0; i < 48; i++) { v = $1; v = v < 39 ? 39 : v > 400 ? 400 : v; printf \"%s%d\", (i ? \",\" : \"\"), v + 0.5 } printf \"]\" }"
}
iob=$(curve "bg - 35 * (1 - exp(-i / 18))")
cob=$(curve "bg + 45 * sin(i / 47 * 3.1416) - 10 * i / 47")
uam=$(curve "bg + 18 * (1 - exp(-i / 8))")
zt=$(curve "bg - 15 * sin(i / 30 * 3.1416) * (i < 30) + 30 * (i >= 30) * (i - 30) / 17")

now_ms=$(date +%s%3N)
now_iso=$(date -u +%Y-%m-%dT%H:%M:%S.000Z)
curl -sf -X POST -H "Authorization: Bearer $JWT_UP" -H "Content-Type: application/json" "$B/devicestatus" -d @- <<EOF | jq -c .
{"app": "AAPS", "date": $now_ms, "device": "openaps://demo-forecast", "uploaderBattery": 76,
 "pump": {"reservoir": 98.5, "battery": {"percent": 70}, "status": {"status": "normal"}},
 "openaps": {"iob": {"iob": 1.84, "basaliob": 0.3},
   "suggested": {"timestamp": "$now_iso", "bg": $bg, "COB": 24, "reason": "demo forecast",
     "predBGs": {"IOB": $iob, "COB": $cob, "UAM": $uam, "ZT": $zt}}}}
EOF
echo "Forecast uploaded from $bg mg/dL; it is drawn for the next 15 minutes."
