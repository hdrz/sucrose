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

// guardedAPI is newAPI with a throttle on a clock the test moves.
func guardedAPI(t *testing.T) (http.Handler, *guard.Throttle, *time.Time) {
	t.Helper()
	clock := now
	th := guard.NewThrottle(func() time.Time { return clock })
	subs := subjects{auth.TokenHash(uploaderToken): {Name: "phone", Role: "uploader"}}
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

func TestWrongCredentialsAreDelayed(t *testing.T) {
	h, th, clock := guardedAPI(t)
	client := "192.0.2.1" // httptest's address
	counts := func(name string, wantCounted bool, do func() int, wantStatus int) {
		t.Helper()
		th.Succeed(client)
		if got := do(); got != wantStatus {
			t.Errorf("%s: %d, want %d", name, got, wantStatus)
		}
		if counted := th.Wait(client) > 0; counted != wantCounted {
			t.Errorf("%s: counted %v, want %v", name, counted, wantCounted)
		}
	}
	status := func(path, authorization string, headers ...string) func() int {
		return func() int {
			return send(t, h, "GET", path, "", "", append(headers, "Authorization: "+authorization)...).Code
		}
	}
	expired, _, _ := auth.SignJWT(key, uploaderToken, clock.Add(-9*time.Hour))
	forged, _, _ := auth.SignJWT([]byte("another key"), uploaderToken, *clock)

	counts("unknown access token", true, status("/api/v2/authorization/request/phone-ffffffffffffffff", ""), 401)
	counts("forged JWT", true, status("/api/v3/status", "Bearer "+forged), 401)
	counts("garbled JWT", true, status("/api/v3/entries", "Bearer abc.def.ghi"), 401)
	counts("AAPS's plain Bearer before its first login", false, status("/api/v3/status", "Bearer"), 401)
	counts("no credential", false, status("/api/v3/status", ""), 401)
	counts("expired JWT (renewed next)", false, status("/api/v3/status", "Bearer "+expired), 401)
	counts("wrong api-secret", true, status("/api/v1/entries.json", "", "api-secret: "+auth.SHA1Hex("nope")), 401)
	counts("v1 without api-secret", false, status("/api/v1/entries.json", ""), 401)
}

func TestWhileDelayedEvenTheRightTokenWaits(t *testing.T) {
	h, th, clock := guardedAPI(t)
	send(t, h, "GET", "/api/v2/authorization/request/phone-ffffffffffffffff", "", "")
	w := send(t, h, "GET", "/api/v2/authorization/request/"+uploaderToken, "", "")
	if w.Code != 429 || w.Header().Get("Retry-After") != "1" || jsonOf(t, w)["message"] != "Too many failed logins, try again in 1 s" {
		t.Errorf("while delayed: %d %v %s", w.Code, w.Header(), w.Body)
	}
	*clock = clock.Add(time.Second)
	if w := send(t, h, "GET", "/api/v2/authorization/request/"+uploaderToken, "", ""); w.Code != 200 {
		t.Errorf("after the delay: %d %s", w.Code, w.Body)
	}
	if th.Wait("192.0.2.1") != 0 {
		t.Error("a success must clear the address")
	}
}
