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

	if w := try("", "203.0.113.5:1"); w.Code != 401 || th.Wait("203.0.113.5") != 0 {
		t.Errorf("no password: %d, wait %v (asking for the dialog is no failure)", w.Code, th.Wait("203.0.113.5"))
	}
	if w := try("wrong", "203.0.113.5:1"); w.Code != 401 {
		t.Errorf("wrong password: %d", w.Code)
	}
	w := try("right-password", "203.0.113.5:1") // even the right one waits its turn
	if w.Code != 429 || w.Header().Get("Retry-After") != "1" || !strings.Contains(w.Body.String(), "Too many failed logins") {
		t.Errorf("right password while delayed: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := try("right-password", "198.51.100.7:1"); w.Code != 200 {
		t.Errorf("another address: %d", w.Code)
	}
	now = now.Add(2 * time.Second)
	if w := try("right-password", "203.0.113.5:1"); w.Code != 200 || th.Wait("203.0.113.5") != 0 {
		t.Errorf("after the delay: %d", w.Code)
	}
	// A success cleared it: the next failure starts at 1 s again.
	try("wrong", "203.0.113.5:1")
	if got := th.Wait("203.0.113.5"); got != time.Second {
		t.Errorf("after a success then a failure: wait %v", got)
	}
}

func TestRobotsWithoutLogin(t *testing.T) {
	h := app.New(app.Config{User: noUser, Data: &fakeData{}})
	w := get(h, "/robots.txt")
	if w.Code != 200 || w.Body.String() != "User-agent: *\nDisallow: /\n" {
		t.Errorf("robots.txt: %d %q", w.Code, w.Body)
	}
}
