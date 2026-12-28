// Package guard protects the login: it works out the client's address and
// keeps the delay after failed authentication (docs/design.md, "Hardening").
package guard

import (
	"context"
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

func clientOf(r *http.Request, trustForwarded bool) string {
	raw := ""
	if trustForwarded {
		// Caddy adds the address it saw last; anything before it came from
		// the client and proves nothing.
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			raw = strings.TrimSpace(parts[len(parts)-1])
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

// Throttle remembers failed authentications per address. After each failure
// the address must wait twice as long (1 s, 2 s, 4 s …, at most 5 minutes)
// before it may try again; a success clears it, and an address quiet for 30
// minutes is forgotten. It is safe for concurrent use (a mutex guards it). A
// nil *Throttle never delays.
type Throttle struct {
	now func() time.Time

	mu        sync.Mutex
	entries   map[string]*entry
	lastSweep time.Time
}

type entry struct {
	failures int
	until    time.Time // may try again from then on
	last     time.Time // the last failure
}

const (
	firstDelay = time.Second
	maxDelay   = 5 * time.Minute
	forgetAge  = 30 * time.Minute
	maxEntries = 10000 // a flood of addresses cannot grow the table without end
)

// NewThrottle returns an empty throttle; now is the clock (nil: time.Now).
func NewThrottle(now func() time.Time) *Throttle {
	if now == nil {
		now = time.Now
	}
	return &Throttle{now: now, entries: map[string]*entry{}}
}

// sweepLocked drops the entries of quiet addresses, at most once a minute. It
// runs when the throttle is used, so no timer goroutine is needed; mu must be
// held.
func (t *Throttle) sweepLocked(now time.Time) {
	if now.Sub(t.lastSweep) < time.Minute {
		return
	}
	t.lastSweep = now
	for key, e := range t.entries { // deleting while ranging is allowed in Go
		if now.Sub(e.last) > forgetAge {
			delete(t.entries, key)
		}
	}
}

// Wait returns how long the address must still wait; 0 when it may try now.
func (t *Throttle) Wait(addr string) time.Duration {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock() // defer: runs when Wait returns
	now := t.now()
	t.sweepLocked(now)
	if e := t.entries[addr]; e != nil && e.until.After(now) && now.Sub(e.last) <= forgetAge {
		return e.until.Sub(now)
	}
	return 0
}

// Fail records a failed authentication from the address and returns how long
// it must now wait.
func (t *Throttle) Fail(addr string) time.Duration {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.sweepLocked(now)
	e := t.entries[addr]
	if e != nil && now.Sub(e.last) > forgetAge { // quiet long enough: start again
		e = nil
	}
	if e == nil {
		if len(t.entries) >= maxEntries {
			t.entries = map[string]*entry{} // under a flood, start afresh rather than grow
		}
		e = &entry{}
		t.entries[addr] = e
	}
	e.failures++
	delay := maxDelay
	if e.failures <= 9 { // 2^8 s = 256 s is the last doubling below 5 minutes
		delay = min(firstDelay<<(e.failures-1), maxDelay)
	}
	e.until, e.last = now.Add(delay), now
	return delay
}

// Succeed clears the address after a successful authentication.
func (t *Throttle) Succeed(addr string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	delete(t.entries, addr)
	t.mu.Unlock()
}

// Len is the number of addresses remembered (for tests).
func (t *Throttle) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// RetryAfter is a wait as the whole seconds of a Retry-After header (at least 1).
func RetryAfter(wait time.Duration) int {
	return int((wait + time.Second - 1) / time.Second)
}

// Shorten keeps a name for a log line short: a user name field sometimes
// holds a password typed in the wrong place.
func Shorten(name string) string {
	if len(name) > 32 {
		return name[:32] + "…"
	}
	return name
}
