package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestGetoptArgs(t *testing.T) {
	for _, tc := range []struct{ in, want []string }{
		{[]string{"-d", "-m", "0755", "-o", "a:b", "/x"}, []string{"-d", "-m", "0755", "-o", "a:b", "--", "/x"}},
		{[]string{"-d", "/x", "-m", "0755", "/y"}, []string{"-d", "-m", "0755", "--", "/x", "/y"}},
		{[]string{"-dm0755", "/x"}, []string{"-d", "-m", "0755", "--", "/x"}},
		{[]string{"-qdo", "a", "/x"}, []string{"-d", "-o", "a", "--", "/x"}},
		{[]string{"--directory", "--quiet", "--mode=0755", "--owner", "a", "/x"},
			[]string{"--directory", "--mode=0755", "--owner", "a", "--", "/x"}},
		{[]string{"-mode", "0755", "-directory", "/x"}, []string{"-mode", "0755", "-directory", "--", "/x"}},
		{[]string{"-d", "--", "-m", "/x"}, []string{"-d", "--", "-m", "/x"}},
	} {
		if got := getoptArgs(tc.in); !slices.Equal(got, tc.want) {
			t.Errorf("%q: %q, want %q", tc.in, got, tc.want)
		}
	}
}

// An option after the path was made into a directory, "-m" and "0700"
// here, and the path kept the default mode.
func TestOptionsAfterThePath(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := filepath.Join(t.TempDir(), "slinit-checkpath")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("building binary: %v\n%s", err, out)
	}
	dir := t.TempDir()
	cmd := exec.Command(bin, "-d", "made", "-m", "0700")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 || ents[0].Name() != "made" {
		t.Errorf("made %v, want only \"made\"", ents)
	}
	if fi, err := os.Stat(filepath.Join(dir, "made")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("made: %v, %v; want mode 0700", fi, err)
	}
}
