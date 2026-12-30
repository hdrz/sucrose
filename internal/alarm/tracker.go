package alarm

import (
	"sync"
	"time"
)

// Repeat is how often an alarm is sent again while it lasts and is not snoozed.
const Repeat = 5 * time.Minute

// maxSnooze is the longest snooze taken; a longer one is refused as a mistake.
const maxSnooze = 24 * time.Hour

// Event is one socket event to send: "alarm", "urgent_alarm", "clear_alarm" or
// "announcement".
type Event struct {
	Name   string
	Notice Notice
}

// Tracker remembers, for every client together, which alarms are in force,
// when each was last sent, and the snoozes. It lives in memory only: a restart
// forgets snoozes, as Nightscout.
//
// Its mutex (a lock that lets one goroutine in at a time) is needed because a
// new reading arrives on a request's goroutine while pings and snoozes arrive
// on the sockets' goroutines. The zero Tracker is ready to use.
type Tracker struct {
	mu       sync.Mutex
	input    Input
	active   map[string]Notice    // group → the alarm in force (sent or snoozed)
	sent     map[string]time.Time // group → when it was last sent
	snoozes  map[snoozeKey]time.Time
	hasInput bool
}

type snoozeKey struct {
	level int
	group string
}

// Update takes new data (after a reading or device status arrived) and returns
// what to send.
func (t *Tracker) Update(in Input, now time.Time) []Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.input, t.hasInput = in, true
	return t.evaluateLocked(now)
}

// Tick checks again with the data it has: the no-data alarm grows with time
// alone. Cheap enough to call on every ping.
func (t *Tracker) Tick(now time.Time) []Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.hasInput {
		return nil
	}
	return t.evaluateLocked(now)
}

// Ack snoozes the alarm of level and group (and lower levels of that group)
// for d, for every client, and returns the clear to send them. A level other
// than warning or urgent, or a length outside 0 to 24 hours, is ignored.
func (t *Tracker) Ack(level int, group string, d time.Duration, now time.Time) []Event {
	if (level != Warn && level != Urgent) || d <= 0 || d > maxSnooze {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.snoozes == nil {
		t.snoozes = map[snoozeKey]time.Time{}
	}
	t.snoozes[snoozeKey{level, group}] = now.Add(d)
	return []Event{clearEvent(group, "Snoozed")}
}

// Snoozed tells whether the alarm of level in group is snoozed at now.
func (t *Tracker) Snoozed(level int, group string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.snoozedLocked(Notice{Level: level, Group: group}, now)
}

// Active returns the alarms in force and not snoozed, for a client that has
// just subscribed.
func (t *Tracker) Active(now time.Time) []Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []Event
	for _, g := range []string{GroupGlucose, GroupStale} {
		if n, ok := t.active[g]; ok && !t.snoozedLocked(n, now) {
			out = append(out, alarmEvent(n))
		}
	}
	return out
}

// evaluateLocked compares the alarms in force now with what was in force, and
// returns the events: a clear for an alarm that ended or got better, an alarm
// that started or changed level, and an alarm repeated after Repeat.
func (t *Tracker) evaluateLocked(now time.Time) []Event {
	if t.active == nil {
		t.active, t.sent = map[string]Notice{}, map[string]time.Time{}
	}
	current := map[string]Notice{}
	for _, n := range Check(t.input, now) {
		current[n.Group] = n
	}
	var out []Event
	for _, g := range []string{GroupGlucose, GroupStale} { // a fixed order, so the events come in one
		prev, had := t.active[g]
		n, has := current[g]
		switch {
		case had && !has:
			delete(t.active, g)
			out = append(out, clearEvent(g, "All clear"))
		case has && t.snoozedLocked(n, now):
			t.active[g] = n // remembered, not sent
		case has:
			if had && prev.Level > n.Level { // better: take the worse one off the phones first
				out = append(out, clearEvent(g, "All clear"))
			}
			if !had || prev.Level != n.Level || now.Sub(t.sent[g]) >= Repeat {
				out = append(out, alarmEvent(n))
				t.sent[g] = now
			}
			t.active[g] = n
		}
	}
	return out
}

// snoozedLocked tells whether a snooze of n's level or higher in its group runs at now.
func (t *Tracker) snoozedLocked(n Notice, now time.Time) bool {
	for k, until := range t.snoozes {
		if k.group == n.Group && k.level >= n.Level && now.Before(until) {
			return true
		}
	}
	return false
}

func alarmEvent(n Notice) Event {
	if n.Level == Urgent {
		return Event{"urgent_alarm", n}
	}
	return Event{"alarm", n}
}

// clearEvent is Nightscout's clear: {clear, title "All Clear", message, group}.
func clearEvent(group, message string) Event {
	return Event{"clear_alarm", Notice{Clear: true, Title: "All Clear", Message: message, Group: group}}
}
