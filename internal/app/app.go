// Package app holds the web pages of sucrose: routing, templates and handlers.
// It contains no SQL; data access goes through internal/store (from PR 2).
package app

import "net/http"

// Config is what the web pages need from the outside world.
type Config struct {
	// User returns the logged-in user's name for a request, or "" when nobody is
	// logged in. main injects it: a fixed dev user now, basic auth against the
	// users table from PR 2. Tests inject their own.
	User func(*http.Request) string
}

// New returns the http.Handler for the web pages.
func New(cfg Config) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if cfg.User(r) == "" {
			// Ask the browser to show its login dialog.
			w.Header().Set("WWW-Authenticate", `Basic realm="sucrose"`)
			http.Error(w, "login required", http.StatusUnauthorized)
			return
		}
	})
	return mux
}
