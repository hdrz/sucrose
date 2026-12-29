package store_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"sucrose/internal/store"
)

func TestBackupIsAConsistentCheckedCopy(t *testing.T) {
	st, _ := openTemp(t)
	seed(t, st, "entries", `{"identifier":"e1","date":1,"sgv":100}`)
	copyPath := filepath.Join(t.TempDir(), "copy.db")
	if err := st.Backup(copyPath); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(copyPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("copy: %v %v", fi.Mode(), err)
	}
	if err := store.CheckFile(copyPath); err != nil {
		t.Errorf("check of the copy: %v", err)
	}
	cp, err := store.Open(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer cp.Close()
	if _, err := cp.GetDoc("entries", "e1"); err != nil {
		t.Errorf("the copy lacks the entry: %v", err)
	}
	if err := st.Backup(copyPath); err == nil {
		t.Error("a backup over an existing file must fail, not overwrite it")
	}
	bad := filepath.Join(t.TempDir(), "bad.db")
	os.WriteFile(bad, []byte("not a database at all, just text"), 0o600)
	if store.CheckFile(bad) == nil {
		t.Error("CheckFile accepted a broken file")
	}
}

func TestPrune(t *testing.T) {
	st, path := openTemp(t)
	// The real clock: DeleteDoc stamps the deletion with it, and the rules are measured from now.
	now := time.Now().UTC()
	ms := func(d int) int64 { return now.AddDate(0, 0, -d).UnixMilli() }
	seedAt := func(col, id string, daysAgo int, extra string) {
		t.Helper()
		seed(t, st, col, `{"identifier":"`+id+`","date":`+itoaMs(ms(daysAgo))+extra+`}`)
	}
	seedAt("devicestatus", "ds-old", 100, "")
	seedAt("devicestatus", "ds-new", 10, "")
	seedAt("entries", "e-old", 400, "")
	seedAt("entries", "e-new", 10, "")
	seedAt("treatments", "t-old", 400, "")
	seedAt("profile", "p-old", 400, "")
	seedAt("food", "f-old", 400, "")
	seedAt("treatments", "t-deleted", 5, "")
	st.DeleteDoc("treatments", "t-deleted", "phone", false, allow) // deleted today: kept 90 days

	// Default rules: device status and deleted docs after 90 days, the rest kept.
	counts, err := st.Prune(store.PruneRules{DeviceStatusDays: 90, DeletedDays: 90}, now, "cli")
	if err != nil {
		t.Fatal(err)
	}
	if counts.DeviceStatus != 1 || counts.Deleted != 0 || counts.Old != 0 {
		t.Errorf("default rules: %+v", counts)
	}
	for _, gone := range []string{"ds-old"} {
		if _, err := st.GetDoc("devicestatus", gone); err == nil {
			t.Errorf("%s not removed", gone)
		}
	}
	if _, err := st.GetDoc("entries", "e-old"); err != nil {
		t.Error("an old entry was removed without -days")
	}

	// A deleted doc whose deletion is more than 90 days old goes.
	counts, _ = st.Prune(store.PruneRules{DeviceStatusDays: 90, DeletedDays: 90}, now.AddDate(0, 0, 91), "cli")
	if counts.Deleted != 1 {
		t.Errorf("old deletion: %+v", counts)
	}

	// -days 365: entries, treatments and device status older than a year; profile and food stay.
	counts, _ = st.Prune(store.PruneRules{DeviceStatusDays: 90, DeletedDays: 90, Days: 365}, now, "cli")
	if counts.Old != 2 {
		t.Errorf("-days 365: %+v", counts)
	}
	for _, c := range [][2]string{{"profile", "p-old"}, {"food", "f-old"}, {"entries", "e-new"}} {
		if _, err := st.GetDoc(c[0], c[1]); err != nil {
			t.Errorf("%s/%s removed", c[0], c[1])
		}
	}

	rows := auditRows(t, path)
	last := rows[len(rows)-1]
	if last.action != "retention.prune" || last.who != "cli" || !strings.Contains(last.after, `"old":2`) ||
		!strings.Contains(last.after, `"days":365`) {
		t.Errorf("audit: %+v", last)
	}
	prunes := 0
	for _, r := range rows {
		if r.action == "retention.prune" {
			prunes++
		}
	}
	if prunes != 3 {
		t.Errorf("%d prune audit rows, want one per run (3)", prunes)
	}
}

func itoaMs(n int64) string { return strconv.FormatInt(n, 10) }

func TestDatabaseSize(t *testing.T) {
	st, _ := openTemp(t)
	empty, err := st.DatabaseSize()
	if err != nil || empty <= 0 {
		t.Fatalf("empty database: %d %v", empty, err)
	}
	for i := 0; i < 500; i++ {
		seed(t, st, "devicestatus", `{"identifier":"ds-`+strconv.Itoa(i)+`","date":`+itoaMs(int64(1798000000000+i))+`,"pad":"`+strings.Repeat("x", 1000)+`"}`)
	}
	full, _ := st.DatabaseSize()
	if full < empty+500*1000 {
		t.Errorf("after 500 KB of documents: %d bytes, was %d", full, empty)
	}
}
