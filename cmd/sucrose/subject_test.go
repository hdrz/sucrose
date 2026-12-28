package main_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// addSubject runs "sucrose subject add" and returns the access token it prints
// on its last line.
func addSubject(t *testing.T, db, name, role string) string {
	t.Helper()
	code, stdout, stderr := runWithInput(t, "", "subject", "add", "-db", db, name, role)
	if code != 0 {
		t.Fatalf("subject add %s %s: exit %d, stdout %q, stderr %q", name, role, code, stdout, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	return lines[len(lines)-1]
}

// apiGet sends a GET with an optional bearer JWT and returns the status code and
// decoded JSON body.
func apiGet(t *testing.T, url, jwt string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if jwt != "" {
		req.Header.Set("Authorization", "Bearer "+jwt)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

// requestJWT exchanges an access token for a JWT; it returns "" and the status
// code when the server refuses.
func requestJWT(t *testing.T, base, token string) (string, int) {
	t.Helper()
	code, body := apiGet(t, base+"/api/v2/authorization/request/"+token, "")
	jwt, _ := body["token"].(string)
	return jwt, code
}

func TestSubjectAddThenUseTheAPI(t *testing.T) {
	db := tempDB(t)
	token := addSubject(t, db, "phone", "uploader")
	if !strings.HasPrefix(token, "phone-") || len(token) != len("phone-")+16 {
		t.Fatalf("token = %q, want phone-<16 hex>", token)
	}

	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	base := "http://" + s.addr
	jwt, code := requestJWT(t, base, token)
	if code != 200 || jwt == "" {
		t.Fatalf("request JWT: %d", code)
	}
	code, body := apiGet(t, base+"/api/v3/status", jwt)
	perms, _ := body["result"].(map[string]any)["apiPermissions"].(map[string]any)
	if code != 200 || perms["entries"] != "crud" {
		t.Errorf("status: %d %v", code, body)
	}
	if code, _ := apiGet(t, base+"/api/v3/version", ""); code != 200 {
		t.Errorf("version: %d, want 200 without a JWT", code)
	}
	if code, _ := apiGet(t, base+"/", jwt); code != http.StatusUnauthorized {
		t.Errorf("web page with a JWT: %d, want 401 (pages need a web user)", code)
	}
}

func TestJWTStillValidAfterRestart(t *testing.T) {
	db := tempDB(t)
	token := addSubject(t, db, "phone", "uploader")
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	jwt, _ := requestJWT(t, "http://"+s.addr, token)
	s.stop(t)

	s = startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	if code, body := apiGet(t, "http://"+s.addr+"/api/v3/status", jwt); code != 200 {
		t.Errorf("JWT from before the restart: %d %v, want 200 (the key is kept)", code, body)
	}
}

func TestSubjectAddRefusesBadInput(t *testing.T) {
	db := tempDB(t)
	addSubject(t, db, "phone", "uploader")
	cases := []struct{ name, args, stderr string }{
		{"unknown role", "xdrip admin", "uploader, follower"},
		{"bad name", "my-phone follower", "invalid subject name"},
		{"duplicate", "phone follower", "already exists"},
	}
	for _, c := range cases {
		args := append([]string{"subject", "add", "-db", db}, strings.Fields(c.args)...)
		code, stdout, stderr := runWithInput(t, "", args...)
		if code != 1 || !strings.Contains(stderr, c.stderr) || stdout != "" {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 1 and %q", c.name, code, stdout, stderr, c.stderr)
		}
	}
}

func TestSubjectListShowsNamesAndRolesOnly(t *testing.T) {
	db := tempDB(t)
	if code, stdout, _ := runWithInput(t, "", "subject", "list", "-db", db); code != 0 || stdout != "no subjects\n" {
		t.Errorf("empty list: exit %d, stdout %q", code, stdout)
	}
	phone := addSubject(t, db, "phone", "uploader")
	addSubject(t, db, "xdrip", "follower")

	code, stdout, _ := runWithInput(t, "", "subject", "list", "-db", db)
	if code != 0 || stdout != "phone\tuploader\nxdrip\tfollower\n" {
		t.Errorf("list: exit %d, stdout %q", code, stdout)
	}
	if strings.Contains(stdout, phone) {
		t.Error("list shows a token")
	}
}

func TestSubjectTokenReplacesTheOldToken(t *testing.T) {
	db := tempDB(t)
	old := addSubject(t, db, "phone", "uploader")
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	base := "http://" + s.addr

	code, stdout, stderr := runWithInput(t, "", "subject", "token", "-db", db, "phone")
	if code != 0 {
		t.Fatalf("subject token: exit %d, stderr %q", code, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	fresh := lines[len(lines)-1]
	if fresh == old || !strings.HasPrefix(fresh, "phone-") {
		t.Fatalf("new token = %q (old %q)", fresh, old)
	}
	if _, code := requestJWT(t, base, old); code != 401 {
		t.Errorf("old token: %d, want 401", code)
	}
	if _, code := requestJWT(t, base, fresh); code != 200 {
		t.Errorf("new token: %d, want 200", code)
	}
	if code, _, stderr := runWithInput(t, "", "subject", "token", "-db", db, "nobody"); code != 1 || !strings.Contains(stderr, "not found") {
		t.Errorf("unknown subject: exit %d, stderr %q", code, stderr)
	}
}

func TestSubjectDeleteLocksOutItsJWTAtOnce(t *testing.T) {
	db := tempDB(t)
	token := addSubject(t, db, "phone", "uploader")
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	base := "http://" + s.addr
	jwt, _ := requestJWT(t, base, token)

	if code, stdout, stderr := runWithInput(t, "", "subject", "delete", "-db", db, "phone"); code != 0 || stdout != "subject phone deleted\n" {
		t.Fatalf("subject delete: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if code, _ := apiGet(t, base+"/api/v3/status", jwt); code != 401 {
		t.Errorf("JWT of a deleted subject: %d, want 401", code)
	}
	if code, _, stderr := runWithInput(t, "", "subject", "delete", "-db", db, "phone"); code != 1 || !strings.Contains(stderr, "not found") {
		t.Errorf("second delete: exit %d, stderr %q", code, stderr)
	}
}

func TestFollowerReadsAndUsesSettingsOnly(t *testing.T) {
	db := tempDB(t)
	token := addSubject(t, db, "parent", "follower")
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	base := "http://" + s.addr
	jwt, code := requestJWT(t, base, token)
	if code != 200 {
		t.Fatalf("request JWT: %d", code)
	}

	code, body := apiGet(t, base+"/api/v3/status", jwt)
	perms, _ := body["result"].(map[string]any)["apiPermissions"].(map[string]any)
	if code != 200 || perms["entries"] != "r" || perms["treatments"] != "r" || perms["settings"] != "crud" {
		t.Errorf("status: %d %v; want r everywhere, crud on settings", code, body)
	}

	cases := map[string]int{
		"api:settings:create":   200,
		"api:settings:update":   200,
		"api:treatments:create": 401,
		"api:entries:delete":    401,
	}
	for perm, want := range cases {
		if code, _ := apiGet(t, base+"/api/v2/authorization/debug/check/"+perm, jwt); code != want {
			t.Errorf("debug/check %s: %d, want %d", perm, code, want)
		}
	}
}

func TestUploadThenFollowerReads(t *testing.T) {
	db := tempDB(t)
	phone := addSubject(t, db, "phone", "uploader")
	parent := addSubject(t, db, "parent", "follower")
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	base := "http://" + s.addr
	phoneJWT, _ := requestJWT(t, base, phone)
	parentJWT, _ := requestJWT(t, base, parent)

	entry := `{"date":1766577600000,"utcOffset":60,"app":"AAPS","device":"AndroidAPS-DexcomG6","type":"sgv","sgv":123,"direction":"Flat"}`
	req, _ := http.NewRequest("POST", base+"/api/v3/entries", strings.NewReader(entry))
	req.Header.Set("Authorization", "Bearer "+phoneJWT)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var created map[string]any
	json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	if resp.StatusCode != 201 || created["identifier"] != "1252dfee-973a-5eda-8b1a-bcbb2f983af7" {
		t.Fatalf("create: %d %v", resp.StatusCode, created)
	}

	code, body := apiGet(t, base+"/api/v3/entries/1252dfee-973a-5eda-8b1a-bcbb2f983af7", parentJWT)
	result, _ := body["result"].(map[string]any)
	if code != 200 || result["sgv"] != float64(123) || result["subject"] != "phone" {
		t.Errorf("follower read: %d %v", code, body)
	}

	// The search AAPS makes for new glucose values.
	code, body = apiGet(t, base+"/api/v3/entries?sort=date&date$gt=1766577500000&limit=10&fields=sgv,date", parentJWT)
	list, _ := body["result"].([]any)
	if code != 200 || len(list) != 1 {
		t.Fatalf("follower search: %d %v", code, body)
	}
	if got, _ := json.Marshal(list[0]); string(got) != `{"date":1766577600000,"sgv":123}` {
		t.Errorf("follower search result: %s", got)
	}
}
