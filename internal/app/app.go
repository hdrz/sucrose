// Package app holds the web pages of sucrose: routing, templates and handlers.
// It contains no SQL; data access goes through internal/store (from PR 2).
package app

import (
	"bytes"
	"html/template"
	"log"
	"net/http"
	"time"

	"sucrose/web"
)

// Config is what the web pages need from the outside world.
type Config struct {
	// User returns the logged-in user's name for a request, or "" when nobody is
	// logged in. main injects it: a fixed dev user now, basic auth against the
	// users table from PR 2. Tests inject their own.
	User func(*http.Request) string

	// Now returns the current time. nil means time.Now; tests inject a fixed time.
	Now func() time.Time
}

// templates is parsed once, when the program starts. template.Must stops the
// program if a template has a syntax error, so a broken template is found by
// the first test run instead of by a user.
var templates = template.Must(template.ParseFS(web.Templates, "templates/*.html"))

// New returns the http.Handler for the web pages.
func New(cfg Config) http.Handler {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	mux := http.NewServeMux()
	// "/{$}" matches only "/" itself; a plain "/" pattern would match every path.
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		user := cfg.User(r)
		if user == "" {
			// Ask the browser to show its login dialog.
			w.Header().Set("WWW-Authenticate", `Basic realm="sucrose"`)
			http.Error(w, "login required", http.StatusUnauthorized)
			return
		}
		render(w, "home.html", map[string]string{
			"User": user,
			"Now":  cfg.Now().Format("2006-01-02 15:04:05 MST"),
		})
	})
	return mux
}

// render executes a template into a buffer first, so a template error becomes a
// clean 500 instead of a half-written page.
func render(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("render %s: %v", name, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(buf.Bytes())
}
