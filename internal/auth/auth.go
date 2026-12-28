// Package auth decides who a request comes from: web-page users with basic auth
// (this file) and API clients with access tokens and JWTs (api.go). The v1
// secret follows in a later PR.
// It contains no SQL; the user table is reached through a lookup function.
package auth

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

// MinPasswordLength is the shortest password accepted, in characters
// (maintainer, 2026-12-28: 10, with a warning below 60 bits; see SecretEntropy).
const MinPasswordLength = 10

// ErrPasswordTooShort is returned by HashPassword for a password shorter than
// MinPasswordLength characters.
var ErrPasswordTooShort = errors.New("password must have at least 10 characters")

// HashPassword returns the bcrypt hash of password.
func HashPassword(password string) (string, error) {
	if utf8.RuneCountInString(password) < MinPasswordLength {
		return "", ErrPasswordTooShort
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(hash), err
}

// cacheTTL is how long a verified login is remembered (docs/design.md).
const cacheTTL = 10 * time.Minute

// dummyHash is compared against when the user does not exist, so an unknown name
// takes as long to reject as a wrong password (no hint which names exist).
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("no such user"), bcrypt.DefaultCost)

// Logins checks basic-auth credentials against the user table.
//
// A bcrypt check costs ~50–80 ms and browsers send the password with every
// request, so verified logins are remembered for 10 minutes. The cache key is a
// SHA-256 of name, password and the stored hash: the stored hash is read on
// every request, so a password change or deletion (made by the CLI, a separate
// process) makes the old entry useless at once.
type Logins struct {
	lookup func(name string) (hash string, err error)

	// Now returns the current time; tests may replace it.
	Now func() time.Time

	// net/http serves requests in parallel goroutines, so the map is shared:
	// mu (a mutex, a lock) makes sure only one goroutine touches it at a time.
	mu       sync.Mutex
	verified map[[32]byte]time.Time // cache key → expiry
}

// NewLogins returns a Logins that reads users' bcrypt hashes with lookup, which
// returns an error for an unknown user.
func NewLogins(lookup func(name string) (string, error)) *Logins {
	return &Logins{lookup: lookup, Now: time.Now, verified: map[[32]byte]time.Time{}}
}

// User returns the name of the logged-in user, or "" when the request carries no
// credentials or wrong ones. It has the shape app.Config.User expects.
func (l *Logins) User(r *http.Request) string {
	name, password, ok := r.BasicAuth()
	if !ok || name == "" {
		return ""
	}
	hash, err := l.lookup(name)
	if err != nil {
		bcrypt.CompareHashAndPassword(dummyHash, []byte(password)) // equal timing, see dummyHash
		return ""
	}

	key := sha256.Sum256([]byte(name + "\x00" + password + "\x00" + hash))
	now := l.Now()
	if l.isVerified(key, now) {
		return name
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return ""
	}
	l.remember(key, now)
	return name
}

// Known tells whether the request's credentials were verified recently (they
// are in the cache), so checking them again is no guess. It does no bcrypt.
func (l *Logins) Known(r *http.Request) bool {
	name, password, ok := r.BasicAuth()
	if !ok || name == "" {
		return false
	}
	hash, err := l.lookup(name)
	if err != nil {
		return false
	}
	return l.isVerified(sha256.Sum256([]byte(name+"\x00"+password+"\x00"+hash)), l.Now())
}

func (l *Logins) isVerified(key [32]byte, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock() // unlock when this function returns
	expiry, ok := l.verified[key]
	return ok && now.Before(expiry)
}

// remember stores a verified login and drops expired ones, so the map stays as
// small as the number of recently active logins. Wrong passwords are never
// stored, so failed attempts cannot grow it.
func (l *Logins) remember(key [32]byte, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, expiry := range l.verified {
		if !now.Before(expiry) {
			delete(l.verified, k)
		}
	}
	l.verified[key] = now.Add(cacheTTL)
}
