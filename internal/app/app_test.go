package app_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"sucrose/internal/app"
)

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
