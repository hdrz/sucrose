package guard_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"sucrose/internal/guard"
)

// seen runs a request through the middleware and returns the client key the
// handler saw and the response headers.
func seen(t *testing.T, trust bool, remote string, headers map[string]string) (string, http.Header) {
	t.Helper()
	var got string
	h := guard.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = guard.Client(r) }), trust)
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = remote
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return got, w.Header()
}

func TestClientAddress(t *testing.T) {
	cases := []struct {
		name   string
		trust  bool
		remote string
		xff    string
		want   string
	}{
		{"tcp: the connection", false, "203.0.113.5:4711", "", "203.0.113.5"},
		{"tcp: a forwarded header is not believed", false, "127.0.0.1:4711", "198.51.100.7", "127.0.0.1"},
		{"socket: Caddy's entry", true, "@", "198.51.100.7", "198.51.100.7"},
		{"socket: the last entry, the one Caddy added", true, "@", "10.0.0.1, 198.51.100.7", "198.51.100.7"},
		{"socket: no header (a local tool)", true, "@", "", "local"},
		{"IPv6 grouped by /64", false, "[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:443", "", "2001:db8:1:2::/64"},
		{"IPv6 from Caddy", true, "@", "2001:db8:1:2::99", "2001:db8:1:2::/64"},
		{"IPv4 in IPv6", false, "[::ffff:203.0.113.5]:1", "", "203.0.113.5"},
	}
	for _, c := range cases {
		h := map[string]string{}
		if c.xff != "" {
			h["X-Forwarded-For"] = c.xff
		}
		if got, _ := seen(t, c.trust, c.remote, h); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestHeaders(t *testing.T) {
	_, h := seen(t, false, "127.0.0.1:1", nil)
	if h.Get("X-Robots-Tag") != "noindex, nofollow" || h.Get("Strict-Transport-Security") != "" {
		t.Errorf("plain: %v", h)
	}
	_, h = seen(t, true, "@", map[string]string{"X-Forwarded-For": "198.51.100.7", "X-Forwarded-Proto": "https"})
	if h.Get("Strict-Transport-Security") != "max-age=31536000" {
		t.Errorf("https through Caddy: %v", h)
	}
	// Only Caddy's word counts: on TCP the header is ignored.
	if _, h = seen(t, false, "127.0.0.1:1", map[string]string{"X-Forwarded-Proto": "https"}); h.Get("Strict-Transport-Security") != "" {
		t.Errorf("https claimed on TCP: %v", h)
	}
}

// attempt is one checked attempt: Begin, then Fail (wrong) or Done.
func attempt(th *guard.Throttle, key string, wrong bool) (bool, time.Duration) {
	ok, wait := th.Begin(key)
	if !ok {
		return false, wait
	}
	if wrong {
		return true, th.Fail(key)
	}
	th.Done(key)
	return true, 0
}

func TestThrottleDoublesUpToFiveMinutes(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	th := guard.NewThrottle(func() time.Time { return now })
	want := []time.Duration{1, 2, 4, 8, 16, 32, 64, 128, 256, 300, 300}
	for i, w := range want {
		ok, got := attempt(th, "a", true)
		if !ok || got != w*time.Second {
			t.Errorf("failure %d: ok %v wait %v, want %v", i+1, ok, got, w*time.Second)
		}
		if ok, _ := th.Begin("a"); ok {
			t.Errorf("failure %d: a new attempt was allowed during the wait", i+1)
		}
		if ok, _ := th.Begin("b"); !ok {
			t.Error("another key must not wait")
		}
		th.Done("b")
		now = now.Add(w * time.Second)
	}
}

func TestASuccessDoesNotResetTheCount(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	th := guard.NewThrottle(func() time.Time { return now })
	attempt(th, "a", true) // 1 s
	now = now.Add(time.Second)
	attempt(th, "a", false) // a valid credential from the same key
	if _, wait := attempt(th, "a", true); wait != 2*time.Second {
		t.Errorf("guess, success, guess: wait %v, want 2 s (a success must not reset)", wait)
	}
}

func TestOneAttemptAtATime(t *testing.T) {
	th := guard.NewThrottle(nil)
	if ok, _ := th.Begin("a"); !ok {
		t.Fatal("first attempt refused")
	}
	// While the first is being checked, a second (sent in parallel) must wait.
	if ok, wait := th.Begin("a"); ok || wait <= 0 {
		t.Errorf("parallel attempt: ok %v wait %v", ok, wait)
	}
	th.Done("a")
	if ok, _ := th.Begin("a"); !ok {
		t.Error("after the first finished, a new attempt must be allowed")
	}
	th.Done("a")
	if th.Len() != 0 {
		t.Errorf("%d entries after successes only, want 0", th.Len())
	}
}

func TestThrottleForgetsQuietKeys(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	th := guard.NewThrottle(func() time.Time { return now })
	attempt(th, "a", true)
	attempt(th, "a", true)
	now = now.Add(31 * time.Minute)
	if _, wait := attempt(th, "a", true); wait != time.Second {
		t.Errorf("after 30 quiet minutes: wait %v, want 1 s again", wait)
	}
	now = now.Add(31 * time.Minute)
	th.Wait("other") // any use sweeps
	if th.Len() != 0 {
		t.Errorf("%d entries after the sweep, want 0", th.Len())
	}
}

func TestAFullTableDropsTheLeastPunished(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	th := guard.NewThrottle(func() time.Time { return now })
	for i := 0; i < 5; i++ { // the attacker's own key, well punished: 16 s left at the end
		attempt(th, "attacker", true)
		if i < 4 {
			now = now.Add(time.Duration(1<<i) * time.Second)
		}
	}
	for i := 0; i < 20000; i++ { // then a flood of fresh keys
		attempt(th, string(rune(i+1000)), true)
	}
	if th.Len() > 10000 {
		t.Errorf("%d entries, want at most 10000", th.Len())
	}
	if th.Wait("attacker") == 0 {
		t.Error("the flood wiped the attacker's delay")
	}
}

func TestNilThrottleDoesNothing(t *testing.T) {
	var th *guard.Throttle
	if ok, wait := th.Begin("a"); !ok || wait != 0 || th.Fail("a") != 0 || th.Wait("a") != 0 {
		t.Error("a nil throttle must never delay")
	}
	th.Done("a")
}

func TestTooManyText(t *testing.T) {
	if got := guard.TooManyText(1500 * time.Millisecond); got != "Too many failed logins, try again in 2 s" {
		t.Errorf("%q", got)
	}
}

func TestAPIKeyNamesTheSubject(t *testing.T) {
	cases := map[string]string{
		"phone-0123456789abcdef":  "api 1.2.3.4 phone",
		"parent_xdr-0123456789ab": "api 1.2.3.4 parent_xdr",
		"no-dash-here-but-dashes": "api 1.2.3.4 no-dash-here-but",
		"nodash":                  "api 1.2.3.4 ?",
		"":                        "api 1.2.3.4 ?",
	}
	for token, want := range cases {
		if got := guard.APIKey("1.2.3.4", token); got != want {
			t.Errorf("APIKey(%q) = %q, want %q", token, got, want)
		}
	}
	if guard.WebKey("1.2.3.4") != "web 1.2.3.4" {
		t.Error("web key")
	}
}
