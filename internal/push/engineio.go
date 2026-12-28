package push

// The Engine.IO 4 layer, served at /socket.io/. Packets are a type digit and
// data: 0 open, 1 close, 2 ping, 3 pong, 4 message, 5 upgrade, 6 noop. Over
// polling several packets travel in one body, separated by the record
// separator \x1e; over a websocket each frame is one packet.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"sucrose/internal/guard"
)

const recordSeparator = "\x1e"

// engineError answers as the Engine.IO server does: 400 with a code.
func engineError(w http.ResponseWriter, status, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"code": code, "message": message})
}

// openPacket is the handshake: the session id, the transports it may upgrade
// to, and the timings.
func (h *Hub) openPacket(s *session, upgrades []string) string {
	b, _ := json.Marshal(map[string]any{
		"sid":          s.sid,
		"upgrades":     upgrades,
		"pingInterval": h.cfg.PingInterval.Milliseconds(),
		"pingTimeout":  h.cfg.PingTimeout.Milliseconds(),
		"maxPayload":   maxPayload,
	})
	return "0" + string(b)
}

// ServeHTTP serves /socket.io/?EIO=4&transport=polling|websocket[&sid=…].
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("EIO") != "4" {
		engineError(w, http.StatusBadRequest, 5, "Unsupported protocol version")
		return
	}
	sid := q.Get("sid")

	h.mu.Lock()
	h.sweepLocked(h.cfg.Now())
	var s *session
	if sid != "" {
		s = h.sessions[sid]
	}
	h.mu.Unlock()
	if sid != "" && s == nil {
		engineError(w, http.StatusBadRequest, 1, "Session ID unknown")
		return
	}

	switch q.Get("transport") {
	case "polling":
		switch {
		case s == nil && r.Method == http.MethodGet:
			h.handshake(w, r)
		case s == nil:
			engineError(w, http.StatusBadRequest, 2, "Bad handshake method")
		case r.Method == http.MethodGet:
			h.poll(w, r, s)
		case r.Method == http.MethodPost:
			h.receive(w, r, s)
		default:
			engineError(w, http.StatusBadRequest, 3, "Bad request")
		}
	case "websocket":
		h.serveWebsocket(w, r, s)
	default:
		engineError(w, http.StatusBadRequest, 0, "Transport unknown")
	}
}

// handshake starts a polling session.
func (h *Hub) handshake(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	s := h.newSessionLocked(overPolling, guard.Client(r))
	h.mu.Unlock()
	if s == nil {
		engineError(w, http.StatusServiceUnavailable, 3, "Too many connections")
		return
	}
	writeText(w, h.openPacket(s, []string{"websocket"}))
}

func writeText(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
	io.WriteString(w, body)
}

// poll answers a long-polling GET: the queued packets at once, or, when there
// are none, the next ones as soon as they come (a ping at the latest).
func (h *Hub) poll(w http.ResponseWriter, r *http.Request, s *session) {
	h.mu.Lock()
	if s.polling || s.transport == overWebsocket {
		h.closeLocked(s) // two GETs at once, or polling after the upgrade: a broken client
		h.mu.Unlock()
		engineError(w, http.StatusBadRequest, 3, "Bad request")
		return
	}
	s.polling = true
	for {
		now := h.cfg.Now()
		s.lastSeen = now
		next := h.checkLocked(s, now)
		if s.transport == overWebsocket {
			// The upgrade finished while this GET waited: the queue belongs to
			// the websocket writer now. A noop ends this GET.
			s.polling = false
			wakeLocked(s) // pass on a signal this GET may have taken
			h.mu.Unlock()
			writeText(w, "6")
			return
		}
		if s.closed {
			s.polling = false
			h.mu.Unlock()
			writeText(w, "1") // close
			return
		}
		if len(s.queue) > 0 {
			packets := s.queue
			s.queue = nil
			s.polling = false
			h.mu.Unlock()
			writeText(w, strings.Join(packets, recordSeparator))
			return
		}
		h.mu.Unlock()

		// Wait for a packet, the next timer, or the client going away.
		timer := time.NewTimer(next.Sub(now))
		select {
		case <-s.wake:
		case <-timer.C:
		case <-r.Context().Done():
			timer.Stop()
			h.mu.Lock()
			s.polling = false
			s.lastSeen = h.cfg.Now()
			h.mu.Unlock()
			return
		}
		timer.Stop()
		h.mu.Lock()
	}
}

// receive handles a polling POST: the client's packets.
func (h *Hub) receive(w http.ResponseWriter, r *http.Request, s *session) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPayload))
	if err != nil {
		h.mu.Lock()
		h.closeLocked(s)
		h.mu.Unlock()
		engineError(w, http.StatusBadRequest, 3, "Bad request")
		return
	}
	h.mu.Lock()
	s.lastSeen = h.cfg.Now()
	h.mu.Unlock()
	for _, packet := range strings.Split(string(body), recordSeparator) {
		h.handlePacket(s, packet)
	}
	writeText(w, "ok")
}

// handlePacket handles one Engine.IO packet from the client.
func (h *Hub) handlePacket(s *session, packet string) {
	if packet == "" {
		return
	}
	switch packet[0] {
	case '3': // pong
		h.mu.Lock()
		s.pingSent = time.Time{}
		h.mu.Unlock()
	case '4': // message: a Socket.IO packet
		h.handleMessage(s, packet[1:])
	case '1': // close
		h.mu.Lock()
		h.closeLocked(s)
		h.mu.Unlock()
	}
}

// serveWebsocket accepts a websocket: a new session (no sid), or the upgrade
// of a polling session.
func (h *Hub) serveWebsocket(w http.ResponseWriter, r *http.Request, s *session) {
	upgrade := s != nil
	if upgrade {
		// Only a polling session may be upgraded, and only once: claim it now,
		// under the lock, so a second websocket with the same sid is refused.
		h.mu.Lock()
		claimed := s.transport == overPolling
		if claimed {
			s.transport = overUpgrading
		}
		h.mu.Unlock()
		if !claimed {
			engineError(w, http.StatusBadRequest, 3, "Bad request")
			return
		}
	}
	h.websockets.Add(1) // Wait (on shutdown) waits for this handler
	defer h.websockets.Done()
	if s == nil {
		h.mu.Lock()
		s = h.newSessionLocked(overWebsocket, guard.Client(r))
		h.mu.Unlock()
		if s == nil {
			engineError(w, http.StatusServiceUnavailable, 3, "Too many connections")
			return
		}
	}
	// Accept checks that a browser's Origin header names this host; AAPS sends none.
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		h.mu.Lock()
		h.closeLocked(s)
		h.mu.Unlock()
		return // Accept has answered already
	}
	conn.SetReadLimit(maxPayload)
	defer conn.CloseNow()
	ctx := r.Context()

	if upgrade {
		if !h.probe(ctx, conn, s) {
			return
		}
	} else if conn.Write(ctx, websocket.MessageText, []byte(h.openPacket(s, []string{}))) != nil {
		h.close(s)
		return
	}

	// One writer goroutine sends the queue; this goroutine reads.
	done := make(chan struct{}) // closed when the writer has finished
	go func() {
		defer close(done)
		h.writeLoop(ctx, conn, s)
	}()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			break
		}
		h.handlePacket(s, string(data))
	}
	h.close(s)
	<-done // wait for the writer before the connection is closed
	conn.Close(websocket.StatusNormalClosure, "")
}

func (h *Hub) close(s *session) {
	h.mu.Lock()
	h.closeLocked(s)
	h.mu.Unlock()
}

// probe runs the upgrade of a polling session: the client sends "2probe",
// the server answers "3probe" and makes the waiting GET return (noop), the
// client sends "5". From then on the websocket carries everything.
func (h *Hub) probe(ctx context.Context, conn *websocket.Conn, s *session) bool {
	read := func() string {
		rctx, cancel := context.WithTimeout(ctx, h.cfg.PingTimeout)
		defer cancel() // defer: cancel when read returns, freeing the timer
		_, data, err := conn.Read(rctx)
		if err != nil {
			return ""
		}
		return string(data)
	}
	if read() != "2probe" || conn.Write(ctx, websocket.MessageText, []byte("3probe")) != nil {
		h.close(s)
		return false
	}
	h.mu.Lock()
	h.sendLocked(s, "6") // noop: the waiting GET returns, the client stops polling
	h.mu.Unlock()
	if read() != "5" {
		h.close(s)
		return false
	}
	h.mu.Lock()
	s.transport = overWebsocket
	// Drop the noop if no GET took it; the rest goes over the websocket.
	kept := s.queue[:0]
	for _, p := range s.queue {
		if p != "6" {
			kept = append(kept, p)
		}
	}
	s.queue = kept
	h.mu.Unlock()
	return true
}

// writeLoop sends the queued packets of s over the websocket, and the pings,
// until s is closed.
func (h *Hub) writeLoop(ctx context.Context, conn *websocket.Conn, s *session) {
	for {
		h.mu.Lock()
		next := h.checkLocked(s, h.cfg.Now())
		packets := s.queue
		s.queue = nil
		closed := s.closed
		h.mu.Unlock()
		if closed {
			conn.CloseNow() // makes the reader's Read return
			return
		}
		for _, p := range packets {
			wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Write(wctx, websocket.MessageText, []byte(p))
			cancel()
			if err != nil {
				h.close(s)
				conn.CloseNow() // makes the reader's Read return
				return
			}
		}
		timer := time.NewTimer(next.Sub(h.cfg.Now()))
		select {
		case <-s.wake:
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return
		}
		timer.Stop()
		h.mu.Lock()
		closed = s.closed
		h.mu.Unlock()
		if closed {
			conn.CloseNow()
			return
		}
	}
}
