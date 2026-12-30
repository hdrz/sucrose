package push

// The /alarm namespace (docs/design.md, "Alarms"), as Nightscout's
// lib/api3/alarmSocket.js: a client emits "subscribe" with its accessToken and
// then gets "alarm", "urgent_alarm", "clear_alarm" and "announcement" events;
// it snoozes with "ack" (level, group, milliseconds).

import (
	"encoding/json"
	"time"

	"sucrose/internal/alarm"
)

// alarmEvent handles an event a client sent on /alarm.
func (h *Hub) alarmEvent(s *session, p sioPacket) {
	var args []json.RawMessage
	if json.Unmarshal([]byte(p.data), &args) != nil || len(args) == 0 {
		return
	}
	var name string
	json.Unmarshal(args[0], &name)
	switch name {
	case "subscribe":
		var message json.RawMessage
		if len(args) > 1 {
			message = args[1]
		}
		answer := h.subscribeAlarms(s, message)
		h.mu.Lock()
		defer h.mu.Unlock()
		if p.ackID != "" {
			b, _ := json.Marshal([]any{answer})
			h.sendLocked(s, "43/alarm,"+p.ackID+string(b))
		}
		if answer["success"] == true { // an alarm in force reaches a new subscriber at once
			for _, e := range h.cfg.Alarms.Active(h.cfg.Now()) {
				h.sendLocked(s, alarmPacket(e))
			}
		}

	case "ack": // ["ack", level, group, silenceTimeInMilliseconds]
		var level int
		var group string
		var ms float64
		if len(args) < 4 || json.Unmarshal(args[1], &level) != nil || json.Unmarshal(args[2], &group) != nil || json.Unmarshal(args[3], &ms) != nil {
			return
		}
		h.mu.Lock()
		subject, ok := s.alarmSubject, s.alarmSub
		h.mu.Unlock()
		if !ok {
			return // only a subscriber may snooze
		}
		d := time.Duration(ms) * time.Millisecond
		events := h.cfg.Alarms.Ack(level, group, d, h.cfg.Now())
		if events == nil {
			return
		}
		if h.cfg.Snoozed != nil {
			h.cfg.Snoozed(subject, level, group, d)
		}
		h.sendAlarms(events)
	}
}

// subscribeAlarms checks the token of a subscribe on /alarm. The alarms carry
// glucose values, so the token must be able to read entries.
func (h *Hub) subscribeAlarms(s *session, message json.RawMessage) map[string]any {
	var m struct {
		AccessToken string `json:"accessToken"`
	}
	json.Unmarshal(message, &m)
	sub, hash, fail := h.checkToken(s, m.AccessToken)
	if fail != "" {
		return map[string]any{"success": false, "message": fail}
	}
	if !h.permitted(sub, "entries") {
		return map[string]any{"success": false, "message": msgUnauthorized}
	}
	h.mu.Lock()
	s.alarmSub, s.alarmToken, s.alarmSubject, s.subscribed = true, hash, sub.Name, true
	h.mu.Unlock()
	return map[string]any{"success": true, "message": "Subscribed for alarms"}
}

// publishAlarms follows a published change: an Announcement treatment is
// sent as an announcement, and a reading or device status updates the alarms.
func (h *Hub) publishAlarms(event, collection string, doc []byte) {
	if h.cfg.Alarms == nil {
		return
	}
	if collection == "treatments" && event == "create" {
		if n, ok := alarm.AnnouncementOf(doc); ok {
			h.sendAlarms([]alarm.Event{{Name: "announcement", Notice: n}})
		}
	}
	if collection == "entries" || collection == "devicestatus" {
		h.RefreshAlarms()
	}
}

// RefreshAlarms loads the alarms' data again and sends what changed. main
// calls it once at the start; a failed load changes nothing.
func (h *Hub) RefreshAlarms() {
	if h.cfg.Alarms == nil || h.cfg.AlarmInput == nil {
		return
	}
	in, err := h.cfg.AlarmInput()
	if err != nil {
		return
	}
	h.sendAlarms(h.cfg.Alarms.Update(in, h.cfg.Now()))
}

// sendAlarms sends events to every /alarm subscriber whose token may still
// read (checked without the lock, as Publish does); others are closed.
func (h *Hub) sendAlarms(events []alarm.Event) {
	if len(events) == 0 {
		return
	}
	h.mu.Lock()
	type target struct {
		s                  *session
		tokenHash, subject string
	}
	var targets []target
	for _, s := range h.sessions {
		if s.alarm && s.alarmSub {
			targets = append(targets, target{s, s.alarmToken, s.alarmSubject})
		}
	}
	h.mu.Unlock()
	valid := map[string]bool{}
	for _, t := range targets {
		key := t.tokenHash + " " + t.subject
		if _, done := valid[key]; !done {
			valid[key] = h.mayRead(t.tokenHash, t.subject, "entries")
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, t := range targets {
		if !valid[t.tokenHash+" "+t.subject] {
			h.closeLocked(t.s)
			continue
		}
		for _, e := range events {
			h.sendLocked(t.s, alarmPacket(e))
		}
	}
}

// sendAlarmsLocked sends events to every /alarm subscriber, without the token
// check (it runs under the lock, from a ping).
func (h *Hub) sendAlarmsLocked(events []alarm.Event) {
	for _, s := range h.sessions {
		if s.alarm && s.alarmSub {
			for _, e := range events {
				h.sendLocked(s, alarmPacket(e))
			}
		}
	}
}

// alarmPacket is the Engine.IO packet of an event: 42/alarm,["name",{…}].
func alarmPacket(e alarm.Event) string {
	b, _ := json.Marshal([]any{e.Name, e.Notice})
	return "42/alarm," + string(b)
}
