# Alarms: what supporting them would mean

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
it itself; point 4 below is then a smaller question.

## What it would mean for sucrose

1. **The `/alarm` namespace** in the push hub (`internal/push`): `subscribe`, the four
   events, and `ack` with a shared snooze. Small: the Socket.IO server already exists for
   `/storage`.
2. **An alarm engine**: a new package without HTTP or SQL (like `internal/stats`). It decides
   the level of each condition from the latest data and remembers the last emit and the
   snooze of each alarm.
3. **Which alarms first** (suggested): glucose, using the four limits of the Admin page
   (very low → urgent, low → warning, high → warning, very high → urgent), and no data
   (15 and 30 minutes). Loop, pump and age alarms later, from the device status.
4. **The hard part, the "no data" alarm:** hard constraint 3 in `AGENTS.md` allows no other
   background goroutines. So either
   - (a) the maintainer approves one timer goroutine that checks once a minute (simple
     and reliable), or
   - (b) the check runs on each socket ping (every 25 s): no new goroutine, and it runs
     only while a client is connected, which is when an alarm can be delivered anyway.
5. **Admin page settings:** which alarms are on, and the snooze time.
6. **The web page** could show the alarms too, but a browser tab cannot wake a sleeping
   phone; the phones stay the real alarm.
7. **Not possible:** Pushover, IFTTT and the like, as they are outgoing calls (hard
   constraint 7).
8. **Permissions:** the `follower` role could get "acknowledge alarms"
   (`notifications:*:ack`), as AAPS's own client role (`aaps-client`) has; see
   `docs/client-control.md`.

Open questions for the PR: 4 (a) or (b), which alarms first, and the Admin settings.
