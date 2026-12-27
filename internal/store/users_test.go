package store_test

import (
	"errors"
	"strings"
	"testing"

	"sucrose/internal/store"
)

// auditRow is one audit_log row as the tests see it.
type auditRow struct {
	who, action, collection, identifier string
	before, after                       string // "" for NULL
}

// auditRows reads the whole audit log, oldest first.
func auditRows(t *testing.T, path string) []auditRow {
	t.Helper()
	rows, err := rawDB(t, path).Query(`SELECT who, action, collection, identifier,
		coalesce(before_json, ''), coalesce(after_json, '') FROM audit_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		if err := rows.Scan(&r.who, &r.action, &r.collection, &r.identifier, &r.before, &r.after); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestSetUserAddsThenChangesPassword(t *testing.T) {
	s, path := openTemp(t)

	created, err := s.SetUser("alice", "hash-1", "cli")
	if err != nil || !created {
		t.Fatalf("first SetUser: created=%v err=%v, want created", created, err)
	}
	created, err = s.SetUser("alice", "hash-2", "cli")
	if err != nil || created {
		t.Fatalf("second SetUser: created=%v err=%v, want an update", created, err)
	}
	if hash, err := s.UserHash("alice"); err != nil || hash != "hash-2" {
		t.Fatalf("UserHash = %q, %v; want hash-2", hash, err)
	}

	audit := auditRows(t, path)
	if len(audit) != 2 || audit[0].action != "user.add" || audit[1].action != "user.password" {
		t.Fatalf("audit = %+v, want user.add then user.password", audit)
	}
	for _, r := range audit {
		if r.who != "cli" || r.collection != "users" || r.identifier != "alice" {
			t.Errorf("audit row %+v: want who=cli collection=users identifier=alice", r)
		}
		if strings.Contains(r.before+r.after, "hash-") {
			t.Errorf("audit row %+v contains the password hash", r)
		}
	}
	if audit[0].before != "" || audit[0].after == "" {
		t.Errorf("user.add row: before=%q after=%q, want only after", audit[0].before, audit[0].after)
	}
}

func TestUserHashOfUnknownUserIsNotFound(t *testing.T) {
	s, _ := openTemp(t)

	if _, err := s.UserHash("nobody"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UserHash(nobody) err = %v, want ErrNotFound", err)
	}
}

func TestDeleteUser(t *testing.T) {
	s, path := openTemp(t)
	if _, err := s.SetUser("alice", "hash-1", "cli"); err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteUser("alice", "cli"); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if _, err := s.UserHash("alice"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("after delete, UserHash err = %v, want ErrNotFound", err)
	}
	if err := s.DeleteUser("alice", "cli"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second DeleteUser err = %v, want ErrNotFound", err)
	}

	audit := auditRows(t, path)
	last := audit[len(audit)-1]
	if last.action != "user.delete" || last.before == "" || last.after != "" {
		t.Errorf("last audit row = %+v, want user.delete with before only", last)
	}
	if len(audit) != 2 {
		t.Errorf("got %d audit rows, want 2 (a failed delete writes none)", len(audit))
	}
}
