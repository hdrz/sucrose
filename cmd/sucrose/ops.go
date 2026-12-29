package main

// backup and prune, run by sucrose-backup.timer (nightly) and sucrose-prune.timer
// (monthly) (docs/design.md, "Operations").

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sucrose/internal/store"
)

func backupCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", "", "SQLite database `FILE`")
	dir := fs.String("dir", "", "backup `FOLDER` (created, readable by its owner only)")
	keep := fs.Int("keep", 14, "how many backups to keep in the folder (the newest)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dbPath == "" || *dir == "" || fs.NArg() != 0 || *keep < 1 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "sucrose: backup:", err)
		return 1
	}
	st, err := openExisting(*dbPath) // first: a wrong path leaves no folder behind
	if err != nil {
		return fail(err)
	}
	defer st.Close()
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		return fail(err)
	}
	if err := os.Chmod(*dir, 0o700); err != nil { // also when it existed already
		return fail(err)
	}

	// Written under a temporary name and renamed when checked, so a backup
	// that broke halfway never looks like a good one.
	name := "sucrose-" + time.Now().Format("20060102-1504") + ".db"
	final := filepath.Join(*dir, name)
	tmp := filepath.Join(*dir, "."+name+".tmp")
	os.Remove(tmp) // left over from a run that was killed
	if err := st.Backup(tmp); err != nil {
		return fail(err)
	}
	if err := store.CheckFile(tmp); err != nil {
		os.Remove(tmp)
		return fail(err)
	}
	if err := os.Rename(tmp, final); err != nil {
		return fail(err)
	}
	fi, _ := os.Stat(final)

	// Keep the newest; the dated names sort by time.
	entries, err := os.ReadDir(*dir)
	if err != nil {
		return fail(err)
	}
	var backups []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "sucrose-") && strings.HasSuffix(e.Name(), ".db") {
			backups = append(backups, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(backups)))
	removed := 0
	for _, old := range backups[min(*keep, len(backups)):] {
		if err := os.Remove(filepath.Join(*dir, old)); err == nil {
			removed++
		}
	}
	fmt.Fprintf(stdout, "backup %s (%.1f MB), checked; %d kept, %d old removed\n",
		final, float64(fi.Size())/1e6, min(*keep, len(backups)), removed)
	return 0
}

func pruneCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", "", "SQLite database `FILE`")
	var r store.PruneRules
	fs.IntVar(&r.DeviceStatusDays, "devicestatus-days", 30, "remove device status older than this many `days` (0: keep)")
	fs.IntVar(&r.DeletedDays, "deleted-days", 90, "remove documents deleted more than this many `days` ago (0: keep)")
	fs.IntVar(&r.Days, "days", 0, "remove entries, treatments and device status older than this many `days` (0: keep)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dbPath == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if r.DeviceStatusDays < 0 || r.DeletedDays < 0 || r.Days < 0 {
		fmt.Fprintln(stderr, "sucrose: prune: days must be 0 or more")
		return 2
	}
	st, err := openExisting(*dbPath)
	if err != nil {
		fmt.Fprintln(stderr, "sucrose: prune:", err)
		return 1
	}
	defer st.Close()
	c, err := st.Prune(r, time.Now(), "cli")
	if err != nil {
		fmt.Fprintln(stderr, "sucrose: prune:", err)
		return 1
	}
	fmt.Fprintf(stdout, "prune: removed %d device status, %d deleted, %d old documents\n", c.DeviceStatus, c.Deleted, c.Old)
	return 0
}
