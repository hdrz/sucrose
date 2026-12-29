package auth_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"sucrose/internal/auth"
)

func TestHashPasswordNeedsTenCharacters(t *testing.T) {
	if _, err := auth.HashPassword("123456789"); !errors.Is(err, auth.ErrPasswordTooShort) {
		t.Errorf("9 characters: err = %v, want ErrPasswordTooShort", err)
	}
	// Characters, not bytes: ten two-byte letters are fine, five are not.
	if _, err := auth.HashPassword("ééééé"); !errors.Is(err, auth.ErrPasswordTooShort) {
		t.Errorf("5 non-ASCII characters: err = %v, want ErrPasswordTooShort", err)
	}
	if _, err := auth.HashPassword("éééééééééé"); err != nil {
		t.Errorf("10 non-ASCII characters: err = %v, want nil", err)
	}
}

// users is a fake user table for Logins.
type users map[string]string // name → bcrypt hash

func (u users) lookup(name string) (string, error) {
	hash, ok := u[name]
	if !ok {
		return "", errors.New("not found")
	}
	return hash, nil
}

func mustHash(t *testing.T, password string) string {
	t.Helper()
	hash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

// login asks l who is logged in for a request with the given basic-auth
// credentials; an empty name means no Authorization header.
func login(l *auth.Logins, name, password string) string {
	r := httptest.NewRequest("GET", "/", nil)
	if name != "" {
		r.SetBasicAuth(name, password)
	}
	return l.User(r)
}

func TestLoginsAcceptOnlyTheRightPassword(t *testing.T) {
	u := users{"alice": mustHash(t, "secret-one-1")}
	l := auth.NewLogins(u.lookup)

	cases := []struct{ name, password, want string }{
		{"alice", "secret-one-1", "alice"},
		{"alice", "secret-one-1", "alice"}, // again: now from the cache
		{"alice", "wrong-pw", ""},
		{"bob", "secret-one-1", ""},
		{"", "", ""}, // no Authorization header
	}
	for _, c := range cases {
		if got := login(l, c.name, c.password); got != c.want {
			t.Errorf("login(%q, %q) = %q, want %q", c.name, c.password, got, c.want)
		}
	}
}

func TestLoginsSeePasswordChangeAndDeletionAtOnce(t *testing.T) {
	u := users{"alice": mustHash(t, "old-password")}
	l := auth.NewLogins(u.lookup)
	if got := login(l, "alice", "old-password"); got != "alice" {
		t.Fatalf("first login = %q, want alice", got)
	}

	u["alice"] = mustHash(t, "new-password") // as "sucrose webuser add" would, from another process
	if got := login(l, "alice", "old-password"); got != "" {
		t.Errorf("old password after change = %q, want rejected", got)
	}
	if got := login(l, "alice", "new-password"); got != "alice" {
		t.Errorf("new password = %q, want alice", got)
	}

	delete(u, "alice")
	if got := login(l, "alice", "new-password"); got != "" {
		t.Errorf("deleted user = %q, want rejected", got)
	}
}

func TestLoginsStillWorkAfterCacheExpiry(t *testing.T) {
	u := users{"alice": mustHash(t, "secret-one-1")}
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	l := auth.NewLogins(u.lookup)
	l.Now = func() time.Time { return now }

	login(l, "alice", "secret-one-1")
	now = now.Add(11 * time.Minute)
	if got := login(l, "alice", "secret-one-1"); got != "alice" {
		t.Errorf("after expiry = %q, want alice (checked with bcrypt again)", got)
	}
}

func TestKnownMeansVerifiedRecently(t *testing.T) {
	u := users{"alice": mustHash(t, "secret-one-1")}
	l := auth.NewLogins(u.lookup)
	req := func(pw string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.SetBasicAuth("alice", pw)
		return r
	}
	if l.Known(req("secret-one-1")) {
		t.Error("known before any login")
	}
	l.User(req("secret-one-1"))
	if !l.Known(req("secret-one-1")) || l.Known(req("wrong-password")) {
		t.Error("after the login: the right password must be known, a wrong one not")
	}
}
