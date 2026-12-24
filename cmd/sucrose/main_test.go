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
	s := startServe(t, "-addr", "127.0.0.1:0", "-dev-user", "alice")

	code, body := get(t, http.DefaultClient, "http://"+s.addr+"/")
	if code != http.StatusOK || !strings.Contains(body, "alice") {
		t.Fatalf("GET / = %d %q, want 200 with the dev user", code, body)
	}

	if exit := s.stop(t); exit != 0 {
		t.Errorf("exit code after SIGTERM = %d, want 0", exit)
	}
}

func TestServeWithoutDevUserAsksForLogin(t *testing.T) {
	s := startServe(t, "-addr", "127.0.0.1:0")

	code, _ := get(t, http.DefaultClient, "http://"+s.addr+"/")
	if code != http.StatusUnauthorized {
		t.Fatalf("GET / = %d, want 401", code)
	}
}

// runSucrose runs the binary to completion and returns its exit code and stderr.
func runSucrose(t *testing.T, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(binary, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	done := make(chan struct{})
	go func() { cmd.Run(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("sucrose %v did not exit", args)
	}
	return cmd.ProcessState.ExitCode(), stderr.String()
}

func TestServeRefusesNonLoopbackAddress(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", ":0", "192.0.2.1:8080", "example.org:80"} {
		code, stderr := runSucrose(t, "serve", "-addr", addr)
		if code == 0 || !strings.Contains(stderr, "loopback") {
			t.Errorf("serve -addr %s: exit %d, stderr %q; want failure mentioning loopback", addr, code, stderr)
		}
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
