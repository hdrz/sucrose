// Command sucrose is a small Nightscout-compatible server. See docs/design.md.
//
// Usage: "sucrose" alone lists the commands, "sucrose COMMAND -h" explains one
// (the texts are in help.go).
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"sucrose/internal/alarm"
	"sucrose/internal/app"
	"sucrose/internal/auth"
	"sucrose/internal/guard"
	"sucrose/internal/nsapi"
	"sucrose/internal/push"
	"sucrose/internal/store"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run is main without the os.Exit, so the exit code is a plain return value.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usageText())
		return 2
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		fmt.Fprintln(stdout, usageText())
		return 0
	case "serve":
		return serve(args[1:], stdout, stderr)
	case "webuser", "user": // user: the old name, still accepted
		return userCommand(args[0], args[1:], stdin, stdout, stderr)
	case "apiuser", "subject": // subject: Nightscout's word
		return subjectCommand(args[0], args[1:], stdout, stderr)
	case "backup":
		return backupCommand(args[1:], stdout, stderr)
	case "prune":
		return pruneCommand(args[1:], stdout, stderr)
	case "set-secret", "clear-secret":
		return secretCommand(args[0], args[1:], stdin, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "sucrose: unknown command %q\n%s\n", args[0], usageText())
		return 2
	}
}

// serve runs the HTTP server until SIGINT (Ctrl-C) or SIGTERM (systemd stop).
func serve(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("serve", stderr)
	addr := fs.String("addr", "127.0.0.1:8080", "listen `ADDRESS`: unix:PATH (production) or a loopback HOST:PORT (development)")
	dbPath := fs.String("db", "", "the database `FILE` (created if missing)")
	devUser := fs.String("dev-user", "", "development only: treat every request as logged in as `NAME`")
	if code, done := parseFlags(fs, args); done {
		return code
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
	hub := push.New(push.Config{
		Subject: st.SubjectByTokenHash, Guard: throttle,
		// The alarms (docs/design.md, "Alarms"): one tracker for every phone, fed
		// from the store after each reading or device status, and at the start.
		Alarms:     &alarm.Tracker{},
		AlarmInput: func() (alarm.Input, error) { return alarmInput(st) },
		Snoozed: func(subject string, level int, group string, d time.Duration) {
			if err := st.LogSnooze(subject, level, group, d); err != nil {
				log.Printf("alarm: logging a snooze: %v", err)
			}
		},
	})
	hub.RefreshAlarms()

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

// alarmInput loads what the alarms look at: the two newest readings, IOB and
// COB from a recent device status, the ranges, the alarm switches and the unit.
func alarmInput(st *store.Store) (alarm.Input, error) {
	var in alarm.Input
	var err error
	if in.Readings, err = st.LatestGlucose(2); err != nil {
		return in, err
	}
	if doc, err := st.LatestDeviceStatus(); err == nil && doc != nil {
		in.IOB, in.COB = alarm.LoopFigures(doc, time.Now())
	}
	if in.Ranges, err = st.Ranges(); err != nil {
		return in, err
	}
	if in.Settings, err = st.AlarmSettings(); err != nil {
		return in, err
	}
	in.Units, err = st.Units()
	return in, err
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

// userCommand handles "sucrose webuser add|delete -db FILE NAME". word is the
// command as typed ("webuser" or "user"), for the messages.
func userCommand(word string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "add" && args[0] != "delete") {
		return showGroup(word, args, stderr)
	}
	action := args[0]
	fs := newFlags(word+" "+action, stderr)
	dbPath := fs.String("db", "", dbHelp)
	if code, done := parseFlags(fs, args[1:]); done {
		return code
	}
	if *dbPath == "" || fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	name := fs.Arg(0)
	// Basic auth sends "name:password", so a colon cannot be part of a name.
	if strings.ContainsAny(name, ":\r\n") || strings.TrimSpace(name) != name {
		fmt.Fprintf(stderr, "sucrose: invalid web user name %q (no colon, line breaks or surrounding spaces)\n", name)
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
			fmt.Fprintf(stderr, "sucrose: web user %s not found\n", name)
			return 1
		}
		if err != nil {
			fmt.Fprintln(stderr, "sucrose:", err)
			return 1
		}
		fmt.Fprintf(stdout, "web user %s deleted\n", name)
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
		fmt.Fprintf(stdout, "web user %s added\n", name)
	} else {
		fmt.Fprintf(stdout, "web user %s: password changed\n", name)
	}
	return 0
}
