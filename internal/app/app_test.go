package app_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sucrose/internal/app"
)

// fixedUser returns a User function that always reports name as logged in.
func fixedUser(name string) func(*http.Request) string {
	return func(*http.Request) string { return name }
}

func TestHomeShowsUserAndServerTime(t *testing.T) {
	now := time.Date(2026, 12, 24, 14, 5, 0, 0, time.UTC)
	h := app.New(app.Config{
		User: fixedUser("<alice>"),
		Now:  func() time.Time { return now },
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{"sucrose", "&lt;alice&gt;", "2026-12-24 14:05:00 UTC"} {
		if !strings.Contains(body, want) {
			t.Errorf("body does not contain %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<alice>") {
		t.Error("user name is not HTML-escaped")
	}
}

func TestUnknownPathIsNotFound(t *testing.T) {
	h := app.New(app.Config{User: fixedUser("alice")})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/no-such-page", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

// noUser is the identity function used when nobody is logged in.
func noUser(*http.Request) string { return "" }

func TestHomeWithoutUserAsksForLogin(t *testing.T) {
	h := app.New(app.Config{User: noUser})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != `Basic realm="sucrose"` {
		t.Errorf("WWW-Authenticate = %q, want Basic realm", got)
	}
}
