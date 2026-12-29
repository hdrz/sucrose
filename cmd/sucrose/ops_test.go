package main_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sucrose/internal/store"
)

func TestBackupKeepsTheNewest(t *testing.T) {
	db := tempDB(t)
	runWithInput(t, "secret-one-1\n", "webuser", "add", "-db", db, "alice")
	dir := filepath.Join(t.TempDir(), "backups")
	// Older backups from earlier days, as the timer leaves them.
	os.MkdirAll(dir, 0o700)
	for _, name := range []string{"sucrose-20261201-0330.db", "sucrose-20261202-0330.db", "sucrose-20261203-0330.db", "notes.txt"} {
		os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600)
	}
	code, stdout, stderr := runWithInput(t, "", "backup", "-db", db, "-dir", dir, "-keep", "2")
	if code != 0 || !strings.Contains(stdout, "backup ") {
		t.Fatalf("backup: exit %d, %q %q", code, stdout, stderr)
	}
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	got := strings.Join(names, " ")
	// the new one and the newest old one are kept; notes.txt is not a backup and stays
	if len(names) != 3 || !strings.Contains(got, "sucrose-20261203-0330.db") || !strings.Contains(got, "notes.txt") || strings.Contains(got, "20261201") {
		t.Errorf("after backup: %v", names)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("backup folder mode %v, want 0700", fi.Mode().Perm())
	}
	for _, n := range names {
		if strings.HasPrefix(n, "sucrose-2026") && n != "sucrose-20261203-0330.db" {
			if code, _, stderr := runWithInput(t, "", "webuser", "delete", "-db", filepath.Join(dir, n), "alice"); code != 0 {
				t.Errorf("the backup is not a working database: %s", stderr) // alice is in it
			}
		}
	}
}

func TestBackupWhileServing(t *testing.T) {
	db := tempDB(t)
	startServe(t, "-db", db, "-addr", "127.0.0.1:0")
	dir := t.TempDir()
	if code, _, stderr := runWithInput(t, "", "backup", "-db", db, "-dir", dir); code != 0 {
		t.Errorf("backup next to a running server: exit %d, %q", code, stderr)
	}
}

func TestPruneCommand(t *testing.T) {
	db := tempDB(t)
	code, stdout, stderr := runWithInput(t, "", "prune", "-db", db)
	if code != 0 || !strings.Contains(stdout, "removed 0 device status, 0 deleted, 0 old") {
		t.Errorf("prune: exit %d, %q %q", code, stdout, stderr)
	}
	if code, _, stderr := runWithInput(t, "", "prune", "-db", db, "-days", "-5"); code != 2 || !strings.Contains(stderr, "0 or more") {
		t.Errorf("negative days: exit %d, %q", code, stderr)
	}
}

func TestPruneKeepsThirtyDaysOfDeviceStatusByDefault(t *testing.T) {
	db := tempDB(t)
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	for i, daysAgo := range []int{29, 31, 60} {
		date := time.Now().AddDate(0, 0, -daysAgo).UnixMilli()
		doc := map[string]any{"identifier": fmt.Sprintf("ds-%d", i), "date": float64(date), "app": "test"}
		if _, err := st.CreateDoc("devicestatus", doc, "phone", func(map[string]any) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	code, stdout, stderr := runWithInput(t, "", "prune", "-db", db)
	if code != 0 || !strings.Contains(stdout, "removed 2 device status") {
		t.Errorf("prune without options: exit %d, %q %q; want the two older than 30 days removed", code, stdout, stderr)
	}
}
