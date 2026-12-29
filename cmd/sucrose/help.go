package main

// The help texts: "sucrose" alone, "sucrose help", and each command's -h.
// They all come from the commands table, so the list and the details agree.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// command is one command as the help shows it.
type command struct {
	group string // heading in the list ("" for none)
	name  string // "webuser add"
	args  string // what follows the name
	short string // one line for the list
	long  string // what -h explains
}

var commands = []command{
	{"", "serve", "-db FILE [-addr ADDRESS] [-dev-user NAME]",
		"run the server: the web page and the Nightscout API",
		`Runs the server until Ctrl-C, or until systemd stops it. It creates the
database FILE when it does not exist yet. In production it listens on a Unix
socket behind Caddy (-addr unix:/run/sucrose/sucrose.sock); in development on
a loopback address such as 127.0.0.1:8080. Other addresses are refused.`},

	{"Web users — also: user", "webuser add", "-db FILE NAME",
		"add a web login, or change its password",
		`Adds NAME as a login for the web page, or gives NAME a new password if it
exists. Type the password, then Enter: it is read from standard input, never
from the command line (where ps and the shell history would show it). It must
be at least 10 characters; a weak one gets a warning.`},
	{"", "webuser delete", "-db FILE NAME",
		"remove a web login",
		`Removes the web login NAME. A running server refuses it at once.`},

	{"API users: phones and followers — also: subject (for Nightscout compatibility)", "apiuser add", "-db FILE NAME ROLE",
		"add a phone or follower and print its access token",
		`Adds an API client called NAME (1-30 letters, digits or _, for example phone
or parent_xdrip) with ROLE:
  uploader   the AAPS master phone: may read and write everything
  follower   AAPS or xDrip+ following: reads everything, uses client control
Its access token (NAME-0123456789abcdef) is printed once; only a hash of it is
kept. Enter it in AAPS (NSClient v3), or in xDrip+'s URL: https://TOKEN@host/`},
	{"", "apiuser list", "-db FILE",
		"list the phones and followers",
		`Lists every API client with its role. Tokens cannot be shown, as they are
not kept; "apiuser token" makes a new one.`},
	{"", "apiuser token", "-db FILE NAME",
		"give a phone a new access token; the old one stops working",
		`Makes a new access token for NAME, for a lost or leaked one, and prints it
once. The old token stops working at once.`},
	{"", "apiuser delete", "-db FILE NAME",
		"remove a phone or follower",
		`Removes the API client NAME. It is locked out at once.`},

	{"xDrip+ API secret", "set-secret", "-db FILE",
		"set the API secret xDrip+ can use instead of a token",
		`Sets or replaces the API secret of the read-only v1 API, for xDrip+'s
Nightscout Follow with an API secret. Type it, then Enter: it is read from
standard input. It must be at least 12 characters; only its SHA-1 hash is
kept. Not needed when xDrip+ uses an access token (https://TOKEN@host/).`},
	{"", "clear-secret", "-db FILE",
		"remove the API secret",
		`Removes the API secret; xDrip+ then needs an access token.`},

	{"Maintenance", "backup", "-db FILE -dir FOLDER [-keep N]",
		"make a checked copy of the database (also while the server runs)",
		`Copies the database into FOLDER as sucrose-YYYYMMDD-HHMM.db, also while the
server runs, checks the copy with SQLite's integrity check, and keeps the
newest N backups there (older ones are removed). FOLDER is created if needed;
it and the copies are readable by their owner only.`},
	{"", "prune", "-db FILE [-devicestatus-days N] [-deleted-days N] [-days N]",
		"remove old device status and deleted documents",
		`Removes device status older than 30 days and documents deleted more than 90
days ago. With -days N, also readings, treatments and device status older
than N days (by default they are kept). Profiles, food and settings are never
removed. 0 keeps that kind. Each run writes one line to the Admin page's log.`},
}

// aliases are the other names of the command groups, kept so the words of
// Nightscout ("subject") and of earlier sucrose versions still work. The help
// shows the main names; error messages and -h use the word that was typed.
var aliases = map[string]string{"user": "webuser", "subject": "apiuser"}

// mainName turns a typed command name ("subject add") into the one in the
// commands table ("apiuser add"). Other names come back unchanged.
func mainName(name string) string {
	// strings.Cut splits at the first space: "subject add" → "subject", "add".
	first, rest, hasRest := strings.Cut(name, " ")
	if main, ok := aliases[first]; ok {
		first = main
	}
	if !hasRest {
		return first
	}
	return first + " " + rest
}

// usageText is the list of all commands.
func usageText() string {
	var b strings.Builder
	b.WriteString("usage: sucrose COMMAND [options]\n\n")
	for _, c := range commands {
		if c.group != "" {
			fmt.Fprintf(&b, "\n%s\n", c.group)
		}
		fmt.Fprintf(&b, "  %-15s %s\n", c.name, c.short)
	}
	b.WriteString(`
Run "sucrose COMMAND -h" for its options, for example "sucrose backup -h".
Every command needs -db FILE; only serve creates the database.`)
	return b.String()
}

// groupText lists the sub-commands of a group ("webuser", "apiuser" or an
// alias), named as typed.
func groupText(group string) string {
	var b strings.Builder
	for _, c := range commands {
		if action, ok := strings.CutPrefix(c.name, mainName(group)+" "); ok {
			fmt.Fprintf(&b, "  sucrose %s %s %s\n      %s\n", group, action, c.args, c.short)
		}
	}
	return "usage:\n" + b.String() + `Run "sucrose ` + group + ` ACTION -h" for details.`
}

// showGroup answers "sucrose webuser" or "sucrose apiuser" (or an alias) without a known
// action: the list of its actions; exit 0 when help was asked for, else 2.
func showGroup(group string, args []string, stderr io.Writer) int {
	fmt.Fprintln(stderr, groupText(group))
	if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help" || args[0] == "help") {
		return 0
	}
	return 2
}

// newFlags makes the option set of command name (as typed, perhaps an alias),
// with a -h that explains it.
// (A FlagSet is Go's parser for "-name value" options; Usage is the function
// it calls for -h and after a mistake.)
func newFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		for _, c := range commands {
			if c.name == mainName(name) {
				fmt.Fprintf(stderr, "usage: sucrose %s %s\n\n%s\n\noptions:\n", name, c.args, c.long)
			}
		}
		fs.PrintDefaults()
	}
	return fs
}

// parseFlags reads the options. done is true when the command must stop here:
// after -h (code 0) or a mistake (code 2; the flag package has shown it).
func parseFlags(fs *flag.FlagSet, args []string) (code int, done bool) {
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return 0, true
	}
	if err != nil {
		return 2, true
	}
	return 0, false
}

// dbHelp is the -db option's text for the commands other than serve.
const dbHelp = "the database `FILE` (it must exist)"
