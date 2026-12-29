package auth

// API clients (AAPS, xDrip+): roles, permissions, access tokens and JWTs, as in
// Nightscout (docs/design.md, "Identity and permissions").

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

// roles maps each built-in role to its permissions (maintainer, 2026-12-27).
var roles = map[string][]string{
	// The master phone: everything, settings (client control) included.
	"uploader": {"*"},
	// AAPS or xDrip+ following: read everything, and use the client-control
	// mailbox in settings.
	"follower": {"api:*:read", "api:settings:*"},
}

// RoleNames lists the built-in roles, for help and error messages.
const RoleNames = "uploader, follower"

// RolePermissions returns the permissions of role; ok is false for an unknown role.
func RolePermissions(role string) (permissions []string, ok bool) {
	permissions, ok = roles[role] // reading a missing map key gives nil, false
	return permissions, ok
}

// Permitted reports whether any of the granted permissions covers want.
// Permissions are Shiro-style, parts separated by ':', e.g. "api:entries:read".
// A granted part "*" matches any part, and a granted permission shorter than
// want covers everything below it ("api:settings" covers "api:settings:create").
func Permitted(granted []string, want string) bool {
	wantParts := strings.Split(want, ":")
	for _, g := range granted {
		if covers(strings.Split(g, ":"), wantParts) {
			return true
		}
	}
	return false
}

func covers(granted, want []string) bool {
	for i, g := range granted {
		if i >= len(want) {
			// The grant is more specific than what is asked: only "*" parts may follow.
			if g != "*" {
				return false
			}
			continue
		}
		if g != "*" && g != want[i] {
			return false
		}
	}
	return true
}

// CheckSubjectName returns an error unless name is 1–30 letters, digits or
// underscores. The name starts the access token, which goes into URLs.
func CheckSubjectName(name string) error {
	ok := len(name) >= 1 && len(name) <= 30
	for _, c := range name { // c is a rune (a Unicode character), not a byte
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			ok = false
		}
	}
	if !ok {
		return fmt.Errorf("invalid API user name %q: use 1-30 letters, digits or _", name)
	}
	return nil
}

// NewAccessToken returns a new random access token for subject name, shaped
// like Nightscout's: the name in lower case (at most 10 characters), a dash,
// and 16 random hex digits (64 bits).
func NewAccessToken(name string) (string, error) {
	prefix := strings.ToLower(name)
	if len(prefix) > 10 {
		prefix = prefix[:10]
	}
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return prefix + "-" + hex.EncodeToString(random), nil
}

// TokenHash returns the SHA-256 hex of an access token: what the database keeps.
func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:]) // sum[:] turns the fixed array into a slice
}

// jwtLifetime is how long a JWT is valid, as in Nightscout.
const jwtLifetime = 8 * time.Hour

// jwtHeader is the fixed first part of every JWT sucrose issues: HMAC-SHA256.
var jwtHeader = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))

// jwtPayload is the JWT's middle part. The `json:"…"` tags after each field
// give its name in the JSON (encoding/json reads them).
type jwtPayload struct {
	AccessToken string `json:"accessToken"`
	Iat         int64  `json:"iat"` // issued at, Unix seconds
	Exp         int64  `json:"exp"` // expires at, Unix seconds
}

// SignJWT returns a JWT for accessToken, valid for 8 hours from now, signed with
// key, plus its issue and expiry times in Unix seconds.
func SignJWT(key []byte, accessToken string, now time.Time) (jwt string, iat, exp int64) {
	iat = now.Unix()
	exp = now.Add(jwtLifetime).Unix()
	payload, _ := json.Marshal(jwtPayload{AccessToken: accessToken, Iat: iat, Exp: exp})
	unsigned := jwtHeader + "." + base64.RawURLEncoding.EncodeToString(payload)
	return unsigned + "." + jwtSignature(key, unsigned), iat, exp
}

func jwtSignature(key []byte, unsigned string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(unsigned))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// ErrBadJWT is returned by VerifyJWT for a JWT it did not make (or garbled).
var ErrBadJWT = errors.New("bad JWT")

// ErrExpiredJWT is returned by VerifyJWT for a JWT it made that has expired.
// Unlike a bad one it is no sign of guessing: a client renews it then.
var ErrExpiredJWT = errors.New("expired JWT")

// VerifyJWT checks a JWT made by SignJWT with key and returns its access token.
// Only our own header is accepted, so a JWT claiming another algorithm (such as
// "none") never gets as far as its signature.
func VerifyJWT(key []byte, jwt string, now time.Time) (accessToken string, err error) {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 || parts[0] != jwtHeader {
		return "", ErrBadJWT
	}
	// hmac.Equal compares in constant time, so timing does not leak the signature.
	if !hmac.Equal([]byte(parts[2]), []byte(jwtSignature(key, parts[0]+"."+parts[1]))) {
		return "", ErrBadJWT
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", ErrBadJWT
	}
	var p jwtPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.AccessToken == "" {
		return "", ErrBadJWT
	}
	if now.Unix() >= p.Exp {
		return "", ErrExpiredJWT
	}
	return p.AccessToken, nil
}

// SHA1Hex is the lowercase SHA-1 hex of s: what xDrip+ sends as api-secret for
// the secret (or access token) in its URL.
func SHA1Hex(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// MinV1SecretLength is Nightscout's minimum API_SECRET length.
const MinV1SecretLength = 12

// WeakSecretBits: below this, Nightscout warns that the API_SECRET is weak.
const WeakSecretBits = 60

// CheckV1Secret refuses a v1 secret shorter than MinV1SecretLength characters.
func CheckV1Secret(secret string) error {
	if utf8.RuneCountInString(secret) < MinV1SecretLength {
		return fmt.Errorf("the secret needs at least %d characters", MinV1SecretLength)
	}
	return nil
}

// SecretEntropy estimates the strength of a secret in bits as Nightscout does
// (the fast-password-entropy package): length × log2 of the size of the
// character classes it uses (a-z 26, A-Z 26, 0-9 10, anything else 33),
// rounded.
func SecretEntropy(secret string) int {
	var lower, upper, digit, other bool
	n := 0
	for _, r := range secret { // range over a string gives runes (characters), not bytes
		n++
		switch {
		case r >= 'a' && r <= 'z':
			lower = true
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= '0' && r <= '9':
			digit = true
		default:
			other = true
		}
	}
	pool := 0
	if lower {
		pool += 26
	}
	if upper {
		pool += 26
	}
	if digit {
		pool += 10
	}
	if other {
		pool += 33
	}
	if pool == 0 {
		return 0
	}
	return int(math.Round(float64(n) * math.Log2(float64(pool))))
}
