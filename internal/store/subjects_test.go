package store_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"sucrose/internal/store"
)

func TestSubjectAddFindListDelete(t *testing.T) {
	st, _ := openTemp(t)

	if err := st.AddSubject("phone", "uploader", h("hash-1"), "cli"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSubject("xdrip", "follower", h("hash-2"), "cli"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSubject("phone", "follower", h("hash-3"), "cli"); !errors.Is(err, store.ErrExists) {
		t.Errorf("adding phone twice: err = %v, want ErrExists", err)
	}

	got, err := st.SubjectByTokenHash("hash-2")
	if err != nil || got != (store.Subject{Name: "xdrip", Role: "follower"}) {
		t.Errorf("SubjectByTokenHash(hash-2) = %+v, %v", got, err)
	}
	if _, err := st.SubjectByTokenHash("nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown hash: err = %v, want ErrNotFound", err)
	}

	list, err := st.Subjects()
	if err != nil {
		t.Fatal(err)
	}
	want := []store.Subject{{Name: "phone", Role: "uploader"}, {Name: "xdrip", Role: "follower"}}
	if len(list) != 2 || list[0] != want[0] || list[1] != want[1] {
		t.Errorf("Subjects() = %+v, want %+v (sorted by name)", list, want)
	}

	if err := st.DeleteSubject("phone", "cli"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SubjectByTokenHash("hash-1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleted subject still found: err = %v", err)
	}
	if err := st.DeleteSubject("phone", "cli"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("second delete: err = %v, want ErrNotFound", err)
	}
}

func TestSubjectNewTokenReplacesTheOldOne(t *testing.T) {
	st, _ := openTemp(t)
	if err := st.AddSubject("phone", "uploader", h("old"), "cli"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSubjectToken("phone", h("new"), "cli"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SubjectByTokenHash("old"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("old token hash: err = %v, want ErrNotFound", err)
	}
	if got, err := st.SubjectByTokenHash("new"); err != nil || got.Name != "phone" {
		t.Errorf("new token hash = %+v, %v", got, err)
	}
	if err := st.SetSubjectToken("nobody", h("x"), "cli"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown subject: err = %v, want ErrNotFound", err)
	}
}

func TestSubjectChangesAreAuditedWithoutTheTokenHash(t *testing.T) {
	st, path := openTemp(t)
	st.AddSubject("phone", "uploader", h("secret-hash-1"), "cli")
	st.SetSubjectToken("phone", h("secret-hash-2"), "cli")
	st.DeleteSubject("phone", "cli")

	rows := auditRows(t, path)
	actions := []string{}
	for _, r := range rows {
		actions = append(actions, r.action)
		if strings.Contains(r.before+r.after, "secret-hash") {
			t.Errorf("audit row %s contains a token hash: %+v", r.action, r)
		}
		if r.collection != "subjects" || r.identifier != "phone" || r.who != "cli" {
			t.Errorf("audit row %+v: want subjects/phone by cli", r)
		}
	}
	if got := strings.Join(actions, " "); got != "subject.add subject.token subject.delete" {
		t.Errorf("audit actions = %q", got)
	}
}

func TestKeyIsCreatedOnceAndKept(t *testing.T) {
	st, path := openTemp(t)
	calls := 0
	gen := func() ([]byte, error) { calls++; return []byte{1, 2, 3}, nil }

	k1, err := st.Key("jwt", gen)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()

	st, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	k2, err := st.Key("jwt", func() ([]byte, error) { calls++; return []byte{9}, nil })
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(k1, []byte{1, 2, 3}) || !bytes.Equal(k2, k1) || calls != 1 {
		t.Errorf("k1 = %v, k2 = %v, generator calls = %d; want the first key kept, one call", k1, k2, calls)
	}
	rows := auditRows(t, path)
	if len(rows) != 1 || rows[0].action != "key.create" || strings.Contains(rows[0].after, "\x01") {
		t.Errorf("audit rows = %+v, want one key.create without the key", rows)
	}
}

// h makes the two token hashes of a test subject: SHA-256 = s, SHA-1 = s + "-sha1".
func h(s string) store.TokenHashes {
	return store.TokenHashes{SHA256: s, SHA1: s + "-sha1"}
}

func TestSubjectBySHA1FollowsTheToken(t *testing.T) {
	st, _ := openTemp(t)
	st.AddSubject("parent", "follower", h("old"), "cli")
	if got, err := st.SubjectByTokenSHA1("old-sha1"); err != nil || got.Name != "parent" || got.Role != "follower" {
		t.Errorf("by SHA-1: %+v %v", got, err)
	}
	st.SetSubjectToken("parent", h("new"), "cli")
	if _, err := st.SubjectByTokenSHA1("old-sha1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("old SHA-1 after a new token: %v", err)
	}
	if got, err := st.SubjectByTokenSHA1("new-sha1"); err != nil || got.Name != "parent" {
		t.Errorf("new SHA-1: %+v %v", got, err)
	}
	st.DeleteSubject("parent", "cli")
	if _, err := st.SubjectByTokenSHA1("new-sha1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("after delete: %v", err)
	}
}

func TestV1Secret(t *testing.T) {
	st, path := openTemp(t)
	if _, ok, err := st.V1Secret(); ok || err != nil {
		t.Fatalf("none yet: ok=%v err=%v", ok, err)
	}
	if err := st.SetV1Secret("aaaa", "cli"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetV1Secret("bbbb", "cli"); err != nil { // a new one replaces it
		t.Fatal(err)
	}
	if got, ok, err := st.V1Secret(); !ok || err != nil || got != "bbbb" {
		t.Errorf("V1Secret = %q %v %v", got, ok, err)
	}
	if err := st.ClearV1Secret("cli"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.V1Secret(); ok {
		t.Error("still set after clear")
	}
	if err := st.ClearV1Secret("cli"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("clear twice: %v", err)
	}

	rows := auditRows(t, path)
	actions := []string{}
	for _, r := range rows {
		actions = append(actions, r.action)
		if strings.Contains(r.before+r.after, "aaaa") || strings.Contains(r.before+r.after, "bbbb") {
			t.Errorf("audit row holds the secret hash: %+v", r)
		}
	}
	if strings.Join(actions, " ") != "secret.set secret.set secret.clear" {
		t.Errorf("audit actions = %v", actions)
	}
}
