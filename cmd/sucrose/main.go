// Command sucrose is a small Nightscout-compatible server. See docs/design.md.
//
// Usage:
//
//	sucrose serve -db FILE [-addr unix:PATH | -addr 127.0.0.1:PORT] [-dev-user NAME]
//	sucrose user add -db FILE NAME      (password from stdin)
//	sucrose user delete -db FILE NAME
//	sucrose subject add -db FILE NAME ROLE   (prints the access token once)
//	sucrose subject list|token|delete -db FILE [NAME]
//	sucrose set-secret|clear-secret -db FILE   (v1 secret for xDrip+, from stdin)
//	sucrose backup -db FILE -dir FOLDER [-keep N]
//	sucrose prune -db FILE [-devicestatus-days N] [-deleted-days N] [-days N]
package main

import (
	"bufio"
	"context"
	"crypto/rand"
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
	"sucrose/internal/auth"
	"sucrose/internal/guard"
	"sucrose/internal/nsapi"
	"sucrose/internal/push"
	"sucrose/internal/store"
)

const usage = `usage: sucrose COMMAND
  sucrose serve -db FILE [-addr unix:PATH | -addr 127.0.0.1:PORT] [-dev-user NAME]
  sucrose user add -db FILE NAME      (reads the password from stdin; at least 10 characters)
  sucrose user delete -db FILE NAME
  sucrose subject add -db FILE NAME ROLE   (ROLE: uploader or follower; prints the access token)
  sucrose subject list -db FILE
  sucrose subject token -db FILE NAME      (new access token; the old one stops working)
  sucrose subject delete -db FILE NAME
  sucrose set-secret -db FILE              (v1 secret for xDrip+, read from stdin; at least 12 characters)
  sucrose clear-secret -db FILE
  sucrose backup -db FILE -dir FOLDER [-keep 14]   (a checked copy while serving)
  sucrose prune -db FILE [-devicestatus-days 30] [-deleted-days 90] [-days 0]`

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run is main without the os.Exit, so the exit code is a plain return value.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "serve":
		return serve(args[1:], stdout, stderr)
	case "user":
		return userCommand(args[1:], stdin, stdout, stderr)
	case "subject":
		return subjectCommand(args[1:], stdout, stderr)
	case "backup":
		return backupCommand(args[1:], stdout, stderr)
	case "prune":
		return pruneCommand(args[1:], stdout, stderr)
	case "set-secret", "clear-secret":
		return secretCommand(args[0], args[1:], stdin, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "sucrose: unknown command %q\n%s\n", args[0], usage)
		return 2
	}
}

// serve runs the HTTP server until SIGINT (Ctrl-C) or SIGTERM (systemd stop).
func serve(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "127.0.0.1:8080", "listen address: `unix:PATH` (production) or loopback HOST:PORT (development)")
	dbPath := fs.String("db", "", "SQLite database `FILE` (created if missing)")
	devUser := fs.String("dev-user", "", "development only: treat every request as logged in as `NAME`")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dbPath == "" {
		fmt.Fprintln(stderr, "sucrose serve: -db FILE is required")
		return 2
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		fmt.Fprintln(stderr, "sucrose:", err)
		return 1
	}
	// Closing the store at the end checkpoints the WAL into the .db file.
	defer st.Close()

	// The JWT signing key: 32 random bytes, made on the first start and kept in
	// the database, so JWTs stay valid across restarts.
	jwtKey, err := st.Key("jwt", func() ([]byte, error) {
		key := make([]byte, 32)
		_, err := rand.Read(key)
		return key, err
	})
	if err != nil {
		fmt.Fprintln(stderr, "sucrose:", err)
		return 1
	}
	sqliteVersion, err := st.SQLiteVersion()
	if err != nil {
		fmt.Fprintln(stderr, "sucrose:", err)
		return 1
	}

	ln, err := listen(*addr)
	if err != nil {
		fmt.Fprintln(stderr, "sucrose:", err)
		return 1
	}
	// The first stdout line tells scripts and tests the real address (useful with port 0).
	fmt.Fprintf(stdout, "listening on %s\n", ln.Addr())

	// st.UserHash is a method value: the function UserHash bound to this store,
	// so auth can look users up without knowing about SQLite.
	logins := auth.NewLogins(st.UserHash)
	user, known := logins.User, logins.Known
	if *devUser != "" {
		fmt.Fprintf(stderr, "sucrose: WARNING: -dev-user %s: every request is logged in, for development only\n", *devUser)
		user = func(*http.Request) string { return *devUser }
		known = func(*http.Request) bool { return true }
	}
	// One delay list for every kind of login. Its keys keep the web login
	// (per address) apart from API credentials (per address and subject), so a
	// phone with a stale token does not lock out the browser or the uploader.
	throttle := guard.NewThrottle(nil)

	// The push hub: followers' sockets at /socket.io/, fed by every API write.
	hub := push.New(push.Config{Subject: st.SubjectByTokenHash, Guard: throttle})

	// One handler for everything: /api/… goes to the Nightscout API, /socket.io/
	// to the push hub, the rest to the web pages. The longest matching pattern wins.
	mux := http.NewServeMux()
	mux.Handle("/socket.io/", hub)
	mux.Handle("/api/", nsapi.New(nsapi.Config{
		Subject:        st.SubjectByTokenHash,
		SubjectBySHA1:  st.SubjectByTokenSHA1,
		V1Secret:       st.V1Secret,
		Docs:           st,
		Push:           hub,
		Guard:          throttle,
		JWTKey:         jwtKey,
		StorageVersion: sqliteVersion,
	}))
	mux.Handle("/", app.New(app.Config{User: user, Known: known, Data: st, Guard: throttle}))
	// Only Caddy can reach the Unix socket, so only there are its headers with
	// the client's address and scheme believed.
	trustForwarded := strings.HasPrefix(*addr, "unix:")
	srv := &http.Server{
		Handler:           guard.Middleware(mux, trustForwarded),
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    16 << 10,        // 16 KB of request headers
		IdleTimeout:       2 * time.Minute, // keep-alive connections left idle are closed
		// No WriteTimeout: long-polls and websockets stay open on purpose.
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

	// Close the sockets first: a waiting long-poll would hold Shutdown up for
	// up to 25 s. Then stop accepting, let running requests finish (at most
	// 3 s), and return.
	hub.Close()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); errors.Is(err, context.DeadlineExceeded) {
		// Still open after the grace time: usually a connection a client opened
		// but never sent a request on (Shutdown counts those as busy for 5 s).
		// Nothing is lost by closing it now.
		srv.Close()
	} else if err != nil {
		fmt.Fprintln(stderr, "sucrose: shutdown:", err)
		return 1
	}
	if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(stderr, "sucrose:", err)
		return 1
	}
	// Shutdown does not wait for websockets (they are taken over from the
	// HTTP server); wait for their handlers before the database is closed.
	hub.Wait()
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

// openExisting opens the database of a command other than serve. Unlike
// store.Open it refuses a file that does not exist: a mistyped path would
// otherwise make a new, empty database that the server never reads.
func openExisting(path string) (*store.Store, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no database at %s: check the path, or run sucrose serve once to create it", path)
	}
	return store.Open(path)
}

// userCommand handles "sucrose user add|delete -db FILE NAME".
func userCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "add" && args[0] != "delete") {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	action := args[0]
	fs := flag.NewFlagSet("user "+action, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", "", "SQLite database `FILE`")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *dbPath == "" || fs.NArg() != 1 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	name := fs.Arg(0)
	// Basic auth sends "name:password", so a colon cannot be part of a name.
	if strings.ContainsAny(name, ":\r\n") || strings.TrimSpace(name) != name {
		fmt.Fprintf(stderr, "sucrose: invalid user name %q (no colon, line breaks or surrounding spaces)\n", name)
		return 1
	}

	st, err := openExisting(*dbPath)
	if err != nil {
		fmt.Fprintln(stderr, "sucrose:", err)
		return 1
	}
	defer st.Close()

	if action == "delete" {
		err := st.DeleteUser(name, "cli")
		if errors.Is(err, store.ErrNotFound) {
			fmt.Fprintf(stderr, "sucrose: user %s not found\n", name)
			return 1
		}
		if err != nil {
			fmt.Fprintln(stderr, "sucrose:", err)
			return 1
		}
		fmt.Fprintf(stdout, "user %s deleted\n", name)
		return 0
	}

	// The password comes from stdin, never from the command line, where it
	// would show up in "ps" and the shell history.
	password, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintln(stderr, "sucrose: reading password:", err)
		return 1
	}
	password = strings.TrimRight(password, "\r\n")
	hash, err := auth.HashPassword(password)
	if err != nil {
		fmt.Fprintln(stderr, "sucrose:", err)
		return 1
	}
	created, err := st.SetUser(name, hash, "cli")
	if err != nil {
		fmt.Fprintln(stderr, "sucrose:", err)
		return 1
	}
	if bits := auth.SecretEntropy(password); bits < auth.WeakSecretBits {
		fmt.Fprintf(stderr, "sucrose: warning: the password is weak (about %d bits; %d or more recommended). "+
			"Use small and CAPITAL letters, digits and characters such as !#%%&/.\n", bits, auth.WeakSecretBits)
	}
	if created {
		fmt.Fprintf(stdout, "user %s added\n", name)
	} else {
		fmt.Fprintf(stdout, "user %s: password changed\n", name)
	}
	return 0
}
