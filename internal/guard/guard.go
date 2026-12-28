// Package guard protects the login: it works out the client's address and
// keeps the delay after failed authentication (docs/design.md, "Hardening").
package guard

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// clientKey is the request-context key for the client address. A private
// type, so no other package can set or read the value by accident.
type clientKey struct{}

// Middleware works out each request's client address (see Client) and sets
// the headers every answer gets. trustForwarded: the requests come through
// Caddy (the Unix socket), so its X-Forwarded-For and X-Forwarded-Proto
// headers tell the truth; on TCP they are ignored.
func Middleware(next http.Handler, trustForwarded bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client := clientOf(r, trustForwarded)
		h := w.Header()
		h.Set("X-Robots-Tag", "noindex, nofollow") // not for search engines
		if trustForwarded && r.Header.Get("X-Forwarded-Proto") == "https" {
			h.Set("Strict-Transport-Security", "max-age=31536000") // this host: HTTPS only, for a year
		}
		// context.WithValue makes a copy of the request's context that also
		// carries the client address; WithContext gives the request that copy.
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientKey{}, client)))
	})
}

// Client returns the client address of a request that went through
// Middleware: an IPv4 address, an IPv6 /64 (one home connection gets a whole
// /64), or "local" for a tool on the server itself. "" without Middleware.
func Client(r *http.Request) string {
	s, _ := r.Context().Value(clientKey{}).(string)
	return s
}

// warnNoForwarded makes the warning about a missing X-Forwarded-For appear
// once. (sync.Once runs its function the first time Do is called, never again.)
var warnNoForwarded sync.Once

func clientOf(r *http.Request, trustForwarded bool) string {
	raw := ""
	if trustForwarded {
		// Caddy adds the address it saw last; anything before it came from
		// the client and proves nothing.
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			raw = strings.TrimSpace(parts[len(parts)-1])
		} else {
			warnNoForwarded.Do(func() {
				log.Printf("guard: a request on the Unix socket has no X-Forwarded-For; all such requests " +
					"share one login delay. Caddy's reverse_proxy sets the header (see deploy/Caddyfile).")
			})
		}
	} else if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		raw = host
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return "local"
	}
	addr = addr.Unmap() // ::ffff:1.2.3.4 is the IPv4 address 1.2.3.4
	if addr.Is4() {
		return addr.String()
	}
	prefix, _ := addr.Prefix(64)
	return prefix.String()
}

// WebKey is the delay key of a web login from client.
func WebKey(client string) string { return "web " + client }

// APIKey is the delay key of an API or socket credential from client. An
// access token is "<name>-<hex>", and a guess can only ever match the subject
// whose name it starts with, so the key names that subject: a phone at home
// with a stale token delays only guesses at its own subject, not the uploader
// on the same network. A credential without a name (api-secret) gets "?".
func APIKey(client, token string) string {
	name := "?"
	if i := strings.LastIndexByte(token, '-'); i > 0 {
		name = token[:i]
	}
	return "api " + client + " " + name
}

// TooManyText is the answer while a key must wait.
func TooManyText(wait time.Duration) string {
	return fmt.Sprintf("Too many failed logins, try again in %d s", RetryAfter(wait))
}

// Throttle remembers failed authentications per key. A credential is checked
// between Begin and Fail or Done:
//   - Begin refuses while the key must wait, and while another attempt for the
//     same key is being checked: guesses sent in parallel are checked one at a
//     time.
//   - Fail doubles the wait (1 s, 2 s, 4 s …, at most 5 minutes).
//   - Done ends an attempt that was not a wrong guess. It does not reset the
//     count (else one valid credential could reset it between guesses); a key
//     is forgotten 30 minutes after its last failure.
//
// It is safe for concurrent use (a mutex guards it). A nil *Throttle never
// delays.
type Throttle struct {
	now func() time.Time

	mu        sync.Mutex
	entries   map[string]*entry
	lastSweep time.Time
}

type entry struct {
	failures  int
	until     time.Time // may try again from then on
	last      time.Time // the last failure
	busySince time.Time // an attempt is being checked since then; zero when none
}

const (
	firstDelay = time.Second
	maxDelay   = 5 * time.Minute
	forgetAge  = 30 * time.Minute
	busyMax    = 30 * time.Second // an attempt that never ended (a bug) stops blocking after this
	maxEntries = 10000            // a flood of keys cannot grow the table without end
)

// NewThrottle returns an empty throttle; now is the clock (nil: time.Now).
func NewThrottle(now func() time.Time) *Throttle {
	if now == nil {
		now = time.Now
	}
	return &Throttle{now: now, entries: map[string]*entry{}}
}

// sweepLocked drops the entries of quiet keys, at most once a minute. It runs
// when the throttle is used, so no timer goroutine is needed; mu must be held.
func (t *Throttle) sweepLocked(now time.Time) {
	if now.Sub(t.lastSweep) < time.Minute {
		return
	}
	t.lastSweep = now
	for key, e := range t.entries { // deleting while ranging is allowed in Go
		if t.quiet(e, now) {
			delete(t.entries, key)
		}
	}
}

// quiet: no failure for 30 minutes and nothing being checked.
func (t *Throttle) quiet(e *entry, now time.Time) bool {
	return now.Sub(e.last) > forgetAge && !t.busy(e, now)
}

func (t *Throttle) busy(e *entry, now time.Time) bool {
	return !e.busySince.IsZero() && now.Sub(e.busySince) < busyMax
}

// makeRoomLocked drops one entry when the table is full: the least punished
// one that is not being checked, so a flood of new keys cannot wipe the delay
// of a key that earned it.
func (t *Throttle) makeRoomLocked(now time.Time) {
	if len(t.entries) < maxEntries {
		return
	}
	var drop string
	var earliest time.Time
	for key, e := range t.entries {
		if t.busy(e, now) {
			continue
		}
		if drop == "" || e.until.Before(earliest) {
			drop, earliest = key, e.until
		}
	}
	delete(t.entries, drop)
}

// Begin starts an attempt for key. It returns false and the time left while
// the key must wait or another attempt for it is being checked.
func (t *Throttle) Begin(key string) (bool, time.Duration) {
	if t == nil {
		return true, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock() // defer: runs when Begin returns
	now := t.now()
	t.sweepLocked(now)
	e := t.entries[key]
	if e != nil && t.quiet(e, now) {
		e = nil // forgotten: start again
	}
	if e != nil && e.until.After(now) {
		return false, e.until.Sub(now)
	}
	if e != nil && t.busy(e, now) {
		return false, firstDelay
	}
	if e == nil {
		t.makeRoomLocked(now)
		e = &entry{}
		t.entries[key] = e
	}
	e.busySince = now
	return true, 0
}

// Fail ends an attempt that was a wrong guess and returns the wait it earned.
func (t *Throttle) Fail(key string) time.Duration {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	e := t.entries[key]
	if e == nil { // swept or dropped meanwhile
		t.makeRoomLocked(now)
		e = &entry{}
		t.entries[key] = e
	}
	e.failures++
	delay := maxDelay
	if e.failures <= 9 { // 2^8 s = 256 s is the last doubling below 5 minutes
		delay = min(firstDelay<<(e.failures-1), maxDelay)
	}
	e.until, e.last, e.busySince = now.Add(delay), now, time.Time{}
	return delay
}

// Done ends an attempt that was not a wrong guess.
func (t *Throttle) Done(key string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.entries[key]; e != nil {
		e.busySince = time.Time{}
		if e.failures == 0 {
			delete(t.entries, key) // nothing to remember
		}
	}
}

// Wait returns how long key must still wait; 0 when it may try now.
func (t *Throttle) Wait(key string) time.Duration {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.sweepLocked(now)
	if e := t.entries[key]; e != nil && e.until.After(now) && !t.quiet(e, now) {
		return e.until.Sub(now)
	}
	return 0
}

// Len is the number of keys remembered (for tests).
func (t *Throttle) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// RetryAfter is a wait as the whole seconds of a Retry-After header (at least 1).
func RetryAfter(wait time.Duration) int {
	return max(1, int((wait+time.Second-1)/time.Second))
}

// Shorten keeps a name for a log line short: a user name field sometimes
// holds a password typed in the wrong place.
func Shorten(name string) string {
	if len(name) > 32 {
		return name[:32] + "…"
	}
	return name
}
