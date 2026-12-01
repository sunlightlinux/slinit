package main

import (
	"bytes"
	"fmt"
	"math/rand"
	"os/exec"
	"strings"
	"testing"
)

// inputs is a deterministic corpus: paths in every shape systemd's
// path handling cares about, bytes that need escaping, escapes good and
// broken, instance names, and names long enough to be hashed.
func inputs() []string {
	in := []string{
		"/", "", "///", "/dev/sda1", "/dev/sda1/", "dev/sda1", "/foo//bar", "/foo/./bar", "/foo/../bar",
		"/../foo", "/./", ".", "..", "/.dotdir", ".dotdir", "/home/user/My Documents", "a b/c",
		"ab+-c.a/bc@foo.service", "foo@bar.service", "foo@.service", "@foo.service", "foo.service",
		"foo@dev-sda1.service", `foo-bar\x2dbaz`, `\x2`, `\x`, `\xzz`, `\x00`, `\X41`, `a\b`, "-", "--",
		"foo--bar", "üxknürz", "_____##@;;;,,,##----.....service", "foo*", "foo?.service", "foo[1]",
		"/sys/class/net/eth0", "/dev/..", "/dev/", "/sys", "foo.mount", "foo.nope", "x@y@z.timer",
		"/" + strings.Repeat("a", 300), "/dev/" + strings.Repeat("b", 300), strings.Repeat("c", 260),
		strings.Repeat("d/", 140),
	}
	r := rand.New(rand.NewSource(1))
	const alphabet = "abcXYZ019-_.:/@\\x2d \t#;%ü+*?[]"
	for i := 0; i < 250; i++ {
		n := 1 + r.Intn(14)
		var b strings.Builder
		if r.Intn(3) == 0 {
			b.WriteByte('/')
		}
		for j := 0; j < n; j++ {
			b.WriteByte(alphabet[r.Intn(len(alphabet))])
		}
		in = append(in, b.String())
	}
	return in
}

var optionSets = [][]string{
	nil,
	{"--unesc"},
	{"--suf=service"},
	{"--inst", "-u"},
	{"-up"},
	{"-p"},
	{"-u"},
	{"-u", "-p"},
	{"-m"},
	{"--suffix=service"},
	{"--suffix=mount", "-p"},
	{"--template=foo@.service"},
	{"--template=foo@.service", "-p"},
	{"-u", "--instance"},
	{"-u", "--instance", "-p"},
	{"-u", "--template=foo@.service"},
}

// slinit-escape answers as systemd-escape does, output, messages and
// exit status alike, for every option set the tool has over the corpus.
// Skipped where systemd-escape is not installed.
func TestSameAsSystemdEscape(t *testing.T) {
	sd, err := exec.LookPath("systemd-escape")
	if err != nil {
		t.Skip("systemd-escape not installed")
	}
	// systemd before 263 unescaped \x00 into the name; 263
	// (fb89c26f3f, "unit-name: Reject escaped NUL bytes") refuses it, and
	// so does slinit (pkg/unitname tests it). Compare that input only
	// with a systemd that has the fix.
	out, _ := exec.Command(sd, "--version").Output()
	var major int
	fmt.Sscanf(strings.TrimPrefix(string(out), "systemd "), "%d", &major)
	diffs := 0
	for _, opts := range optionSets {
		for _, in := range inputs() {
			if major < 263 && strings.Contains(in, `\x00`) {
				continue
			}
			args := append([]string{}, opts...)
			if strings.HasPrefix(in, "-") {
				// An argument that looks like an option: past "--", as a
				// script passing a string it does not control must.
				args = append(args, "--")
			}
			args = append(args, in)
			var so, se bytes.Buffer
			code := run(args, strings.NewReader(""), &so, &se)

			cmd := exec.Command(sd, args...)
			var wo, we bytes.Buffer
			cmd.Stdout, cmd.Stderr = &wo, &we
			wcode := 0
			if err := cmd.Run(); err != nil {
				ee, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatal(err)
				}
				wcode = ee.ExitCode()
			}
			if so.String() != wo.String() || code != wcode || se.String() != we.String() {
				diffs++
				if diffs <= 15 {
					t.Errorf("%q:\n ours     %d %q %q\n systemd  %d %q %q", args, code, so.String(), se.String(),
						wcode, wo.String(), we.String())
				}
			}
		}
	}
	if diffs > 15 {
		t.Errorf("%d differences in all", diffs)
	}
}

// --stdin: one result per line, lines ended as systemd's read_line ends
// them.
func TestStdin(t *testing.T) {
	var so, se bytes.Buffer
	if code := run([]string{"--stdin", "-p"}, strings.NewReader("/dev/sda1\n/home/a b\r\n/x\r/y\x00/z"), &so, &se); code != 0 {
		t.Fatalf("exit %d: %s", code, se.String())
	}
	if got, want := so.String(), "dev-sda1\nhome-a\\x20b\nx\ny\nz\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// Combined line ends are one, as read_line_full reads them.
	so.Reset()
	if code := run([]string{"--stdin"}, strings.NewReader("a\n\rb\n\x00c\r\n\x00d\n\ne"), &so, &se); code != 0 {
		t.Fatalf("exit %d: %s", code, se.String())
	}
	if got, want := so.String(), "a\nb\nc\nd\n\ne\n"; got != want {
		t.Errorf("combined ends: got %q, want %q", got, want)
	}
	if code := run([]string{"--stdin", "x"}, strings.NewReader(""), &so, &se); code != 1 {
		t.Errorf("--stdin with an argument: exit %d", code)
	}
}
