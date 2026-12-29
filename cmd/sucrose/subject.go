package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"sucrose/internal/auth"
	"sucrose/internal/store"
)

// subjectCommand handles "sucrose subject add|list|token|delete": the API
// clients (AAPS phones, xDrip+). Tokens are printed once and never stored.
func subjectCommand(args []string, stdout, stderr io.Writer) int {
	// wantArgs is how many words follow the flags for each action.
	wantArgs := map[string]int{"add": 2, "list": 0, "token": 1, "delete": 1}
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	action := args[0]
	n, known := wantArgs[action]
	if !known {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("subject "+action, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", "", "SQLite database `FILE`")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *dbPath == "" || fs.NArg() != n {
		fmt.Fprintln(stderr, usage)
		return 2
	}

	// fail prints err and returns exit code 1; errors.Is sees store.ErrNotFound
	// even when it is wrapped.
	fail := func(err error) int {
		if errors.Is(err, store.ErrNotFound) {
			err = fmt.Errorf("subject %s not found", fs.Arg(0))
		}
		fmt.Fprintln(stderr, "sucrose:", err)
		return 1
	}

	name := fs.Arg(0)
	if action == "add" {
		if err := auth.CheckSubjectName(name); err != nil {
			return fail(err)
		}
		if _, ok := auth.RolePermissions(fs.Arg(1)); !ok {
			return fail(fmt.Errorf("unknown role %q: use one of %s", fs.Arg(1), auth.RoleNames))
		}
	}

	st, err := openExisting(*dbPath)
	if err != nil {
		return fail(err)
	}
	defer st.Close()

	switch action {
	case "list":
		subjects, err := st.Subjects()
		if err != nil {
			return fail(err)
		}
		if len(subjects) == 0 {
			fmt.Fprintln(stdout, "no subjects")
		}
		for _, s := range subjects {
			fmt.Fprintf(stdout, "%s\t%s\n", s.Name, s.Role)
		}
		return 0

	case "delete":
		if err := st.DeleteSubject(name, "cli"); err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "subject %s deleted\n", name)
		return 0
	}

	// add or token: make a new token, store only its hash, show it once.
	token, err := auth.NewAccessToken(name)
	if err != nil {
		return fail(err)
	}
	if action == "add" {
		err = st.AddSubject(name, fs.Arg(1), tokenHashes(token), "cli")
		if errors.Is(err, store.ErrExists) {
			return fail(fmt.Errorf("subject %s already exists (new token: sucrose subject token)", name))
		}
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "subject %s added (%s). Access token, shown only this once:\n", name, fs.Arg(1))
	} else {
		if err := st.SetSubjectToken(name, tokenHashes(token), "cli"); err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "subject %s: new access token (the old one no longer works), shown only this once:\n", name)
	}
	fmt.Fprintln(stdout, token)
	return 0
}

// tokenHashes are the hashes stored for an access token (never the token).
func tokenHashes(token string) store.TokenHashes {
	return store.TokenHashes{SHA256: auth.TokenHash(token), SHA1: auth.SHA1Hex(token)}
}
