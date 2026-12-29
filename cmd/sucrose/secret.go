package main

// set-secret and clear-secret: the v1 API secret for xDrip+ (docs/design.md,
// "v1 read subset for xDrip+").

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"sucrose/internal/auth"
	"sucrose/internal/store"
)

func secretCommand(command string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", "", "SQLite database `FILE`")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dbPath == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "sucrose:", err)
		return 1
	}

	var secret string
	if command == "set-secret" {
		// From stdin, never the command line ("ps" and the shell history show it).
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return fail(fmt.Errorf("reading the secret: %w", err))
		}
		secret = strings.TrimRight(line, "\r\n")
		if err := auth.CheckV1Secret(secret); err != nil {
			return fail(err)
		}
	}

	st, err := openExisting(*dbPath)
	if err != nil {
		return fail(err)
	}
	defer st.Close()

	if command == "clear-secret" {
		err := st.ClearV1Secret("cli")
		if errors.Is(err, store.ErrNotFound) {
			return fail(errors.New("no v1 secret is set"))
		}
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "v1 secret removed")
		return 0
	}

	if err := st.SetV1Secret(auth.SHA1Hex(secret), "cli"); err != nil {
		return fail(err)
	}
	fmt.Fprintln(stdout, "v1 secret set")
	if bits := auth.SecretEntropy(secret); bits < auth.WeakSecretBits {
		fmt.Fprintf(stderr, "sucrose: warning: the secret is weak (about %d bits; %d or more recommended). "+
			"Use small and CAPITAL letters, digits and characters such as !#%%&/.\n", bits, auth.WeakSecretBits)
	}
	return 0
}
