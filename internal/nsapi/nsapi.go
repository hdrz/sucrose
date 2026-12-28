// Package nsapi is the Nightscout-compatible API that AAPS and xDrip+ talk to:
// /api/v2/authorization (JWTs) and /api/v3. Contract: docs/nightscout-api-v3.md.
// It contains no SQL; data comes through the functions in Config.
package nsapi

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"sucrose/internal/auth"
	"sucrose/internal/guard"
	"sucrose/internal/store"
)

// What sucrose reports to clients: the Nightscout release whose API it follows
// (checked in its source, 2026-12-27). AAPS does not check it.
const (
	nightscoutVersion = "15.0.9"
	apiVersion        = "3.0.5"
)

// collections are the six v3 collections, in the order /status lists them.
var collections = []string{"devicestatus", "entries", "food", "profile", "settings", "treatments"}

// Config is what the API needs from the outside world.
type Config struct {
	// Subject returns the subject whose access token has this SHA-256 hex, or an
	// error wrapping store.ErrNotFound when there is none.
	Subject func(tokenHash string) (store.Subject, error)

	// SubjectBySHA1 returns the subject whose access token has this SHA-1 hex
	// (the api-secret header of API v1), or an error wrapping store.ErrNotFound.
	SubjectBySHA1 func(sha1Hex string) (store.Subject, error)

	// V1Secret returns the SHA-1 hex of the v1 API secret, and false when none
	// is set.
	V1Secret func() (string, bool, error)

	// Push gets every committed change, for the followers' sockets; nil for none.
	Push Pusher

	// Docs stores and reads the documents.
	Docs Docs

	// JWTKey signs and checks JWTs.
	JWTKey []byte

	// Now returns the current time. nil means time.Now; tests inject a fixed time.
	Now func() time.Time

	// Guard delays an address after failed authentication; nil for none.
	Guard *guard.Throttle

	// StorageVersion is reported by /version, e.g. the SQLite version.
	StorageVersion string
}

// Pusher sends changes to subscribed sockets (*push.Hub). event is "create",
// "update" or "delete"; doc is the stored JSON (nil for delete).
type Pusher interface {
	Publish(event, collection string, doc []byte, identifier string)
}

// publish hands a committed change to the Pusher, if there is one.
func (a *api) publish(event, collection string, doc []byte, identifier string) {
	if a.Push != nil {
		a.Push.Publish(event, collection, doc, identifier)
	}
}

// api holds the configuration; its methods are the handlers.
type api struct {
	Config
}

// New returns the http.Handler for /api/.
func New(cfg Config) http.Handler {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	a := &api{cfg}
	mux := http.NewServeMux()
	// a.requestJWT is a method value: the method bound to a, usable as a handler.
	mux.HandleFunc("GET /api/v2/authorization/request/{accessToken}", a.requestJWT)
	mux.HandleFunc("GET /api/v2/authorization/debug/check/{permission}", a.debugCheck)
	mux.HandleFunc("GET /api/v3/version", a.version)
	mux.HandleFunc("GET /api/v3/status", a.status)
	// The fixed paths above win over these patterns: the most specific one matches.
	mux.HandleFunc("GET /api/v1/{collection}", a.v1Read)
	mux.HandleFunc("GET /api/v3/lastModified", a.lastModified)
	mux.HandleFunc("GET /api/v3/{collection}", a.search)
	mux.HandleFunc("GET /api/v3/{collection}/history", a.history)
	mux.HandleFunc("GET /api/v3/{collection}/history/{lastModified}", a.history)
	mux.HandleFunc("PUT /api/v3/{collection}/{identifier}", a.update)
	mux.HandleFunc("PATCH /api/v3/{collection}/{identifier}", a.patch)
	mux.HandleFunc("DELETE /api/v3/{collection}/{identifier}", a.remove)
	mux.HandleFunc("POST /api/v3/{collection}", a.create)
	mux.HandleFunc("GET /api/v3/{collection}/{identifier}", a.read)
	return mux
}

// writeJSON sends v as JSON with the given HTTP status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// v2Unauthorized is Nightscout's answer on /api/v2/authorization for a bad token
// or a missing permission.
func v2Unauthorized(w http.ResponseWriter) {
	writeJSON(w, http.StatusUnauthorized, map[string]any{
		"status": 401, "message": "Unauthorized", "description": "Invalid/Missing",
	})
}

// v3Error is the v3 error body: {"status": N, "message": "…"}.
func v3Error(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"status": status, "message": message})
}

// internalError logs err (never a token: the store does not put them in errors)
// and answers 500 without details.
func internalError(w http.ResponseWriter, err error) {
	log.Printf("nsapi: %v", err)
	v3Error(w, http.StatusInternalServerError, "Internal Server Error")
}

// caller is an authenticated API client.
type caller struct {
	name        string
	permissions []string
}

// Why authentication failed, as v3 words it.
const (
	msgMissingToken = "Missing or bad access token or JWT"
	msgBadToken     = "Bad access token or JWT"
)

// errAuth is an authentication failure; message is what the client is told.
// errAuth is a refused authentication. guess: a credential was sent and is
// wrong, which counts against the address (guard.Throttle); a missing
// credential or an expired JWT does not.
type errAuth struct {
	message string
	guess   bool
}

func (e errAuth) Error() string { return e.message }

// guarded runs an authentication check for the request's address and the
// credential's subject (guard.APIKey), unless signed says the credential is a
// JWT with our own signature: that cannot be a guess, so it is never delayed
// and never counted. Otherwise: while the key must wait (or another attempt for
// it is being checked) it answers 429 at once; a wrong credential counts and
// is logged without the credential; anything else ends the attempt. refuse
// answers an errAuth in the endpoint's own form.
func (a *api) guarded(w http.ResponseWriter, r *http.Request, credential string, signed bool,
	check func() (caller, error), refuse func(errAuth)) (caller, bool) {

	key := guard.APIKey(guard.Client(r), credential)
	if !signed {
		if ok, wait := a.Guard.Begin(key); !ok {
			tooManyFailures(w, wait)
			return caller{}, false
		}
	}
	c, err := check()
	var authErr errAuth
	if errors.As(err, &authErr) && authErr.guess && !signed { // errors.As: is err an errAuth? If so, copy it into authErr.
		wait := a.Guard.Fail(key)
		log.Printf("auth: failed API authentication from %s: %s (next try in %s)", guard.Client(r), authErr.message, wait)
	} else if !signed {
		a.Guard.Done(key)
	}
	if errors.As(err, &authErr) {
		refuse(authErr)
		return caller{}, false
	}
	if err != nil {
		internalError(w, err)
		return caller{}, false
	}
	return c, true
}

// signedByUs tells whether s is a JWT with our own signature, valid or
// expired: nobody can guess one.
func (a *api) signedByUs(s string) bool {
	_, err := auth.VerifyJWT(a.JWTKey, s, a.Now())
	return err == nil || errors.Is(err, auth.ErrExpiredJWT)
}

// bearer returns the JWT of an "Authorization: Bearer" header, or "".
func bearer(r *http.Request) string {
	scheme, jwt, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return ""
	}
	return jwt
}

// tooManyFailures answers 429 with Retry-After, in the {status, message} form
// all API versions use.
func tooManyFailures(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(guard.RetryAfter(wait)))
	v3Error(w, http.StatusTooManyRequests, guard.TooManyText(wait))
}

// bySubjectToken looks up the subject that owns accessToken.
// It returns errAuth when there is none, or another error when the store fails.
func (a *api) bySubjectToken(accessToken string) (caller, error) {
	sub, err := a.Subject(auth.TokenHash(accessToken))
	if errors.Is(err, store.ErrNotFound) {
		return caller{}, errAuth{msgBadToken, true}
	}
	if err != nil {
		return caller{}, err
	}
	perms, _ := auth.RolePermissions(sub.Role)
	return caller{name: sub.Name, permissions: perms}, nil
}

// authenticate checks the "Authorization: Bearer <JWT>" header. The subject is
// looked up on every request, so a deleted subject or a replaced token stops
// working at once, not when its JWT expires.
func (a *api) authenticate(r *http.Request) (caller, error) {
	// Split into exactly two words; "bearer" in any case, as Nightscout's v3 does.
	scheme, jwt, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "bearer") || jwt == "" || strings.Contains(jwt, " ") {
		return caller{}, errAuth{msgMissingToken, false} // also AAPS's plain "Bearer" before its first login
	}
	accessToken, err := auth.VerifyJWT(a.JWTKey, jwt, a.Now())
	if err != nil {
		return caller{}, errAuth{msgBadToken, !errors.Is(err, auth.ErrExpiredJWT)}
	}
	return a.bySubjectToken(accessToken)
}

// requestJWT: GET /api/v2/authorization/request/{accessToken} exchanges an access
// token (or a still valid JWT, as Nightscout allows) for a new JWT.
func (a *api) requestJWT(w http.ResponseWriter, r *http.Request) {
	accessToken := r.PathValue("accessToken")
	if fromJWT, err := auth.VerifyJWT(a.JWTKey, accessToken, a.Now()); err == nil {
		accessToken = fromJWT
	}
	signed := a.signedByUs(r.PathValue("accessToken")) // renewing with our own JWT, even an expired one, is no guess
	c, ok := a.guarded(w, r, accessToken, signed, func() (caller, error) { return a.bySubjectToken(accessToken) },
		func(errAuth) { v2Unauthorized(w) })
	if !ok {
		return
	}
	jwt, iat, exp := auth.SignJWT(a.JWTKey, accessToken, a.Now())
	writeJSON(w, http.StatusOK, struct {
		Token            string     `json:"token"`
		Sub              string     `json:"sub"`
		PermissionGroups [][]string `json:"permissionGroups"`
		Iat              int64      `json:"iat"`
		Exp              int64      `json:"exp"`
	}{jwt, c.name, [][]string{c.permissions}, iat, exp})
}

// debugCheck: GET /api/v2/authorization/debug/check/{permission} tells whether
// the caller's JWT has the permission. AAPS asks it for the settings rights.
func (a *api) debugCheck(w http.ResponseWriter, r *http.Request) {
	c, ok := a.guarded(w, r, bearer(r), a.signedByUs(bearer(r)), func() (caller, error) { return a.authenticate(r) },
		func(errAuth) { v2Unauthorized(w) })
	if !ok {
		return
	}
	if !auth.Permitted(c.permissions, r.PathValue("permission")) {
		v2Unauthorized(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"check": true})
}

// versionInfo is the result of /version, and the start of /status's.
type versionInfo struct {
	Version     string            `json:"version"`
	APIVersion  string            `json:"apiVersion"`
	SrvDate     int64             `json:"srvDate"` // server time, epoch ms
	Server      string            `json:"server"`  // not in Nightscout; clients ignore it
	Storage     storageInfo       `json:"storage"`
	Permissions map[string]string `json:"apiPermissions,omitempty"` // only in /status
}

type storageInfo struct {
	Storage string `json:"storage"`
	Version string `json:"version"`
}

func (a *api) versionInfo() versionInfo {
	return versionInfo{
		Version:    nightscoutVersion,
		APIVersion: apiVersion,
		SrvDate:    a.Now().UnixMilli(),
		Server:     "sucrose",
		Storage:    storageInfo{Storage: "sqlite", Version: a.StorageVersion},
	}
}

// version: GET /api/v3/version, public.
func (a *api) version(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": 200, "result": a.versionInfo()})
}

// status: GET /api/v3/status, the version plus what the caller may do in each
// collection ("crud" letters). All six collections are always listed, "" for
// none: AAPS cannot read the answer when one is missing.
func (a *api) status(w http.ResponseWriter, r *http.Request) {
	c, ok := a.v3Caller(w, r)
	if !ok {
		return
	}
	info := a.versionInfo()
	info.Permissions = map[string]string{}
	for _, col := range collections {
		letters := ""
		for _, op := range []struct{ letter, name string }{
			{"c", "create"}, {"r", "read"}, {"u", "update"}, {"d", "delete"},
		} {
			if auth.Permitted(c.permissions, "api:"+col+":"+op.name) {
				letters += op.letter
			}
		}
		info.Permissions[col] = letters
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": 200, "result": info})
}
