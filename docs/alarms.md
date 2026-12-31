# Alarms

A plain explanation (2026-12-30), from the Nightscout 15.0.9 source (`lib/api3/alarmSocket.js`,
`lib/api3/doc/alarmsockets.md`, `lib/notifications.js`, `lib/settings.js`, `lib/plugins/`)
and AAPS 4.0.2 (`plugins/sync/.../nsclientV3/ws/SocketNsConnection.kt`, `NsFrameHandler.kt`).
Built on 2026-12-30 (branch `feature/alarms`); the decisions are in `docs/design.md`, "Alarms".

## How Nightscout does it

### The alarm socket

A client connects to the Socket.IO namespace `/alarm` (next to `/storage`) and emits
`subscribe` with `{accessToken}`. Any token that may read (`api:*:read`) is enough. The
server then sends:

| Event | When |
|---|---|
| `alarm` | a warning: high, low, old data … |
| `urgent_alarm` | urgent: very low, no data for 30 minutes … |
| `clear_alarm` | the condition is over, or someone snoozed it |
| `announcement` | someone entered an "Announcement" treatment |

Each event is a small JSON object: `level`, `title`, `message`, `group`, `plugin`, `key`
(and `isAnnouncement` for announcements). A client snoozes with
`emit('ack', level, group, silenceTimeInMilliseconds)`: the server stays quiet about that
level and group for that long, **for every client**, and tells the others with
`clear_alarm`.

### The alarm engine

On every new piece of data, Nightscout's plugins look at the latest state and ask for a
notification (`requestNotify`); `lib/notifications.js` decides what to send:

- **On by default:** glucose above or below the limits (`simplealarms` when the limits are
  set, else the prediction `ar2`), no data for 15 minutes (warning) or 30 minutes (urgent)
  (`timeago`), uploader battery (`upbat`).
- **Only when enabled:** loop not running (`loop`, `openaps`), pump reservoir or battery
  (`pump`), ages of site, sensor, insulin and pump battery (`cannulaage`, `sensorage`,
  `insulinage`, `batteryage`), and a few more.
- The same alarm repeats at most once per snooze time (30 minutes by default). When the
  condition ends, the alarm is cleared by itself (an automatic ack and a `clear_alarm`).
- The "no data" alarm cannot wait for new data, which is exactly what is missing: Nightscout
  checks on a timer.

## What AAPS does with them (4.0.2)

- It opens `/alarm` only when the phone's switch "notifications from Nightscout alarms"
  (or "… announcements") is on.
- It shows `alarm` and `urgent_alarm` as notifications with snooze buttons; a snooze is sent
  back to the server as `ack`. A snooze is kept per level, so snoozing a warning does not
  silence an urgent alarm.
- `clear_alarm`, or a new reading less than 5 minutes old, removes the notification.
- Announcements already work with sucrose: AAPS also makes them from the Announcement
  treatments it gets through the normal sync.

**Who gains:** mainly a parent's AAPS follower phone, which would get a low or no-data alarm
even when the child's phone has stopped sending. The master phone raises its own alarms
locally. xDrip+ as a follower has its own alarms and does not use `/alarm`.

## The follower phone's own alarms (AAPSClient, 4.0.2)

- **Missed readings:** AAPSClient checks this itself every few minutes, with no server help
  (`LocalAlertUtilsImpl.checkStaleBGAlert`, run by `PeriodicMaintenance`). It sounds when
  its newest reading is older than a threshold (30 minutes by default). **Off by default**:
  Alerts → "missed BG readings". It covers the master phone dying or stopping uploads.
- **Pump unreachable:** master only (`config.APS`).
- **High and low glucose:** none of its own; it shows only the server's `alarm` and
  `urgent_alarm`. With sucrose today a follower phone gets **no high or low alarm**.
- Not checked: whether AAPS Automation (which can alarm on a glucose level) runs on the
  client build.

So for sucrose the **glucose alarms** are the valuable part, and they can be checked when a
reading arrives, with no timer. The "no data" alarm matters less, as the follower can raise
it itself; how it is checked (point 4 below) is then a smaller question.

## What sucrose does

Built on 2026-12-30 (`feature/alarms`, then `feature/alarms-2`). The decisions are in
`docs/design.md`, "Alarms"; this is the summary.

1. **The `/alarm` namespace** (`internal/push/alarms.go`): `subscribe` with any token
   that may read, the four events, and `ack`. A snooze silences that alarm for every
   client, is kept in memory (a restart forgets it, as in Nightscout) and writes one
   line to the Admin log.
2. **The alarm engine**, `internal/alarm` (no HTTP, no SQL): it checks the newest data,
   sends an alarm again at most every 5 minutes while it lasts, and a `clear_alarm` when
   it ends or gets better.
3. **The alarms**, each with its own switch on the Admin page, all on by default:
   - glucose, from the Admin ranges: very low → urgent, low → warning, high → warning,
     very high → urgent;
   - no data: 15 minutes → warning, 30 → urgent;
   - no loop run: 30 minutes → warning, 60 → urgent;
   - reservoir: below 10 U → warning, below 5 U → urgent;
   - pump and phone battery: below 30 % → warning, below 20 % → urgent (the phone's not
     while it charges).
4. **"No data" without a new goroutine:** it is checked on each socket ping (every
   25 s), so it runs while a phone is connected, which is when an alarm can reach it.
5. **The texts** are built on the server in the server's unit. AAPS shows only the
   title, so the title carries the value: "Urgent LOW 52 mg/dL".
6. **The web page** shows the alarms in force as a banner on the Timeline (no sound).
7. **Not built:** site, sensor and insulin age (AAPS shows them), a predicted-glucose
   alarm, snoozing from the web page. Never: Pushover, IFTTT and the like (outgoing
   calls, hard constraint 7).
