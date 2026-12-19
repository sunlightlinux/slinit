package recovery

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// standInShells makes FindShell look for sulogin and sh in a directory of
// the test's own, holding the files named.
func standInShells(t *testing.T, present ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range present {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	su, sh, allowed := suloginCandidates, shellCandidates, passwordlessShell.Load()
	t.Cleanup(func() { suloginCandidates, shellCandidates = su, sh; AllowPasswordlessShell(allowed) })
	suloginCandidates = []string{filepath.Join(dir, "sulogin")}
	shellCandidates = []string{filepath.Join(dir, "sh")}
	AllowPasswordlessShell(false)
	return dir
}

func TestFindShell(t *testing.T) {
	for _, c := range []struct {
		name    string
		present []string
		allow   bool
		want    string // "" for an error
	}{
		{"sulogin", []string{"sulogin", "sh"}, false, "sulogin"},
		{"sulogin goes first with the option too", []string{"sulogin", "sh"}, true, "sulogin"},
		{"no sulogin", []string{"sh"}, false, ""},
		{"no sulogin, allowed", []string{"sh"}, true, "sh"},
		{"nothing, allowed", nil, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := standInShells(t, c.present...)
			AllowPasswordlessShell(c.allow)
			got, err := FindShell()
			if c.want == "" {
				if err == nil {
					t.Fatalf("got %s, want an error", got)
				}
				if !c.allow && !errors.Is(err, ErrNoSulogin) {
					t.Errorf("error %v, want ErrNoSulogin", err)
				}
				return
			}
			if err != nil || got != filepath.Join(dir, c.want) {
				t.Errorf("got %s, %v; want %s", got, err, c.want)
			}
		})
	}
}

// The menus' shell comes from FindShell: without sulogin, the operator is
// told which option is missing and no shell runs.
func TestMenuShellWithoutSulogin(t *testing.T) {
	dir := standInShells(t)
	ran := filepath.Join(dir, "ran")
	if err := os.WriteFile(filepath.Join(dir, "sh"), []byte("#!/bin/sh\n: > "+ran+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	forkShellOnConsole(&out, nil, filepath.Join(dir, "no-console"), nil)
	if _, err := os.Stat(ran); err == nil {
		t.Error("a shell ran without a password")
	}
	if !strings.Contains(out.String(), PasswordlessShellOption) {
		t.Errorf("said %q, without naming the option", out.String())
	}
}
