package main_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"sucrose/internal/store"
)

// binary is the path of the sucrose binary built once for all tests in TestMain.
var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "sucrose-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binary = filepath.Join(dir, "sucrose")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build failed:", err)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// server is a running "sucrose serve" process.
type server struct {
	cmd  *exec.Cmd
	addr string // what the server printed after "listening on "
}

// startServe runs "sucrose serve" with args and waits for its first stdout line,
// "listening on ADDR". The process is stopped when the test ends.
func startServe(t *testing.T, args ...string) *server {
	t.Helper()
	cmd := exec.Command(binary, append([]string{"serve"}, args...)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("reading first line: %v", err)
	}
	addr, ok := strings.CutPrefix(strings.TrimSpace(line), "listening on ")
	if !ok {
		t.Fatalf("first line = %q, want \"listening on ADDR\"", line)
	}
	return &server{cmd: cmd, addr: addr}
}

// stop sends SIGTERM and returns the exit code.
func (s *server) stop(t *testing.T) int {
	t.Helper()
	if err := s.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.cmd.Wait() }()
	select {
	case <-done:
		return s.cmd.ProcessState.ExitCode()
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop within 5 s of SIGTERM")
		return -1
	}
}

// get fetches path from the server and returns status code and body.
func get(t *testing.T, client *http.Client, url string) (int, string) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestServeOnTCPWithDevUser(t *testing.T) {
	s := startServe(t, "-db", tempDB(t), "-addr", "127.0.0.1:0", "-dev-user", "alice")

	code, body := get(t, http.DefaultClient, "http://"+s.addr+"/")
	if code != http.StatusOK || !strings.Contains(body, "alice") {
		t.Fatalf("GET / = %d %q, want 200 with the dev user", code, body)
	}

	if exit := s.stop(t); exit != 0 {
		t.Errorf("exit code after SIGTERM = %d, want 0", exit)
	}
}

func TestServeWithoutDevUserAsksForLogin(t *testing.T) {
	s := startServe(t, "-db", tempDB(t), "-addr", "127.0.0.1:0")

	code, _ := get(t, http.DefaultClient, "http://"+s.addr+"/")
	if code != http.StatusUnauthorized {
		t.Fatalf("GET / = %d, want 401", code)
	}
}

// runSucrose runs the binary to completion and returns its exit code and stderr.
func runSucrose(t *testing.T, args ...string) (int, string) {
	t.Helper()
	code, _, stderr := runWithInput(t, "", args...)
	return code, stderr
}

// runWithInput runs the binary with stdin as its standard input and returns its
// exit code, stdout and stderr.
func runWithInput(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	done := make(chan struct{})
	go func() { cmd.Run(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("sucrose %v did not exit", args)
	}
	return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
}

// tempDB returns the path of a not-yet-existing database file in a temp directory.
// tempDB returns the path of a new, empty database (the commands other than
// serve need one that exists).
func tempDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sucrose.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	return path
}

func TestServeCreatesTheDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new.db")
	startServe(t, "-db", path, "-addr", "127.0.0.1:0")
	if _, err := os.Stat(path); err != nil {
		t.Errorf("serve did not create %s: %v", path, err)
	}
}

// A mistyped path must not make a new, empty database that the server never
// reads (a token added there would not work; a backup of it would be empty).
func TestCommandsRefuseAMissingDatabase(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "typo.db")
	for _, args := range [][]string{
		{"webuser", "add", "-db", missing, "alice"},
		{"webuser", "delete", "-db", missing, "alice"},
		{"apiuser", "add", "-db", missing, "phone", "uploader"},
		{"apiuser", "list", "-db", missing},
		{"apiuser", "token", "-db", missing, "phone"},
		{"apiuser", "delete", "-db", missing, "phone"},
		{"set-secret", "-db", missing},
		{"clear-secret", "-db", missing},
		{"backup", "-db", missing, "-dir", filepath.Join(dir, "backups")},
		{"prune", "-db", missing},
	} {
		code, _, stderr := runWithInput(t, "a-long-enough-password\n", args...)
		if code != 1 || !strings.Contains(stderr, "no database at "+missing) {
			t.Errorf("sucrose %v: exit %d, %q; want exit 1 and \"no database at …\"", args, code, stderr)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Fatalf("sucrose %v left %d files behind", args, len(entries))
		}
	}
}

func TestMissingOrUnknownCommandShowsUsage(t *testing.T) {
	for _, args := range [][]string{{}, {"frobnicate"}} {
		code, stderr := runSucrose(t, args...)
		if code != 2 || !strings.Contains(stderr, "usage: sucrose") {
			t.Errorf("sucrose %v: exit %d, stderr %q; want exit 2 with usage", args, code, stderr)
		}
	}
}

func TestServeRefusesNonLoopbackAddress(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", ":0", "192.0.2.1:8080", "example.org:80"} {
		code, stderr := runSucrose(t, "serve", "-db", tempDB(t), "-addr", addr)
		if code == 0 || !strings.Contains(stderr, "loopback") {
			t.Errorf("serve -addr %s: exit %d, stderr %q; want failure mentioning loopback", addr, code, stderr)
		}
	}
}

func TestServeOnUnixSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "sucrose.sock")
	s := startServe(t, "-db", tempDB(t), "-addr", "unix:"+sock, "-dev-user", "alice")

	if s.addr != sock {
		t.Errorf("listening on %q, want %q", s.addr, sock)
	}
	info, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o660 {
		t.Errorf("socket mode = %o, want 660 (owner and group only)", perm)
	}

	code, body := get(t, unixClient(sock), "http://sucrose/")
	if code != http.StatusOK || !strings.Contains(body, "alice") {
		t.Fatalf("GET / over socket = %d %q, want 200 with the dev user", code, body)
	}

	if exit := s.stop(t); exit != 0 {
		t.Errorf("exit code after SIGTERM = %d, want 0", exit)
	}
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Errorf("socket file still exists after exit (err = %v)", err)
	}
}

func TestServeReplacesStaleSocketFile(t *testing.T) {
	// A crash (or kill -9) leaves the socket file behind; the next start must not fail.
	sock := filepath.Join(t.TempDir(), "sucrose.sock")
	stale, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close() // the file stays, nobody listens

	s := startServe(t, "-db", tempDB(t), "-addr", "unix:"+sock, "-dev-user", "alice")
	if code, _ := get(t, unixClient(sock), "http://sucrose/"); code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", code)
	}
	s.stop(t)
}

func TestServeRefusesToRemoveNonSocketFile(t *testing.T) {
	// A typo in -addr must never delete an ordinary file.
	path := filepath.Join(t.TempDir(), "important.db")
	if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, _ := runSucrose(t, "serve", "-db", tempDB(t), "-addr", "unix:"+path)
	if code == 0 {
		t.Error("serve on an ordinary file succeeded, want failure")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "data" {
		t.Errorf("ordinary file was changed or removed: %q, %v", data, err)
	}
}

// unixClient returns an HTTP client that connects to the Unix socket at path,
// whatever host name the URL contains.
func unixClient(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}}
}

func TestServeRequiresDB(t *testing.T) {
	code, stderr := runSucrose(t, "serve", "-addr", "127.0.0.1:0")
	if code != 2 || !strings.Contains(stderr, "-db") {
		t.Errorf("serve without -db: exit %d, stderr %q; want exit 2 mentioning -db", code, stderr)
	}
}

// getAs fetches url with basic-auth credentials.
func getAs(t *testing.T, url, name, password string) int {
	t.Helper()
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(name, password)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestUserAddThenLogIn(t *testing.T) {
	db := tempDB(t)
	code, stdout, stderr := runWithInput(t, "secret-one-1\n", "webuser", "add", "-db", db, "alice")
	if code != 0 || !strings.Contains(stdout, "added") {
		t.Fatalf("webuser add: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	url := "http://" + s.addr + "/"
	if got := getAs(t, url, "alice", "secret-one-1"); got != http.StatusOK {
		t.Errorf("right password: %d, want 200", got)
	}
	if got := getAs(t, url, "alice", "wrong-pw"); got != http.StatusUnauthorized {
		t.Errorf("wrong password: %d, want 401", got)
	}
}

func TestUserAddWarnsOfAWeakPassword(t *testing.T) {
	code, _, stderr := runWithInput(t, "aaaaaaaaaa\n", "webuser", "add", "-db", tempDB(t), "alice")
	if code != 0 || !strings.Contains(stderr, "weak") {
		t.Errorf("weak password: exit %d, stderr %q; want a warning", code, stderr)
	}
	code, _, stderr = runWithInput(t, "Ch0c0late&Sugar\n", "webuser", "add", "-db", tempDB(t), "alice")
	if code != 0 || stderr != "" {
		t.Errorf("strong password: exit %d, stderr %q", code, stderr)
	}
}

func TestUserAddRefusesShortPassword(t *testing.T) {
	code, _, stderr := runWithInput(t, "12345\n", "webuser", "add", "-db", tempDB(t), "alice")
	if code != 1 || !strings.Contains(stderr, "10 characters") {
		t.Errorf("short password: exit %d, stderr %q; want exit 1 mentioning 10 characters", code, stderr)
	}
}

func TestUserAddAgainChangesPassword(t *testing.T) {
	db := tempDB(t)
	runWithInput(t, "secret-one-1\n", "webuser", "add", "-db", db, "alice")
	code, stdout, _ := runWithInput(t, "secret-two-2\n", "webuser", "add", "-db", db, "alice")
	if code != 0 || !strings.Contains(stdout, "password changed") {
		t.Fatalf("second webuser add: exit %d, stdout %q; want password changed", code, stdout)
	}

	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	url := "http://" + s.addr + "/"
	if got := getAs(t, url, "alice", "secret-one-1"); got != http.StatusUnauthorized {
		t.Errorf("old password: %d, want 401", got)
	}
	time.Sleep(1100 * time.Millisecond) // the wrong password delays this address by 1 s
	if got := getAs(t, url, "alice", "secret-two-2"); got != http.StatusOK {
		t.Errorf("new password: %d, want 200", got)
	}
}

func TestUserDelete(t *testing.T) {
	db := tempDB(t)
	runWithInput(t, "secret-one-1\n", "webuser", "add", "-db", db, "alice")
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	url := "http://" + s.addr + "/"
	getAs(t, url, "alice", "secret-one-1") // now in the login cache

	if code, _, stderr := runWithInput(t, "", "webuser", "delete", "-db", db, "alice"); code != 0 {
		t.Fatalf("user delete: exit %d, stderr %q", code, stderr)
	}
	if got := getAs(t, url, "alice", "secret-one-1"); got != http.StatusUnauthorized {
		t.Errorf("deleted user on the running server: %d, want 401", got)
	}
	if code, _, stderr := runWithInput(t, "", "webuser", "delete", "-db", db, "alice"); code != 1 || !strings.Contains(stderr, "not found") {
		t.Errorf("deleting again: exit %d, stderr %q; want exit 1, not found", code, stderr)
	}
}

func TestServeClosesDatabaseOnSIGTERM(t *testing.T) {
	// Until the database is closed, changes may sit only in the -wal side file
	// (SQLite WAL mode). A clean close checkpoints and removes it.
	db := tempDB(t)
	runWithInput(t, "secret-one-1\n", "webuser", "add", "-db", db, "alice")
	s := startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	getAs(t, "http://"+s.addr+"/", "alice", "secret-one-1")

	if exit := s.stop(t); exit != 0 {
		t.Fatalf("exit code = %d, want 0", exit)
	}
	if info, err := os.Stat(db + "-wal"); err == nil && info.Size() > 0 {
		t.Errorf("%s-wal still has %d bytes after shutdown", db, info.Size())
	}
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"help"}} {
		code, stdout, stderr := runWithInput(t, "", args...)
		out := stdout + stderr
		if code != 0 || !strings.Contains(out, "apiuser add") || !strings.Contains(out, "remove a web login") ||
			!strings.Contains(out, `"sucrose COMMAND -h"`) {
			t.Errorf("sucrose %v: exit %d, %q", args, code, out)
		}
	}
	// Each command's -h: exit 0, its own usage line and what it does.
	for _, c := range []struct{ args, want []string }{
		{[]string{"serve", "-h"}, []string{"usage: sucrose serve -db FILE", "creates the database", "-addr ADDRESS"}},
		{[]string{"webuser", "add", "-h"}, []string{"usage: sucrose webuser add -db FILE NAME", "Type the password", "at least 10 characters"}},
		{[]string{"webuser", "delete", "-h"}, []string{"usage: sucrose webuser delete -db FILE NAME"}},
		{[]string{"apiuser", "add", "-h"}, []string{"usage: sucrose apiuser add -db FILE NAME ROLE", "uploader", "follower", "printed once"}},
		{[]string{"apiuser", "list", "-h"}, []string{"usage: sucrose apiuser list -db FILE"}},
		{[]string{"apiuser", "token", "-h"}, []string{"usage: sucrose apiuser token -db FILE NAME", "stops working"}},
		{[]string{"apiuser", "delete", "-h"}, []string{"usage: sucrose apiuser delete -db FILE NAME"}},
		{[]string{"set-secret", "-h"}, []string{"usage: sucrose set-secret -db FILE", "Type it", "at least 12 characters"}},
		{[]string{"clear-secret", "-h"}, []string{"usage: sucrose clear-secret -db FILE"}},
		{[]string{"backup", "-h"}, []string{"usage: sucrose backup -db FILE -dir FOLDER [-keep N]", "while the server runs", "-keep N"}},
		{[]string{"prune", "-h"}, []string{"usage: sucrose prune -db FILE", "never removed", "-days N", "(default 30)"}},
		// A group shows its sub-commands.
		{[]string{"webuser", "-h"}, []string{"sucrose webuser add", "sucrose webuser delete"}},
		{[]string{"apiuser", "-h"}, []string{"sucrose apiuser add", "sucrose apiuser list", "sucrose apiuser token", "sucrose apiuser delete"}},
	} {
		code, stdout, stderr := runWithInput(t, "", c.args...)
		out := strings.Join(strings.Fields(stdout+stderr), " ") // line breaks are only layout
		if code != 0 {
			t.Errorf("sucrose %v: exit %d, want 0", c.args, code)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("sucrose %v lacks %q:\n%s", c.args, w, out)
			}
		}
	}
	// The list names the old words too.
	_, stdout, _ := runWithInput(t, "", "help")
	for _, w := range []string{"also: user", "also: subject (for Nightscout compatibility)"} {
		if !strings.Contains(stdout, w) {
			t.Errorf("sucrose help lacks %q", w)
		}
	}
	// A mistake shows that command's usage, not the whole list, with exit 2.
	code, _, stderr := runWithInput(t, "", "apiuser", "add", "-db", tempDB(t), "phone")
	if code != 2 || !strings.Contains(stderr, "usage: sucrose apiuser add") || strings.Contains(stderr, "prune") {
		t.Errorf("apiuser add without ROLE: exit %d, %q", code, stderr)
	}
	if code, _, stderr := runWithInput(t, "", "webuser", "frob"); code != 2 || !strings.Contains(stderr, "sucrose webuser add") {
		t.Errorf("webuser frob: exit %d, %q", code, stderr)
	}
}

// The old names "user" and "subject" (Nightscout's word) still work, and the
// help and messages use the word that was typed.
func TestCommandAliases(t *testing.T) {
	db := tempDB(t)
	if code, stdout, stderr := runWithInput(t, "secret-one-1\n", "user", "add", "-db", db, "alice"); code != 0 || stdout != "web user alice added\n" {
		t.Errorf("user add: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if code, stdout, stderr := runWithInput(t, "", "subject", "add", "-db", db, "phone", "uploader"); code != 0 || !strings.HasPrefix(stdout, "API user phone added") {
		t.Errorf("subject add: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if code, stdout, _ := runWithInput(t, "", "subject", "list", "-db", db); code != 0 || stdout != "phone\tuploader\n" {
		t.Errorf("subject list: exit %d, stdout %q", code, stdout)
	}
	// Adding it again points to the token command, as typed.
	if code, _, stderr := runWithInput(t, "", "subject", "add", "-db", db, "phone", "uploader"); code != 1 || !strings.Contains(stderr, "sucrose subject token") {
		t.Errorf("subject add twice: exit %d, stderr %q", code, stderr)
	}
	for _, c := range []struct{ args, want []string }{
		{[]string{"subject", "token", "-h"}, []string{"usage: sucrose subject token -db FILE NAME", "stops working"}},
		{[]string{"user", "add", "-h"}, []string{"usage: sucrose user add -db FILE NAME", "Type the password"}},
		{[]string{"subject", "-h"}, []string{"sucrose subject add", "sucrose subject list", "sucrose subject token", "sucrose subject delete"}},
		{[]string{"user", "-h"}, []string{"sucrose user add", "sucrose user delete"}},
	} {
		code, stdout, stderr := runWithInput(t, "", c.args...)
		out := strings.Join(strings.Fields(stdout+stderr), " ")
		if code != 0 {
			t.Errorf("sucrose %v: exit %d, want 0", c.args, code)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("sucrose %v lacks %q:\n%s", c.args, w, out)
			}
		}
	}
}
