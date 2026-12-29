package main_test

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// through sends a GET over the Unix socket as Caddy would, with the client's
// address and scheme in headers, and returns the response (body closed).
func through(t *testing.T, client *http.Client, path, clientAddr, proto, user, password string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", "http://sucrose"+path, nil)
	req.Header.Set("X-Forwarded-For", clientAddr)
	req.Header.Set("X-Forwarded-Proto", proto)
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func TestBehindCaddy(t *testing.T) {
	db := tempDB(t)
	runWithInput(t, "secret-one-1\n", "webuser", "add", "-db", db, "alice")
	runWithInput(t, "secret-bob-2\n", "webuser", "add", "-db", db, "bob")
	sock := filepath.Join(t.TempDir(), "s.sock")
	startServe(t, "-db", db, "-addr", "unix:"+sock)
	c := unixClient(sock)

	// HTTPS through Caddy: HSTS; every answer: noindex.
	resp := through(t, c, "/", "198.51.100.7", "https", "alice", "secret-one-1")
	if resp.StatusCode != 200 || resp.Header.Get("Strict-Transport-Security") != "max-age=31536000" ||
		resp.Header.Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Errorf("https: %d %v", resp.StatusCode, resp.Header)
	}
	if resp := through(t, c, "/robots.txt", "198.51.100.7", "http", "", ""); resp.StatusCode != 200 || resp.Header.Get("Strict-Transport-Security") != "" {
		t.Errorf("robots over http: %d %v", resp.StatusCode, resp.Header)
	}

	// The delay is per forwarded address: one guesser does not lock out another.
	if resp := through(t, c, "/", "203.0.113.9", "https", "bob", "wrong-password"); resp.StatusCode != 401 {
		t.Errorf("wrong password: %d", resp.StatusCode)
	}
	// Right after, a password not verified before waits: 401 with the login dialog and Retry-After.
	if resp := through(t, c, "/", "203.0.113.9", "https", "bob", "secret-bob-2"); resp.StatusCode != 401 ||
		resp.Header.Get("Retry-After") == "" || resp.Header.Get("WWW-Authenticate") == "" {
		t.Errorf("same address right after: %d %v", resp.StatusCode, resp.Header)
	}
	if resp := through(t, c, "/", "198.51.100.7", "https", "bob", "secret-bob-2"); resp.StatusCode != 200 {
		t.Errorf("another address: %d", resp.StatusCode)
	}
	// A login verified before (in the cache) is no guess: never delayed.
	if resp := through(t, c, "/", "203.0.113.9", "https", "alice", "secret-one-1"); resp.StatusCode != 200 {
		t.Errorf("a known login from the delayed address: %d", resp.StatusCode)
	}
}

func TestOnTCPTheForwardedHeadersAreNotBelieved(t *testing.T) {
	db := tempDB(t)
	runWithInput(t, "secret-one-1\n", "webuser", "add", "-db", db, "alice")
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	req, _ := http.NewRequest("GET", "http://"+s.addr+"/", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.SetBasicAuth("alice", "secret-one-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Strict-Transport-Security") != "" || !strings.Contains(resp.Header.Get("X-Robots-Tag"), "noindex") {
		t.Errorf("%d %v", resp.StatusCode, resp.Header)
	}
}
