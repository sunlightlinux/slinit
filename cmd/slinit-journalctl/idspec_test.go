package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseIDSpec(t *testing.T) {
	for _, c := range []struct {
		in  string
		id  string
		off int
		ok  bool
	}{
		{"0", "", 0, true}, {"-0", "", 0, true}, {"-2", "", -2, true}, {"3", "", 3, true}, {"+3", "", 3, true},
		{testBoot1, testBoot1, 0, true}, {testBoot1 + "-1", testBoot1, -1, true}, {testBoot1 + "+12", testBoot1, 12, true},
		{"", "", 0, false}, {"foo", "", 0, false}, {"-", "", 0, false},
		{testBoot1 + "1", "", 0, false}, {testBoot1 + "-", testBoot1, 0, false}, {strings.Repeat("G", 32), "", 0, false},
	} {
		id, off, ok := parseIDSpec(c.in)
		if ok != c.ok || ok && (id != c.id || off != c.off) {
			t.Errorf("parseIDSpec(%q) = %q, %d, %v; want %q, %d, %v", c.in, id, off, ok, c.id, c.off, c.ok)
		}
	}
}

// currentBootIs makes id the running boot for the test.
func currentBootIs(t *testing.T, id string) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "boot-id")
	if err := os.WriteFile(f, []byte(id+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := currentBootIDPath
	currentBootIDPath = f
	t.Cleanup(func() { currentBootIDPath = old })
}

// -b and --invocation count as journalctl does: back from the newest with
// 0 and -N, forward from the oldest with N, and from an ID.
func TestBootAndInvocationOffsets(t *testing.T) {
	dir := writeInvocations(t)
	systemJournalIn(t, dir)
	currentBootIs(t, testBoot2)
	sock := liveBoot2(t)
	a2 := strings.Repeat("a2", 16)
	for args, want := range map[string]string{
		// The live journal: boot 1 is on disk, boot 2 runs.
		"-b 1":                       "from a1\nfrom a2\n",
		"-b +1":                      "from a1\nfrom a2\n",
		"-b 2":                       "from ring\n",
		"-b " + testBoot2 + "-1":     "from a1\nfrom a2\n",
		"-b " + testBoot1 + "+1":     "from ring\n",
		"-u u --invocation=0":        "from ring\n",
		"-u u --invocation=1 -b -1":  "from a1\n",
		"-u u --invocation=-1 -b -1": "from a1\n",
		"-u u --invocation=0 -b -1":  "from a2\n",
		// Files.
		"-D " + dir + " -b 1":                                "from a1\nfrom a2\n",
		"-D " + dir + " -b " + testBoot2 + "-1":              "from a1\nfrom a2\n",
		"-D " + dir + " -b all -b 2":                         "from b1\nfrom b2\n",
		"-D " + dir + " -b 1 -b all -n 3":                    "from a2\nfrom b1\nfrom b2\n",
		"-D " + dir + " -u u --invocation=-1":                "from b1\n",
		"-D " + dir + " -u u --invocation=2":                 "from a2\n",
		"-D " + dir + " -u u --invocation=" + a2:             "from a2\n",
		"-D " + dir + " -u u --invocation=" + a2 + "+1":      "from b1\n",
		"-D " + dir + " -u u --invocation=" + a2 + "-1":      "from a1\n",
		"-D " + dir + " -u u --invocation " + a2 + "-1 -b 1": "from a1\n",
	} {
		if got, err := queryLive(t, sock, strings.Fields(args)...); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", args, got, err, want)
		}
	}
	for args, want := range map[string]string{
		"-b 3":                           "out of range",
		"-b -2":                          "out of range",
		"-b foo":                         "not a recognised spec",
		"--invocation=-1":                "requires -u",
		"-u u -u v --invocation=-1":      "one unit",
		"-u u --invocation=-5":           "no such invocation; 1 found",
		"-u u --invocation=" + a2 + "+1": "no such invocation",
	} {
		if got, err := queryLive(t, sock, strings.Fields(args)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %q, %v; want an error with %q", args, got, err, want)
		}
	}
}

// --list-boots and --list-invocations take -n and -r, as journalctl's:
// the window is cut first, and the boots keep their numbers.
func TestListWindows(t *testing.T) {
	dir := writeInvocations(t)
	for args, want := range map[string]string{
		"--list-boots":                         "-1 1 0 2",
		"--list-boots -r":                      "0 2 -1 1",
		"--list-boots -n 1":                    "0 2",
		"--list-boots -n +1":                   "-1 1",
		"--list-boots -n +1 -r":                "-1 1",
		"--list-boots -n 5 -r":                 "0 2 -1 1",
		"--list-boots -n +0":                   "",
		"-u u --list-invocations -n 2":         "b1 b2",
		"-u u --list-invocations -n 2 -r":      "b2 b1",
		"-u u --list-invocations -n +3 -r":     "b1 a2 a1",
		"-u u --list-invocations -b 1 -n 1":    "a2",
		"-u u --list-invocations -b all -n +1": "a1",
	} {
		got, err := queryLive(t, "unused", append(strings.Fields(args), "-D", dir)...)
		var cells []string
		for _, l := range strings.Split(got, "\n") {
			f := strings.Fields(l)
			if len(f) == 0 {
				continue
			}
			if strings.Contains(args, "boots") {
				cells = append(cells, f[0], f[1][:1])
			} else {
				cells = append(cells, f[0][:2])
			}
		}
		if err != nil || strings.Join(cells, " ") != want {
			t.Errorf("%s: %q, %v; want %q", args, got, err, want)
		}
	}
	if _, err := parseArgs([]string{"-n", "+1", "-r"}); err == nil {
		t.Error("-n +1 -r of a plain query accepted")
	}
}

// -b all adds the older boots on disk to the current boot's entries, the
// current boot's once. currentBootDiskDirs gives no directory for a test
// socket, so olderBoots is asked directly.
func TestOlderBoots(t *testing.T) {
	dir := writeInvocations(t)
	currentBootIs(t, testBoot2)
	msgs := func(args, cursorBoot string) string {
		t.Helper()
		opts, err := parseArgs(strings.Fields("-b all " + args))
		if err != nil {
			t.Fatal(err)
		}
		evs, err := olderBoots(opts, []string{dir, filepath.Join(dir, "missing")}, nil, cursorBoot)
		if err != nil {
			return err.Error()
		}
		var out []string
		for _, e := range entries(t, evs) {
			out = append(out, e.Msg)
		}
		return strings.Join(out, "|")
	}
	all, err := olderBoots(options{}, []string{dir}, nil, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("older boots: %d entries, %v", len(all), err)
	}
	for _, c := range []struct{ args, cursorBoot, want string }{
		{"", "", "from a1|from a2"},
		{"-n 1", "", "from a2"},
		{"-g a1", "", "from a1"},
		{"--after-cursor " + formatCursor(all[0]), testBoot1, "from a2"},
		{"-c " + formatCursor(all[0]), testBoot1, "from a1|from a2"},
		// Reading on from the current boot: no older one.
		{fmt.Sprintf("-c s=%d;b=%s", all[0].ts, testBoot2), testBoot2, ""},
	} {
		if got := msgs(c.args, c.cursorBoot); got != c.want {
			t.Errorf("-b all %s: %q, want %q", c.args, got, c.want)
		}
	}
	// The boot ID file is missing: the current boot is the ring's.
	currentBootIDPath = filepath.Join(t.TempDir(), "missing")
	evs, err := olderBoots(options{}, []string{dir}, all[:1], "")
	if err != nil || len(evs) != 2 || entries(t, evs)[0].Msg != "from b1" {
		t.Errorf("no boot ID file: %d entries, %v", len(evs), err)
	}
}

// A query of the system journal: the current boot alone, and with -b all
// the older ones in front of it; a cursor of an older boot goes on into
// this one.
func TestAllBootsLive(t *testing.T) {
	dir := writeInvocations(t)
	systemJournalIn(t, dir)
	currentBootIs(t, testBoot2)
	sock := liveBoot2(t)
	old := defaultSystemSocket
	defaultSystemSocket = sock
	t.Cleanup(func() { defaultSystemSocket = old })
	cur := filepath.Join(t.TempDir(), "cursor")
	now := "from b1\nfrom b2\nfrom ring\n"
	boot1, err := olderBoots(options{}, []string{dir}, nil, "")
	if err != nil || len(boot1) != 2 {
		t.Fatalf("older boots: %d entries, %v", len(boot1), err)
	}
	lastOfBoot1 := formatCursor(boot1[1])
	for _, c := range []struct{ args, want string }{
		{"", now},
		{"-b all", "from a1\nfrom a2\n" + now},
		{"-b all -n 4", "from a2\n" + now},
		{"-b all -n 2", "from b2\nfrom ring\n"},
		{"-b all -n +1", "from a1\n"},
		{"-b -1 -n +1 --cursor-file " + cur, "from a1\n"},
		{"-b all --cursor-file " + cur, "from a2\n" + now},
		{"-b all --cursor-file " + cur, ""},
		// A cursor at the end of boot 1: this boot's entries follow.
		{"-b all --after-cursor " + lastOfBoot1, now},
		{"-u u -b all --invocation=2", "from a2\n"},
		{"-b all -F _PID", "100\n101\n102\n103\n999\n"},
	} {
		if got, err := queryLive(t, sock, strings.Fields(c.args)...); err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q", c.args, got, err, c.want)
		}
	}
}
