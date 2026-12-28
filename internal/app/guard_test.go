package app_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sucrose/internal/app"
	"sucrose/internal/guard"
)

// basicUser accepts alice with the password right-password.
func basicUser(r *http.Request) string {
	if name, pw, ok := r.BasicAuth(); ok && name == "alice" && pw == "right-password" {
		return name
	}
	return ""
}

func TestFailedLoginsAreDelayed(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	th := guard.NewThrottle(func() time.Time { return now })
	h := guard.Middleware(app.New(app.Config{User: basicUser, Data: &fakeData{}, Guard: th}), false)
	try := func(password, addr string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/settings", nil)
		r.RemoteAddr = addr
		if password != "" {
			r.SetBasicAuth("alice", password)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	key := guard.WebKey("203.0.113.5")

	if w := try("", "203.0.113.5:1"); w.Code != 401 || th.Wait(key) != 0 {
		t.Errorf("no password: %d, wait %v (asking for the dialog is no failure)", w.Code, th.Wait(key))
	}
	if w := try("wrong", "203.0.113.5:1"); w.Code != 401 || th.Wait(key) != time.Second {
		t.Errorf("wrong password: %d, wait %v", w.Code, th.Wait(key))
	}
	// Even the right password waits its turn, but with the login dialog (401), not an error page.
	w := try("right-password", "203.0.113.5:1")
	if w.Code != 401 || w.Header().Get("WWW-Authenticate") == "" || w.Header().Get("Retry-After") != "1" ||
		!strings.Contains(w.Body.String(), "Too many failed logins, try again in 1 s.") {
		t.Errorf("right password while delayed: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := try("right-password", "198.51.100.7:1"); w.Code != 200 {
		t.Errorf("another address: %d", w.Code)
	}
	now = now.Add(time.Second)
	if w := try("right-password", "203.0.113.5:1"); w.Code != 200 {
		t.Errorf("after the delay: %d", w.Code)
	}
	// A success does not reset the count: the next failure doubles.
	try("wrong", "203.0.113.5:1")
	if got := th.Wait(key); got != 2*time.Second {
		t.Errorf("failure after a success: wait %v, want 2 s", got)
	}
}

func TestKnownLoginsAreNeverDelayed(t *testing.T) {
	th := guard.NewThrottle(nil)
	known := func(r *http.Request) bool { _, pw, _ := r.BasicAuth(); return pw == "right-password" }
	h := guard.Middleware(app.New(app.Config{User: basicUser, Known: known, Data: &fakeData{}, Guard: th}), false)
	do := func(pw string) int {
		r := httptest.NewRequest("GET", "/settings", nil)
		r.SetBasicAuth("alice", pw)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	do("wrong")
	if got := do("right-password"); got != 200 {
		t.Errorf("a login verified before, during someone's delay: %d", got)
	}
}

func TestRobotsWithoutLogin(t *testing.T) {
	h := app.New(app.Config{User: noUser, Data: &fakeData{}})
	w := get(h, "/robots.txt")
	if w.Code != 200 || w.Body.String() != "User-agent: *\nDisallow: /\n" {
		t.Errorf("robots.txt: %d %q", w.Code, w.Body)
	}
}
