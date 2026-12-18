package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// -b takes the next word as its spec only when it is not the start of
// the matches: journalctl peeks with parse_id_descriptor, which never
// accepts a FIELD=VALUE, a path or "+". Every spec that parsed before
// still parses as one.
func TestBootOptionLeavesMatches(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "daemon")
	if err := os.WriteFile(exe, []byte("\x7fELF"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args    []string
		boot    string
		matches [][]string
	}{
		{[]string{"-b", "_PID=1"}, "", [][]string{{"_PID=1"}}},
		{[]string{"-b", "FOO=bar"}, "", [][]string{{"FOO=bar"}}},
		{[]string{"-b", exe}, "", [][]string{{"_EXE=" + exe}}},
		{[]string{"-b", "-1", "_PID=1"}, "-1", [][]string{{"_PID=1"}}},
		{[]string{"--boot", "_PID=1", "+", "_PID=2"}, "", [][]string{{"_PID=1"}, {"_PID=2"}}},
		{[]string{"-b"}, "", nil},
		{[]string{"-b", "0"}, "0", nil},
		{[]string{"-b", "+2"}, "+2", nil},
		{[]string{"-b", "11111111111111111111111111111111"}, "11111111111111111111111111111111", nil},
		// Accepted as a spec before (resolution decides), so still one.
		{[]string{"-b", "foo"}, "foo", nil},
		{[]string{"-b", "-u", "x"}, "", nil},
	} {
		opts, err := parseArgs(tc.args)
		if err != nil {
			t.Errorf("parseArgs(%q): %v", tc.args, err)
			continue
		}
		if !opts.bootSet || opts.bootID != tc.boot || !reflect.DeepEqual(opts.matches, tc.matches) {
			t.Errorf("parseArgs(%q): boot %v %q, matches %q; want %q, %q",
				tc.args, opts.bootSet, opts.bootID, opts.matches, tc.boot, tc.matches)
		}
	}
	// "all" takes back an earlier -b, and a later one wins over it.
	if opts, err := parseArgs([]string{"-b", "-1", "-b", "all"}); err != nil || opts.bootSet || opts.bootID != "" || !opts.allBoots {
		t.Errorf("-b -1 -b all: set %v %q, all %v, %v", opts.bootSet, opts.bootID, opts.allBoots, err)
	}
	if opts, err := parseArgs([]string{"--boot=all", "--this-boot"}); err != nil || !opts.bootSet || opts.bootID != "0" || opts.allBoots {
		t.Errorf("--boot=all --this-boot: set %v %q, all %v, %v", opts.bootSet, opts.bootID, opts.allBoots, err)
	}
	// "+" is not a spec: it is the matches' (misplaced) separator.
	if _, err := parseArgs([]string{"-b", "+"}); err == nil || !strings.Contains(err.Error(), `"+" can only be used between terms`) {
		t.Errorf("-b +: %v", err)
	}
}

// -n takes the next word only when it is a count, as journalctl's
// graceful peek; with none it is journalctl's 10.
func TestLinesOptionLeavesMatches(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		limit   int
		matches [][]string
	}{
		{[]string{"-n", "_PID=1"}, 10, [][]string{{"_PID=1"}}},
		{[]string{"-n"}, 10, nil},
		{[]string{"-n", "+", "_PID=1"}, 0, nil}, // error below
		{[]string{"-n", "3", "_PID=1"}, 3, [][]string{{"_PID=1"}}},
		{[]string{"--lines", "_UID=0"}, 10, [][]string{{"_UID=0"}}},
	} {
		opts, err := parseArgs(tc.args)
		if len(tc.args) > 1 && tc.args[1] == "+" {
			if err == nil {
				t.Errorf("parseArgs(%q) accepted a leading +", tc.args)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseArgs(%q): %v", tc.args, err)
			continue
		}
		if opts.limit != tc.limit || !reflect.DeepEqual(opts.matches, tc.matches) {
			t.Errorf("parseArgs(%q): limit %d matches %q", tc.args, opts.limit, opts.matches)
		}
	}
	if _, err := parseArgs([]string{"-n", "abc"}); err == nil {
		t.Error("-n abc accepted")
	}
}

// "--" ends the options; what follows is matches, as journalctl.
func TestDoubleDashStartsMatches(t *testing.T) {
	opts, err := parseArgs([]string{"-u", "x", "--", "_PID=1", "+", "_COMM=a"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(opts.matches, [][]string{{"_PID=1"}, {"_COMM=a"}}) || len(opts.units) != 1 {
		t.Errorf("matches %q units %q", opts.matches, opts.units)
	}
	if _, err := parseArgs([]string{"--", "-u"}); err == nil || !strings.Contains(err.Error(), "invalid match") {
		t.Errorf("-- -u: %v, want an invalid match", err)
	}
	if opts, err := parseArgs([]string{"--"}); err != nil || opts.matches != nil {
		t.Errorf("bare --: %v %q", err, opts.matches)
	}
}
