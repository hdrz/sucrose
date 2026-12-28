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

func TestThrottleDoublesUpToFiveMinutes(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	th := guard.NewThrottle(func() time.Time { return now })
	if th.Wait("a") != 0 {
		t.Fatal("a new address must not wait")
	}
	want := []time.Duration{1, 2, 4, 8, 16, 32, 64, 128, 256, 300, 300}
	for i, w := range want {
		if got := th.Fail("a"); got != w*time.Second {
			t.Errorf("failure %d: wait %v, want %v", i+1, got, w*time.Second)
		}
	}
	if th.Wait("a") != 300*time.Second || th.Wait("b") != 0 {
		t.Errorf("waits a=%v b=%v", th.Wait("a"), th.Wait("b"))
	}
	now = now.Add(100 * time.Second)
	if th.Wait("a") != 200*time.Second {
		t.Errorf("after 100 s: %v", th.Wait("a"))
	}
	th.Succeed("a")
	if th.Wait("a") != 0 || th.Fail("a") != time.Second {
		t.Error("a success must clear the address")
	}
}

func TestThrottleForgetsQuietAddresses(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	th := guard.NewThrottle(func() time.Time { return now })
	th.Fail("a")
	th.Fail("a")
	now = now.Add(31 * time.Minute)
	if th.Fail("a") != time.Second {
		t.Error("an address quiet for 30 minutes must start again at 1 s")
	}
	if th.Len() != 1 {
		t.Errorf("%d entries", th.Len())
	}
	now = now.Add(31 * time.Minute)
	th.Wait("other") // any use sweeps
	if th.Len() != 0 {
		t.Errorf("%d entries after the sweep, want 0", th.Len())
	}
}

func TestThrottleHasABoundedSize(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	th := guard.NewThrottle(func() time.Time { return now })
	for i := 0; i < 20000; i++ {
		th.Fail(string(rune(i + 1000)))
	}
	if th.Len() > 10000 {
		t.Errorf("%d entries, want at most 10000", th.Len())
	}
}

func TestNilThrottleDoesNothing(t *testing.T) {
	var th *guard.Throttle
	if th.Wait("a") != 0 || th.Fail("a") != 0 {
		t.Error("a nil throttle must never delay")
	}
	th.Succeed("a")
}
