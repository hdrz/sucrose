// Package app holds the web pages of sucrose: routing, templates and handlers.
// It contains no SQL; data comes through the Data interface (internal/store).
package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net/http"
	"path"
	"strconv"
	"time"

	"sucrose/internal/guard"
	"sucrose/internal/store"
	"sucrose/web"
)

// Data is what the pages read and write. *store.Store has these methods.
type Data interface {
	Glucose(from, to int64) ([]store.Reading, error)
	LatestGlucose(n int) ([]store.Reading, error)
	Treatments(from, to int64) ([]store.Treatment, error)
	LatestDeviceStatus() ([]byte, error)
	Ranges() (store.Ranges, error)
	SetRanges(r store.Ranges, who string) error
	LatestProfile() ([]byte, error)
	ProfileSwitches() ([][]byte, error)
	AuditLog(before int64, limit int, kind string) ([]store.AuditEntry, bool, error)
	DataQuarters() ([]int64, error)
	ForecastSettings() (store.ForecastSettings, error)
	SetForecastSettings(f store.ForecastSettings, who string) error
	DatabaseSize() (int64, error)
	Units() (string, error)
	BasalEvents(from, to int64) ([][]byte, error)
	AlarmSettings() (store.AlarmSettings, error)
	SetAlarmSettings(a store.AlarmSettings, who string) error
	SetUnits(u, who string) error
}

// Config is what the web pages need from the outside world.
type Config struct {
	// User returns the logged-in user's name for a request, or "" when nobody is
	// logged in. main injects basic auth against the users table; tests inject
	// their own.
	User func(*http.Request) string

	// Data is the store.
	Data Data

	// Guard delays an address after failed logins; nil for none.
	Guard *guard.Throttle

	// Known tells whether a request's credentials are already known to be
	// right (the login cache, or the development user): no guess, so no delay.
	// nil: none are.
	Known func(*http.Request) bool

	// Now returns the current time. nil means time.Now; tests inject a fixed time.
	Now func() time.Time

	// AlarmSnoozed tells whether a phone snoozed the alarm of level in group
	// (the hub's alarm tracker); nil: never.
	AlarmSnoozed func(level int, group string) bool

	// AlarmsChanged is called after the ranges, the unit or the alarm switches
	// are saved, so the phones' alarms use them at once; nil: nothing to tell.
	AlarmsChanged func()
}

// templates is parsed once, when the program starts. template.Must stops the
// program if a template has a syntax error, so a broken template is found by
// the first test run instead of by a user.
var templates = template.Must(template.ParseFS(web.Templates, "templates/*.html"))

// contentSecurityPolicy lets the page load only sucrose's own scripts, styles
// and data: no inline JavaScript, no other site, no framing.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; " +
	"img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; " +
	"form-action 'self'; frame-ancestors 'none'"

type pages struct {
	Config
	static map[string]staticFile
}

// New returns the http.Handler for the web pages.
func New(cfg Config) http.Handler {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	p := &pages{Config: cfg, static: loadStatic()}

	mux := http.NewServeMux()
	// "/{$}" matches only "/" itself; a plain "/" pattern would match every path.
	mux.HandleFunc("GET /{$}", p.home)
	mux.HandleFunc("GET /data", p.data)
	mux.HandleFunc("GET /status", p.statusAnswer)
	mux.HandleFunc("GET /stats", p.statsAnswer)
	mux.HandleFunc("GET /days", p.daysAnswer)
	mux.HandleFunc("GET /admin", p.admin)
	// CrossOriginProtection refuses a POST that another site's page makes the
	// browser send (it checks the Sec-Fetch-Site and Origin headers).
	mux.Handle("POST /admin", http.NewCrossOriginProtection().Handler(http.HandlerFunc(p.saveAdmin)))
	mux.Handle("POST /admin/forecast", http.NewCrossOriginProtection().Handler(http.HandlerFunc(p.saveForecast)))
	mux.Handle("POST /admin/alarms", http.NewCrossOriginProtection().Handler(http.HandlerFunc(p.saveAlarms)))
	mux.Handle("POST /admin/units", http.NewCrossOriginProtection().Handler(http.HandlerFunc(p.saveUnits)))
	mux.HandleFunc("GET /settings", func(w http.ResponseWriter, r *http.Request) { // its old address
		http.Redirect(w, r, "/admin", http.StatusMovedPermanently)
	})
	mux.HandleFunc("GET /ranges", p.rangesAnswer)
	mux.HandleFunc("GET /profile", p.profileAnswer)
	mux.HandleFunc("GET /log", p.logAnswer)
	mux.HandleFunc("GET /static/{file}", p.serveStatic)
	// robots.txt is the one answer without login: search engines stay out.
	outer := http.NewServeMux()
	outer.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, "User-agent: *\nDisallow: /\n")
	})
	outer.Handle("/", p.loginRequired(mux))
	return outer
}

// loginRequired asks for the login on every path, and sets the security
// headers on every answer.
func (p *pages) loginRequired(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		// same-origin: nothing goes to other sites, but our own form posts carry
		// their real Origin. Browsers send no Sec-Fetch-Site over plain HTTP from
		// another device, and the cross-site check then compares Origin with Host;
		// no-referrer would make that Origin "null" and every save fail.
		h.Set("Referrer-Policy", "same-origin")
		// Ask the browser to show its login dialog, with why.
		challenge := func(text string) {
			h.Set("WWW-Authenticate", `Basic realm="sucrose"`)
			http.Error(w, text, http.StatusUnauthorized)
		}
		if p.Known != nil && p.Known(r) { // verified recently: no guess (the page's parallel loads)
			next.ServeHTTP(w, r)
			return
		}
		// Only a name and password that were sent are an attempt; a request
		// without them is the browser asking for the dialog.
		name, _, sent := r.BasicAuth()
		key := guard.WebKey(guard.Client(r))
		if sent {
			if ok, wait := p.Guard.Begin(key); !ok {
				// 401 with the dialog, not 429: the browser asks again once the wait is over.
				h.Set("Retry-After", strconv.Itoa(guard.RetryAfter(wait)))
				challenge(guard.TooManyText(wait) + ".")
				return
			}
		}
		user := p.User(r)
		if sent && user == "" {
			wait := p.Guard.Fail(key)
			log.Printf("auth: failed web login from %s for user %q (next try in %s)", guard.Client(r), guard.Shorten(name), wait)
		} else if sent {
			p.Guard.Done(key)
		}
		if user == "" {
			challenge("login required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// home is the page design (web/templates/home.html, web/static/sucrose.js).
func (p *pages) home(w http.ResponseWriter, r *http.Request) {
	render(w, http.StatusOK, "home.html", map[string]string{
		"User": p.User(r),
		"Now":  p.Now().Format("2006-01-02 15:04:05 MST"),
	})
}

// render executes a template into a buffer first, so a template error becomes a
// clean 500 instead of a half-written page.
func render(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("render %s: %v", name, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(buf.Bytes())
}

func internalError(w http.ResponseWriter, err error) {
	log.Printf("app: %v", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// staticFile is an embedded file with its type and a hash of its content.
type staticFile struct {
	body        []byte
	contentType string
	etag        string
}

var staticTypes = map[string]string{
	".js":  "text/javascript; charset=utf-8",
	".css": "text/css; charset=utf-8",
	".svg": "image/svg+xml",
	".txt": "text/plain; charset=utf-8",
}

// loadStatic reads web/static once. The ETag (a hash of the content) lets
// the browser keep a file until a new sucrose build changes it.
func loadStatic() map[string]staticFile {
	files := map[string]staticFile{}
	entries, err := fs.ReadDir(web.Static, "static")
	if err != nil {
		panic(err) // the files are compiled in; a missing directory is a build error
	}
	for _, e := range entries {
		body, err := fs.ReadFile(web.Static, "static/"+e.Name())
		if err != nil {
			panic(err)
		}
		sum := sha256.Sum256(body)
		files[e.Name()] = staticFile{
			body:        body,
			contentType: staticTypes[path.Ext(e.Name())],
			etag:        `"` + hex.EncodeToString(sum[:8]) + `"`,
		}
	}
	return files
}

func (p *pages) serveStatic(w http.ResponseWriter, r *http.Request) {
	f, ok := p.static[r.PathValue("file")]
	if !ok || f.contentType == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("ETag", f.etag)
	w.Header().Set("Cache-Control", "no-cache") // keep it, but check the ETag each time
	if r.Header.Get("If-None-Match") == f.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", f.contentType)
	w.Write(f.body)
}
