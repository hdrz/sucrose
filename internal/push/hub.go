// Package push is sucrose's Socket.IO v4 server (Engine.IO protocol 4) for the
// /storage namespace: AAPS subscribes to collections and gets every change as
// it is committed (docs/design.md, "Push"). With Config.Alarms it also serves
// /alarm: the alarms of internal/alarm, and their snoozes (alarms.go).
//
// Engine.IO carries packets over two transports: HTTP long-polling (the client
// keeps a GET open and the server answers it when there is something to send;
// the client POSTs its own packets) and a websocket. AAPS starts with polling
// and upgrades to a websocket. Socket.IO packets ride inside Engine.IO
// "message" packets.
//
// Goroutines: none of its own for polling (each waiting GET is an ordinary
// request); a websocket has one reader (the request's own goroutine) and one
// writer. All session state is guarded by Hub.mu.
package push

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"sucrose/internal/alarm"
	"sucrose/internal/auth"
	"sucrose/internal/guard"
	"sucrose/internal/store"
)

// Config is what the hub needs from the outside world.
type Config struct {
	// Subject returns the subject whose access token has this SHA-256 hex, or an
	// error (store.ErrNotFound) when there is none.
	Subject func(tokenHash string) (store.Subject, error)

	// Timings and limits; zero means the default.
	PingInterval     time.Duration // default 25 s
	PingTimeout      time.Duration // default 20 s
	SubscribeTimeout time.Duration // default 30 s: a socket must subscribe by then
	MaxSessions      int           // default 20

	// Now returns the current time; nil means time.Now.
	Now func() time.Time

	// Guard delays an address after wrong tokens in subscribe; nil for none.
	Guard *guard.Throttle

	// Alarms, when set, serves the /alarm namespace; nil refuses it.
	Alarms *alarm.Tracker
	// AlarmInput loads what the alarms look at; it is called after a reading
	// or device status is published, and by RefreshAlarms.
	AlarmInput func() (alarm.Input, error)
	// Snoozed is told of every snooze, for the Admin log; nil for none.
	Snoozed func(subject string, level int, group string, d time.Duration)
}

const (
	maxPayload = 1_000_000 // bytes per message, announced in the handshake
	maxQueue   = 1000      // packets waiting for one client; more and it is dropped
)

// Hub holds the sessions and sends changes to the subscribed ones.
type Hub struct {
	cfg Config

	mu       sync.Mutex // guards everything below and every session's fields
	sessions map[string]*session
	closed   bool

	// publishMu lets one Publish run at a time, so two changes reach every
	// follower in the order their requests published them.
	publishMu sync.Mutex

	// websockets counts the running websocket handlers; Wait waits for them.
	// (A WaitGroup is a counter that can be waited on until it is zero.)
	websockets sync.WaitGroup
}

// New returns a hub.
func New(cfg Config) *Hub {
	if cfg.PingInterval == 0 {
		cfg.PingInterval = 25 * time.Second
	}
	if cfg.PingTimeout == 0 {
		cfg.PingTimeout = 20 * time.Second
	}
	if cfg.SubscribeTimeout == 0 {
		cfg.SubscribeTimeout = 30 * time.Second
	}
	if cfg.MaxSessions == 0 {
		cfg.MaxSessions = 20
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Hub{cfg: cfg, sessions: map[string]*session{}}
}

// transport is how a session's packets travel.
type transport int

const (
	overPolling   transport = iota
	overUpgrading           // a websocket is being probed; polling still answers until "upgrade"
	overWebsocket
)

// session is one Engine.IO connection. Its fields are guarded by Hub.mu.
type session struct {
	sid       string
	client    string // the address it came from (guard.Client), for the failed-login delay
	transport transport
	created   time.Time
	lastSeen  time.Time // last request of a polling client
	lastPing  time.Time // last ping sent (or the start)
	pingSent  time.Time // a ping waiting for its pong; zero when none
	polling   bool      // a long-poll GET is waiting
	queue     []string  // Engine.IO packets to send
	wake      chan struct{}
	closed    bool

	storage    bool            // connected to the /storage namespace
	cols       map[string]bool // subscribed collections
	subscribed bool            // subscribed once: the subscribe timeout no longer applies
	tokenHash  string          // the subscriber's token, re-checked before each push
	subject    string

	alarm        bool   // connected to the /alarm namespace
	alarmSub     bool   // subscribed there: gets the alarms and may snooze
	alarmToken   string // its token hash, re-checked before alarms are sent
	alarmSubject string
}

// newID returns a random id for a session or socket.
func newID() string {
	b := make([]byte, 15)
	rand.Read(b) // crypto/rand.Read never fails on supported systems
	return base64.RawURLEncoding.EncodeToString(b)
}

// newSessionLocked creates a session, or returns nil when there are too many.
func (h *Hub) newSessionLocked(t transport, client string) *session {
	if h.closed || len(h.sessions) >= h.cfg.MaxSessions {
		return nil
	}
	now := h.cfg.Now()
	s := &session{
		sid: newID(), client: client, transport: t, created: now, lastSeen: now, lastPing: now,
		wake: make(chan struct{}, 1), cols: map[string]bool{},
	}
	h.sessions[s.sid] = s
	return s
}

// wakeLocked tells whoever sends for s (a waiting GET or the websocket writer)
// to look again. The channel has room for one signal; if one is pending
// already, that is enough.
func wakeLocked(s *session) {
	select { // a select with default never blocks
	case s.wake <- struct{}{}:
	default:
	}
}

// sendLocked queues an Engine.IO packet for s. A client that does not read
// its packets is dropped rather than let the queue grow without end.
func (h *Hub) sendLocked(s *session, packet string) {
	if s.closed {
		return
	}
	if len(s.queue) >= maxQueue {
		h.closeLocked(s)
		return
	}
	s.queue = append(s.queue, packet)
	wakeLocked(s)
}

// closeLocked ends s.
func (h *Hub) closeLocked(s *session) {
	if s.closed {
		return
	}
	s.closed = true
	delete(h.sessions, s.sid)
	wakeLocked(s)
}

// checkLocked applies the timers of s at now: it closes s when it did not
// subscribe in time or did not answer a ping, and queues a ping when one is
// due. It returns when it needs to be called again.
func (h *Hub) checkLocked(s *session, now time.Time) time.Time {
	c := h.cfg
	if !s.subscribed && !now.Before(s.created.Add(c.SubscribeTimeout)) {
		h.closeLocked(s)
		return now
	}
	if !s.pingSent.IsZero() && !now.Before(s.pingSent.Add(c.PingTimeout)) {
		h.closeLocked(s)
		return now
	}
	if s.pingSent.IsZero() && !now.Before(s.lastPing.Add(c.PingInterval)) {
		s.pingSent, s.lastPing = now, now
		h.sendLocked(s, "2") // ping
		// The no-data alarm grows with time alone: each ping checks it, so no
		// timer goroutine is needed (the tracker sends nothing twice too soon).
		if c.Alarms != nil {
			h.sendAlarmsLocked(c.Alarms.Tick(now))
		}
	}
	next := s.lastPing.Add(c.PingInterval)
	if !s.pingSent.IsZero() {
		next = s.pingSent.Add(c.PingTimeout)
	}
	if !s.subscribed {
		if sub := s.created.Add(c.SubscribeTimeout); sub.Before(next) {
			next = sub
		}
	}
	return next
}

// sweepLocked closes dead sessions: polling clients that stopped asking, and
// any session whose timers ran out. It runs on every request, so no timer
// goroutine is needed.
func (h *Hub) sweepLocked(now time.Time) {
	for _, s := range h.sessions { // closeLocked deletes from the map; allowed while ranging
		if s.transport != overWebsocket && !s.polling &&
			now.Sub(s.lastSeen) > h.cfg.PingInterval+h.cfg.PingTimeout {
			h.closeLocked(s)
			continue
		}
		h.checkLocked(s, now)
	}
}

// Wait waits until every websocket handler has finished (after Close), so the
// database can be closed safely.
func (h *Hub) Wait() {
	h.websockets.Wait()
}

// Close ends every session and refuses new ones (on shutdown).
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock() // defer: runs when Close returns
	h.closed = true
	for _, s := range h.sessions {
		h.closeLocked(s)
	}
}

// Publish sends a change of collection to the sessions subscribed to it.
// event is "create", "update" or "delete"; doc is the document (create and
// update) or nil, and identifier is used for delete. Before sending, each
// subscriber's token is looked up again: a deleted subject, a replaced token
// or a role that no longer may read the collection closes the session. A
// database error does not: the change is sent, as the token was valid when it
// subscribed.
func (h *Hub) Publish(event, collection string, doc []byte, identifier string) {
	h.publishMu.Lock()
	defer h.publishMu.Unlock()
	h.publishStorage(event, collection, doc, identifier)
	h.publishAlarms(event, collection, doc)
}

func (h *Hub) publishStorage(event, collection string, doc []byte, identifier string) {
	var payload any
	if event == "delete" {
		payload = map[string]string{"colName": collection, "identifier": identifier}
	} else {
		payload = struct {
			ColName string          `json:"colName"`
			Doc     json.RawMessage `json:"doc"` // the stored JSON, sent as it is
		}{collection, doc}
	}
	b, err := json.Marshal([]any{event, payload})
	if err != nil {
		return
	}
	packet := "42/storage," + string(b) // Engine.IO message (4) holding a Socket.IO event (2)

	h.mu.Lock()
	type target struct {
		s                  *session
		tokenHash, subject string
	}
	var targets []target
	for _, s := range h.sessions {
		if s.storage && s.cols[collection] {
			targets = append(targets, target{s, s.tokenHash, s.subject})
		}
	}
	h.mu.Unlock()

	// The check reads the database, so it runs without holding the lock, once
	// per token however many sessions share it.
	valid := map[string]bool{} // tokenHash+subject → may still read collection
	for _, t := range targets {
		key := t.tokenHash + " " + t.subject
		if _, done := valid[key]; !done {
			valid[key] = h.mayRead(t.tokenHash, t.subject, collection)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, t := range targets {
		if valid[t.tokenHash+" "+t.subject] {
			h.sendLocked(t.s, packet)
		} else {
			h.closeLocked(t.s)
		}
	}
}

// mayRead tells whether the token still belongs to subject and its role may
// read collection. Only a missing subject or another answer counts as no; a
// database error counts as yes (the token was checked at subscribe).
func (h *Hub) mayRead(tokenHash, subject, collection string) bool {
	sub, err := h.cfg.Subject(tokenHash)
	if errors.Is(err, store.ErrNotFound) {
		return false
	}
	if err != nil {
		return true
	}
	perms, _ := auth.RolePermissions(sub.Role)
	return sub.Name == subject && auth.Permitted(perms, readPermission(collection))
}
