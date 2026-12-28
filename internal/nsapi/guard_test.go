package nsapi_test

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"sucrose/internal/auth"
	"sucrose/internal/guard"
	"sucrose/internal/nsapi"
	"sucrose/internal/store"
)

const client = "192.0.2.1" // httptest's address

// guardedAPI is newAPI with a throttle on a clock the test moves.
func guardedAPI(t *testing.T) (http.Handler, *guard.Throttle, *time.Time) {
	t.Helper()
	clock := now
	th := guard.NewThrottle(func() time.Time { return clock })
	subs := subjects{
		auth.TokenHash(uploaderToken): {Name: "phone", Role: "uploader"},
		auth.TokenHash(followerToken): {Name: "xdrip", Role: "follower"},
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "sucrose.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h := nsapi.New(nsapi.Config{
		Subject: subs.byHash, SubjectBySHA1: subjects{}.byHash,
		V1Secret: func() (string, bool, error) { return "", false, nil },
		Docs:     st, JWTKey: key, Now: func() time.Time { return clock }, Guard: th,
	})
	return guard.Middleware(h, false), th, &clock
}

func TestWhatCountsAsAGuess(t *testing.T) {
	expired, _, _ := auth.SignJWT(key, uploaderToken, now.Add(-9*time.Hour))
	forged, _, _ := auth.SignJWT([]byte("another key"), uploaderToken, now)
	ghost, _, _ := auth.SignJWT(key, "ghost-0123456789abcdef", now) // our JWT, its subject deleted
	cases := []struct {
		name       string
		path, auth string
		header     string
		credential string // what the delay key is made from
		status     int
		counted    bool
	}{
		{"unknown access token", "/api/v2/authorization/request/phone-ffffffffffffffff", "", "", "phone-ffffffffffffffff", 401, true},
		{"forged JWT", "/api/v3/status", "Bearer " + forged, "", forged, 401, true},
		{"garbled JWT", "/api/v3/entries", "Bearer abc.def.ghi", "", "abc.def.ghi", 401, true},
		{"wrong api-secret", "/api/v1/entries.json", "", "api-secret: " + auth.SHA1Hex("nope"), "", 401, true},
		{"AAPS's plain Bearer before its first login", "/api/v3/status", "Bearer", "", "", 401, false},
		{"no credential", "/api/v3/status", "", "", "", 401, false},
		{"v1 without api-secret", "/api/v1/entries.json", "", "", "", 401, false},
		{"our expired JWT (renewed next)", "/api/v3/status", "Bearer " + expired, "", expired, 401, false},
		{"our JWT of a deleted subject", "/api/v3/status", "Bearer " + ghost, "", ghost, 401, false},
		{"renewing with our expired JWT", "/api/v2/authorization/request/" + expired, "", "", expired, 401, false},
	}
	for _, c := range cases {
		h, th, _ := guardedAPI(t)
		headers := []string{"Authorization: " + c.auth}
		if c.header != "" {
			headers = append(headers, c.header)
		}
		if got := send(t, h, "GET", c.path, "", "", headers...).Code; got != c.status {
			t.Errorf("%s: %d, want %d", c.name, got, c.status)
		}
		if counted := th.Wait(guard.APIKey(client, c.credential)) > 0; counted != c.counted {
			t.Errorf("%s: counted %v, want %v", c.name, counted, c.counted)
		}
	}
}

func TestWhileDelayedEvenTheRightTokenWaits(t *testing.T) {
	h, _, clock := guardedAPI(t)
	send(t, h, "GET", "/api/v2/authorization/request/phone-ffffffffffffffff", "", "")
	w := send(t, h, "GET", "/api/v2/authorization/request/"+uploaderToken, "", "")
	if w.Code != 429 || w.Header().Get("Retry-After") != "1" || jsonOf(t, w)["message"] != "Too many failed logins, try again in 1 s" {
		t.Errorf("while delayed: %d %v %s", w.Code, w.Header(), w.Body)
	}
	*clock = clock.Add(time.Second)
	if w := send(t, h, "GET", "/api/v2/authorization/request/"+uploaderToken, "", ""); w.Code != 200 {
		t.Errorf("after the delay: %d %s", w.Code, w.Body)
	}
}

func TestABrokenFollowerDoesNotBlockTheUploader(t *testing.T) {
	h, th, _ := guardedAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	for i := 0; i < 5; i++ { // a follower at home with a stale token, polling
		send(t, h, "GET", "/api/v2/authorization/request/xdrip-ffffffffffffffff", "", "")
		send(t, h, "GET", "/api/v1/entries.json", "", "", "api-secret: "+auth.SHA1Hex("stale"))
	}
	if th.Wait(guard.APIKey(client, "xdrip-ffffffffffffffff")) == 0 {
		t.Fatal("the follower's guesses were not delayed")
	}
	// The uploader on the same address: its JWT is ours (never delayed), and
	// renewing it with its own token is a different key.
	if w := send(t, h, "POST", "/api/v3/treatments", jwt, meal); w.Code != 201 {
		t.Errorf("upload with a JWT: %d %s", w.Code, w.Body)
	}
	if w := send(t, h, "GET", "/api/v2/authorization/request/"+uploaderToken, "", ""); w.Code != 200 {
		t.Errorf("renewing the uploader's JWT: %d %s", w.Code, w.Body)
	}
}
