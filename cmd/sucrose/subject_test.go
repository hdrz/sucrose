package main_test

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// addSubject runs "sucrose apiuser add" and returns the access token it prints
// on its last line.
func addSubject(t *testing.T, db, name, role string) string {
	t.Helper()
	code, stdout, stderr := runWithInput(t, "", "apiuser", "add", "-db", db, name, role)
	if code != 0 {
		t.Fatalf("apiuser add %s %s: exit %d, stdout %q, stderr %q", name, role, code, stdout, stderr)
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
		{"bad name", "my-phone follower", "invalid API user name"},
		{"duplicate", "phone follower", "already exists"},
	}
	for _, c := range cases {
		args := append([]string{"apiuser", "add", "-db", db}, strings.Fields(c.args)...)
		code, stdout, stderr := runWithInput(t, "", args...)
		if code != 1 || !strings.Contains(stderr, c.stderr) || stdout != "" {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 1 and %q", c.name, code, stdout, stderr, c.stderr)
		}
	}
}

func TestSubjectListShowsNamesAndRolesOnly(t *testing.T) {
	db := tempDB(t)
	if code, stdout, _ := runWithInput(t, "", "apiuser", "list", "-db", db); code != 0 || stdout != "no API users\n" {
		t.Errorf("empty list: exit %d, stdout %q", code, stdout)
	}
	phone := addSubject(t, db, "phone", "uploader")
	addSubject(t, db, "xdrip", "follower")

	code, stdout, _ := runWithInput(t, "", "apiuser", "list", "-db", db)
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

	code, stdout, stderr := runWithInput(t, "", "apiuser", "token", "-db", db, "phone")
	if code != 0 {
		t.Fatalf("apiuser token: exit %d, stderr %q", code, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	fresh := lines[len(lines)-1]
	if fresh == old || !strings.HasPrefix(fresh, "phone-") {
		t.Fatalf("new token = %q (old %q)", fresh, old)
	}
	if _, code := requestJWT(t, base, old); code != 401 {
		t.Errorf("old token: %d, want 401", code)
	}
	if _, code := requestJWT(t, base, fresh); code != 429 {
		t.Errorf("new token right after a wrong one: %d, want 429 (the address waits 1 s)", code)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, code := requestJWT(t, base, fresh); code != 200 {
		t.Errorf("new token: %d, want 200", code)
	}
	if code, _, stderr := runWithInput(t, "", "apiuser", "token", "-db", db, "nobody"); code != 1 || !strings.Contains(stderr, "not found") {
		t.Errorf("unknown subject: exit %d, stderr %q", code, stderr)
	}
}

func TestSubjectDeleteLocksOutItsJWTAtOnce(t *testing.T) {
	db := tempDB(t)
	token := addSubject(t, db, "phone", "uploader")
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	base := "http://" + s.addr
	jwt, _ := requestJWT(t, base, token)

	if code, stdout, stderr := runWithInput(t, "", "apiuser", "delete", "-db", db, "phone"); code != 0 || stdout != "API user phone deleted\n" {
		t.Fatalf("apiuser delete: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if code, _ := apiGet(t, base+"/api/v3/status", jwt); code != 401 {
		t.Errorf("JWT of a deleted subject: %d, want 401", code)
	}
	if code, _, stderr := runWithInput(t, "", "apiuser", "delete", "-db", db, "phone"); code != 1 || !strings.Contains(stderr, "not found") {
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

// apiSend makes a request with a JWT and a body, and returns the status and
// decoded answer.
func apiSend(t *testing.T, method, url, jwt, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	json.NewDecoder(resp.Body).Decode(&m)
	return resp.StatusCode, m
}

func TestFollowerSeesEditsAndDeletesInHistory(t *testing.T) {
	db := tempDB(t)
	phone := addSubject(t, db, "phone", "uploader")
	parent := addSubject(t, db, "parent", "follower")
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	base := "http://" + s.addr + "/api/v3"
	phoneJWT, _ := requestJWT(t, "http://"+s.addr, phone)
	parentJWT, _ := requestJWT(t, "http://"+s.addr, parent)

	code, created := apiSend(t, "POST", base+"/treatments", phoneJWT,
		`{"identifier":"t1","date":1766577600000,"utcOffset":60,"app":"AAPS","eventType":"Meal Bolus","carbs":45}`)
	if code != 201 {
		t.Fatalf("create: %d %v", code, created)
	}
	since := int64(created["lastModified"].(float64))

	if code, body := apiSend(t, "PATCH", base+"/treatments/t1", phoneJWT, `{"identifier":"t1","app":"AAPS","eventType":"Meal Bolus","carbs":50}`); code != 200 {
		t.Fatalf("patch: %d %v", code, body)
	}
	_, history := apiGet(t, base+"/treatments/history/"+strconv.FormatInt(since, 10), parentJWT)
	list, _ := history["result"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["carbs"] != float64(50) {
		t.Fatalf("history after patch: %v", history)
	}
	since = int64(list[0].(map[string]any)["srvModified"].(float64))

	if code, body := apiSend(t, "DELETE", base+"/treatments/t1", phoneJWT, ""); code != 200 {
		t.Fatalf("delete: %d %v", code, body)
	}
	_, history = apiGet(t, base+"/treatments/history/"+strconv.FormatInt(since, 10), parentJWT)
	list, _ = history["result"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["isValid"] != false {
		t.Errorf("history after delete: %v", history)
	}
	if code, _ := apiSend(t, "DELETE", base+"/treatments/t1", parentJWT, ""); code != 403 {
		t.Errorf("follower delete: %d", code)
	}
}

// v1Get sends a v1 GET with an api-secret header and decodes the list.
func v1Get(t *testing.T, url, apiSecret string) (int, []map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if apiSecret != "" {
		req.Header.Set("api-secret", apiSecret)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list []map[string]any
	json.NewDecoder(resp.Body).Decode(&list)
	return resp.StatusCode, list
}

func sha1Hex(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestXDripFollowsWithATokenOrTheSecret(t *testing.T) {
	db := tempDB(t)
	phone := addSubject(t, db, "phone", "uploader")
	parent := addSubject(t, db, "parent", "follower")
	if code, _, stderr := runWithInput(t, "Ch0c0late&Sugar\n", "set-secret", "-db", db); code != 0 {
		t.Fatalf("set-secret: %d %s", code, stderr)
	}
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	base := "http://" + s.addr
	phoneJWT, _ := requestJWT(t, base, phone)

	date := strconv.FormatInt(time.Now().Add(-5*time.Minute).UnixMilli(), 10)
	if code, body := apiSend(t, "POST", base+"/api/v3/entries", phoneJWT,
		`{"date":`+date+`,"utcOffset":60,"app":"AAPS","device":"AndroidAPS-DexcomG6","type":"sgv","sgv":123,"direction":"Flat"}`); code != 201 {
		t.Fatalf("upload: %d %v", code, body)
	}

	// xDrip+ sends the SHA-1 of what is before the @ in its URL: a token or the secret.
	since := strconv.FormatInt(time.Now().Add(-time.Hour).UnixMilli(), 10)
	for name, secret := range map[string]string{"follower token": parent, "v1 secret": "Ch0c0late&Sugar"} {
		code, list := v1Get(t, base+"/api/v1/entries.json?count=2880&find[date][$gt]="+since+"&rr=1", sha1Hex(secret))
		if code != 200 || len(list) != 1 || list[0]["sgv"] != float64(123) || list[0]["_id"] == nil {
			t.Errorf("%s: %d %v", name, code, list)
		}
	}
	if code, _ := v1Get(t, base+"/api/v1/entries.json", ""); code != 401 {
		t.Errorf("no api-secret: %d", code)
	}
	runWithInput(t, "", "clear-secret", "-db", db)
	if code, _ := v1Get(t, base+"/api/v1/entries.json", sha1Hex("Ch0c0late&Sugar")); code != 401 {
		t.Errorf("after clear-secret: %d", code)
	}
}
