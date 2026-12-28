package nsapi_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sucrose/internal/auth"
	"sucrose/internal/nsapi"
	"sucrose/internal/store"
)

const (
	v1Secret      = "Ch0c0late&Sugar"
	uploaderToken = "phone-0123456789abcdef"
	followerToken = "xdrip-fedcba9876543210"
)

var (
	key = []byte("0123456789abcdef0123456789abcdef")
	now = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
)

// subjects is a fake subject table keyed by token hash, as the store keeps it.
type subjects map[string]store.Subject

func (s subjects) byHash(hash string) (store.Subject, error) {
	sub, ok := s[hash]
	if !ok {
		return store.Subject{}, store.ErrNotFound
	}
	return sub, nil
}

// pushed records the changes the API hands to the push hub.
type pushed struct {
	mu     sync.Mutex
	events []string // "event collection identifier"
}

func (p *pushed) Publish(event, collection string, doc []byte, identifier string) {
	if doc != nil {
		var m map[string]any
		json.Unmarshal(doc, &m)
		identifier, _ = m["identifier"].(string)
	}
	p.mu.Lock()
	p.events = append(p.events, event+" "+collection+" "+identifier)
	p.mu.Unlock()
}

// lastPush is set by newAPI to the recorder of the newest API.
var lastPush *pushed

func newAPI(t *testing.T) (http.Handler, subjects) {
	t.Helper()
	lastPush = &pushed{}
	subs := subjects{
		auth.TokenHash(uploaderToken): {Name: "phone", Role: "uploader"},
		auth.TokenHash(followerToken): {Name: "xdrip", Role: "follower"},
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "sucrose.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	bySHA1 := subjects{
		auth.SHA1Hex(uploaderToken): {Name: "phone", Role: "uploader"},
		auth.SHA1Hex(followerToken): {Name: "xdrip", Role: "follower"},
	}
	h := nsapi.New(nsapi.Config{
		Subject:        subs.byHash,
		SubjectBySHA1:  bySHA1.byHash,
		V1Secret:       func() (string, bool, error) { return auth.SHA1Hex(v1Secret), true, nil },
		Docs:           st,
		Push:           lastPush,
		JWTKey:         key,
		Now:            func() time.Time { return now },
		StorageVersion: "3.51.0",
	})
	return h, subs
}

// call sends a GET with an optional "Authorization" header value and decodes the
// JSON answer.
func call(t *testing.T, h http.Handler, path, authorization string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	if authorization != "" {
		r.Header.Set("Authorization", authorization)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("GET %s: Content-Type = %q, want application/json", path, ct)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("GET %s: body %q is not JSON: %v", path, w.Body.String(), err)
	}
	return w.Code, body
}

// jwtFor gets a JWT for an access token the way AAPS does.
func jwtFor(t *testing.T, h http.Handler, accessToken string) string {
	t.Helper()
	code, body := call(t, h, "/api/v2/authorization/request/"+accessToken, "")
	if code != 200 {
		t.Fatalf("request JWT: %d %v", code, body)
	}
	return body["token"].(string)
}

func TestRequestJWT(t *testing.T) {
	h, _ := newAPI(t)
	code, body := call(t, h, "/api/v2/authorization/request/"+followerToken, "")
	if code != 200 {
		t.Fatalf("code = %d, body = %v", code, body)
	}
	if body["sub"] != "xdrip" || body["iat"] != float64(now.Unix()) || body["exp"] != float64(now.Add(8*time.Hour).Unix()) {
		t.Errorf("body = %v", body)
	}
	groups, _ := json.Marshal(body["permissionGroups"])
	if string(groups) != `[["api:*:read","api:settings:*"]]` {
		t.Errorf("permissionGroups = %s", groups)
	}
	got, err := auth.VerifyJWT(key, body["token"].(string), now)
	if err != nil || got != followerToken {
		t.Errorf("token carries %q, %v; want the access token", got, err)
	}
}

func TestRequestJWTWithAJWTRenewsIt(t *testing.T) {
	// Nightscout also accepts a valid JWT in place of the access token.
	h, _ := newAPI(t)
	code, body := call(t, h, "/api/v2/authorization/request/"+jwtFor(t, h, uploaderToken), "")
	if code != 200 || body["sub"] != "phone" {
		t.Errorf("code = %d, body = %v", code, body)
	}
}

func TestRequestJWTWithUnknownTokenIs401(t *testing.T) {
	h, _ := newAPI(t)
	code, body := call(t, h, "/api/v2/authorization/request/phone-0000000000000000", "")
	if code != 401 || body["message"] != "Unauthorized" || body["description"] != "Invalid/Missing" {
		t.Errorf("code = %d, body = %v", code, body)
	}
}

func TestVersionIsPublic(t *testing.T) {
	h, _ := newAPI(t)
	code, body := call(t, h, "/api/v3/version", "")
	if code != 200 || body["status"] != float64(200) {
		t.Fatalf("code = %d, body = %v", code, body)
	}
	result := body["result"].(map[string]any)
	storage, _ := json.Marshal(result["storage"])
	if result["version"] != "15.0.9" || result["apiVersion"] != "3.0.5" ||
		result["srvDate"] != float64(now.UnixMilli()) || result["server"] != "sucrose" ||
		string(storage) != `{"storage":"sqlite","version":"3.51.0"}` {
		t.Errorf("result = %v", result)
	}
}

func TestStatusListsAllSixCollections(t *testing.T) {
	h, _ := newAPI(t)
	cases := map[string]string{
		uploaderToken: `{"devicestatus":"crud","entries":"crud","food":"crud","profile":"crud","settings":"crud","treatments":"crud"}`,
		followerToken: `{"devicestatus":"r","entries":"r","food":"r","profile":"r","settings":"crud","treatments":"r"}`,
	}
	for token, want := range cases {
		code, body := call(t, h, "/api/v3/status", "Bearer "+jwtFor(t, h, token))
		if code != 200 {
			t.Fatalf("%s: code = %d, body = %v", token, code, body)
		}
		result := body["result"].(map[string]any)
		perms, _ := json.Marshal(result["apiPermissions"])
		if string(perms) != want {
			t.Errorf("%s: apiPermissions = %s, want %s", token, perms, want)
		}
		if result["version"] != "15.0.9" {
			t.Errorf("%s: status lacks the version fields: %v", token, result)
		}
	}
}

func TestStatusNeedsAValidJWT(t *testing.T) {
	h, subs := newAPI(t)
	jwt := jwtFor(t, h, uploaderToken)
	expired, _, _ := auth.SignJWT(key, uploaderToken, now.Add(-9*time.Hour))

	missing := "Missing or bad access token or JWT"
	bad := "Bad access token or JWT"
	cases := []struct{ name, header, message string }{
		{"no header", "", missing},
		{"Bearer without token (AAPS before its first login)", "Bearer", missing},
		{"access token instead of JWT", "Bearer " + uploaderToken, bad},
		{"expired JWT", "Bearer " + expired, bad},
		{"basic auth", "Basic YWxpY2U6c2VjcmV0", missing},
	}
	for _, c := range cases {
		code, body := call(t, h, "/api/v3/status", c.header)
		if code != 401 || body["status"] != float64(401) || body["message"] != c.message {
			t.Errorf("%s: code = %d, body = %v; want 401 %q", c.name, code, body, c.message)
		}
	}

	// A valid JWT of a subject deleted since: refused at once, not after 8 h.
	delete(subs, auth.TokenHash(uploaderToken))
	if code, body := call(t, h, "/api/v3/status", "Bearer "+jwt); code != 401 || body["message"] != bad {
		t.Errorf("deleted subject: code = %d, body = %v; want 401", code, body)
	}
}

func TestBearerIsCaseInsensitive(t *testing.T) {
	h, _ := newAPI(t)
	if code, body := call(t, h, "/api/v3/status", "bearer "+jwtFor(t, h, uploaderToken)); code != 200 {
		t.Errorf("code = %d, body = %v", code, body)
	}
}

func TestDebugCheck(t *testing.T) {
	h, _ := newAPI(t)
	follower := "Bearer " + jwtFor(t, h, followerToken)
	cases := []struct {
		permission, header string
		want               int
	}{
		{"api:settings:create", follower, 200},
		{"api:settings:update", follower, 200},
		{"api:treatments:create", follower, 401},
		{"api:settings:create", "", 401},
	}
	for _, c := range cases {
		code, body := call(t, h, "/api/v2/authorization/debug/check/"+c.permission, c.header)
		if code != c.want {
			t.Errorf("%s (%q): code = %d, body = %v; want %d", c.permission, c.header, code, body, c.want)
		}
		if c.want == 200 && body["check"] != true {
			t.Errorf("%s: body = %v, want check: true", c.permission, body)
		}
		if c.want == 401 && (body["message"] != "Unauthorized" || body["description"] != "Invalid/Missing") {
			t.Errorf("%s: body = %v", c.permission, body)
		}
	}
}

func TestStoreErrorIs500(t *testing.T) {
	h := nsapi.New(nsapi.Config{
		Subject: func(string) (store.Subject, error) { return store.Subject{}, errors.New("disk on fire") },
		JWTKey:  key,
		Now:     func() time.Time { return now },
	})
	code, body := call(t, h, "/api/v2/authorization/request/"+uploaderToken, "")
	if code != 500 || strings.Contains(body["message"].(string), "disk") {
		t.Errorf("code = %d, body = %v; want 500 without details", code, body)
	}
}
