package push

// The Socket.IO layer: namespace connects and the "subscribe" event, inside
// Engine.IO message packets. Socket.IO packet: a type digit, then optionally
// "/namespace,", then optionally an ack id (digits), then JSON.
//   0 CONNECT, 1 DISCONNECT, 2 EVENT, 3 ACK, 4 CONNECT_ERROR

import (
	"encoding/json"
	"errors"
	"log"
	"strings"

	"sucrose/internal/auth"
	"sucrose/internal/guard"
	"sucrose/internal/store"
)

// collections are the six collections a socket may subscribe to.
var collections = []string{"devicestatus", "entries", "food", "profile", "settings", "treatments"}

// Nightscout's answers to subscribe (lib/api3/const.json).
const (
	msgBadToken     = "Missing or bad accessToken"
	msgUnauthorized = "Unauthorized to receive any collection"
)

// sioPacket is a parsed Socket.IO packet.
type sioPacket struct {
	typ   byte
	nsp   string // "/" when none is given
	ackID string // "" when none
	data  string // the JSON part
}

func parseSIO(s string) (sioPacket, bool) {
	if s == "" {
		return sioPacket{}, false
	}
	p := sioPacket{typ: s[0], nsp: "/"}
	rest := s[1:]
	if strings.HasPrefix(rest, "/") {
		nsp, after, found := strings.Cut(rest, ",")
		p.nsp, rest = nsp, after
		if !found {
			rest = ""
		}
	}
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	p.ackID, p.data = rest[:i], rest[i:]
	return p, true
}

// nspPrefix is what goes between the type digit and the data: "/storage," for
// a namespace, nothing for the main one.
func nspPrefix(nsp string) string {
	if nsp == "/" {
		return ""
	}
	return nsp + ","
}

// handleMessage handles one Socket.IO packet from s. It is called without the
// lock held, because subscribe reads the database.
func (h *Hub) handleMessage(s *session, msg string) {
	p, ok := parseSIO(msg)
	if !ok {
		return
	}
	switch p.typ {
	case '0': // CONNECT
		h.mu.Lock()
		defer h.mu.Unlock()
		if p.nsp == "/" || p.nsp == "/storage" || (p.nsp == "/alarm" && h.cfg.Alarms != nil) {
			s.storage = s.storage || p.nsp == "/storage"
			s.alarm = s.alarm || p.nsp == "/alarm"
			b, _ := json.Marshal(map[string]string{"sid": newID()})
			h.sendLocked(s, "40"+nspPrefix(p.nsp)+string(b))
		} else {
			b, _ := json.Marshal(map[string]string{"message": "Invalid namespace"})
			h.sendLocked(s, "44"+nspPrefix(p.nsp)+string(b))
		}

	case '1': // DISCONNECT
		h.mu.Lock()
		switch p.nsp {
		case "/storage":
			s.storage = false
			s.cols = map[string]bool{}
		case "/alarm":
			s.alarm, s.alarmSub = false, false
		}
		h.mu.Unlock()

	case '2': // EVENT: ["name", args...]
		if p.nsp == "/alarm" {
			h.mu.Lock()
			on := s.alarm
			h.mu.Unlock()
			if on {
				h.alarmEvent(s, p)
			}
			return
		}
		var args []json.RawMessage
		if p.nsp != "/storage" || json.Unmarshal([]byte(p.data), &args) != nil || len(args) == 0 {
			return
		}
		var name string
		if json.Unmarshal(args[0], &name) != nil || name != "subscribe" {
			return // other events are not used
		}
		var message json.RawMessage
		if len(args) > 1 {
			message = args[1]
		}
		answer := h.subscribe(s, message)
		if p.ackID != "" {
			b, _ := json.Marshal([]any{answer})
			h.mu.Lock()
			h.sendLocked(s, "43/storage,"+p.ackID+string(b))
			h.mu.Unlock()
		}
	}
}

// subscribe handles {"accessToken": …, "collections": [...]} as Nightscout's
// storage socket does, and returns the answer for the acknowledgement.
func (h *Hub) subscribe(s *session, message json.RawMessage) map[string]any {
	var m struct {
		AccessToken string          `json:"accessToken"`
		Collections json.RawMessage `json:"collections"`
	}
	json.Unmarshal(message, &m) // a broken message leaves m empty: bad token
	sub, hash, fail := h.checkToken(s, m.AccessToken)
	if fail != "" {
		return map[string]any{"success": false, "message": fail}
	}
	perms, _ := auth.RolePermissions(sub.Role)

	wanted := collections // not a list: all of them
	var asked []string
	if json.Unmarshal(m.Collections, &asked) == nil && m.Collections != nil && string(m.Collections) != "null" {
		wanted = asked
	}
	subscribed := []string{}
	h.mu.Lock()
	defer h.mu.Unlock()
	if s.tokenHash != hash {
		// Another token: what an earlier one was granted does not carry over.
		s.cols = map[string]bool{}
		s.tokenHash, s.subject = "", ""
	}
	for _, col := range wanted {
		if !known(col) {
			continue // such as AAPS's "foods"
		}
		if auth.Permitted(perms, readPermission(col)) {
			s.cols[col] = true
			subscribed = append(subscribed, col)
		}
	}
	if len(subscribed) == 0 {
		return map[string]any{"success": false, "message": msgUnauthorized}
	}
	s.tokenHash, s.subject, s.subscribed = hash, sub.Name, true
	return map[string]any{"success": true, "collections": subscribed}
}

// checkToken looks up the subject of an access token sent in a subscribe, and
// returns it with the token's hash, or the answer's message when it fails. A
// wrong token counts against the address and the token's subject, as on the API.
func (h *Hub) checkToken(s *session, token string) (store.Subject, string, string) {
	if token == "" {
		return store.Subject{}, "", msgBadToken
	}
	key := guard.APIKey(s.client, token)
	if ok, wait := h.cfg.Guard.Begin(key); !ok {
		return store.Subject{}, "", guard.TooManyText(wait)
	}
	hash := auth.TokenHash(token)
	sub, err := h.cfg.Subject(hash)
	if errors.Is(err, store.ErrNotFound) {
		wait := h.cfg.Guard.Fail(key)
		log.Printf("auth: failed socket subscribe from %s: bad access token (next try in %s)", s.client, wait)
		return store.Subject{}, "", msgBadToken
	}
	h.cfg.Guard.Done(key)
	if err != nil {
		return store.Subject{}, "", msgBadToken
	}
	return sub, hash, ""
}

// permitted tells whether sub's role may receive collection.
func (h *Hub) permitted(sub store.Subject, collection string) bool {
	perms, _ := auth.RolePermissions(sub.Role)
	return auth.Permitted(perms, readPermission(collection))
}

// readPermission is what receiving a collection needs; settings may hold
// secrets, so it needs admin (as Nightscout).
func readPermission(col string) string {
	if col == "settings" {
		return "api:settings:admin"
	}
	return "api:" + col + ":read"
}

func known(col string) bool {
	for _, c := range collections {
		if c == col {
			return true
		}
	}
	return false
}
