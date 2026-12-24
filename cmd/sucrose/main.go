// Command sucrose is a small Nightscout-compatible server. See docs/design.md.
//
// Usage:
//
//	sucrose serve [-addr unix:PATH | -addr 127.0.0.1:PORT] [-dev-user NAME]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"sucrose/internal/app"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is main without the os.Exit, so the exit code is a plain return value.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: sucrose serve [flags]")
		return 2
	}
	switch args[0] {
	case "serve":
		return serve(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "sucrose: unknown command %q\nusage: sucrose serve [flags]\n", args[0])
		return 2
	}
}

// serve runs the HTTP server until SIGINT (Ctrl-C) or SIGTERM (systemd stop).
func serve(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "127.0.0.1:8080", "listen address: `unix:PATH` (production) or loopback HOST:PORT (development)")
	devUser := fs.String("dev-user", "", "development only: treat every request as logged in as `NAME`")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	ln, err := listen(*addr)
	if err != nil {
		fmt.Fprintln(stderr, "sucrose:", err)
		return 1
	}
	// The first stdout line tells scripts and tests the real address (useful with port 0).
	fmt.Fprintf(stdout, "listening on %s\n", ln.Addr())

	user := func(*http.Request) string { return *devUser }
	srv := &http.Server{
		Handler:           app.New(app.Config{User: user}),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// ctx is cancelled when SIGINT or SIGTERM arrives.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop() // defer: runs when serve returns, whichever return it is.

	// srv.Serve blocks until the server is shut down, so it runs in its own
	// goroutine (a lightweight thread) while this one waits for the signal.
	// The channel carries Serve's result back to us.
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	select {
	case err := <-serveErr:
		fmt.Fprintln(stderr, "sucrose:", err)
		return 1
	case <-ctx.Done():
	}

	// Stop accepting, let running requests finish (at most 5 s), then return.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		fmt.Fprintln(stderr, "sucrose: shutdown:", err)
		return 1
	}
	if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(stderr, "sucrose:", err)
		return 1
	}
	return 0
}

// listen opens the listening socket for addr:
//   - "unix:PATH" – a Unix socket (production, behind Caddy);
//   - "HOST:PORT" – TCP, only on the loopback interface (127.0.0.1, ::1 or
//     localhost): sucrose never faces the network directly, Caddy does.
func listen(addr string) (net.Listener, error) {
	if path, ok := strings.CutPrefix(addr, "unix:"); ok {
		return listenUnix(path)
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(host)
	loopback := host == "localhost" || (ip != nil && ip.IsLoopback())
	if !loopback {
		return nil, fmt.Errorf("-addr %s: only a loopback address (127.0.0.1, ::1, localhost) is allowed", addr)
	}
	return net.Listen("tcp", addr)
}

// listenUnix opens a Unix socket at path with mode 0660, so only the owner and
// its group (the caddy user is a member) can connect. A socket file left behind
// by a crash is removed first; anything else at path is left alone.
// Closing the listener (at shutdown) removes the socket file again.
func listenUnix(path string) (net.Listener, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("-addr unix:%s: exists and is not a socket; not removing it", path)
		}
		// A socket file: in use if something answers, stale otherwise.
		if conn, err := net.Dial("unix", path); err == nil {
			conn.Close()
			return nil, fmt.Errorf("-addr unix:%s: another server is already listening", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}

	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}
