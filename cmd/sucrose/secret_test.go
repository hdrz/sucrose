package main_test

import (
	"strings"
	"testing"
)

func TestSetSecretRefusesShortAndWarnsWhenWeak(t *testing.T) {
	db := tempDB(t)
	code, _, stderr := runWithInput(t, "short-11-ch\n", "set-secret", "-db", db)
	if code != 1 || !strings.Contains(stderr, "at least 12 characters") {
		t.Errorf("short: exit %d, stderr %q", code, stderr)
	}
	code, stdout, stderr := runWithInput(t, "aaaaaaaaaaaa\n", "set-secret", "-db", db)
	if code != 0 || !strings.Contains(stdout, "v1 secret set") || !strings.Contains(stderr, "weak") {
		t.Errorf("weak: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, _, stderr = runWithInput(t, "Ch0c0late&Sugar\n", "set-secret", "-db", db)
	if code != 0 || stderr != "" {
		t.Errorf("strong: exit %d, stderr %q", code, stderr)
	}
}

func TestClearSecret(t *testing.T) {
	db := tempDB(t)
	runWithInput(t, "Ch0c0late&Sugar\n", "set-secret", "-db", db)
	if code, stdout, _ := runWithInput(t, "", "clear-secret", "-db", db); code != 0 || !strings.Contains(stdout, "v1 secret removed") {
		t.Errorf("clear: exit %d, %q", code, stdout)
	}
	if code, _, stderr := runWithInput(t, "", "clear-secret", "-db", db); code != 1 || !strings.Contains(stderr, "no v1 secret") {
		t.Errorf("clear again: exit %d, %q", code, stderr)
	}
}
