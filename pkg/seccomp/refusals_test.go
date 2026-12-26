//go:build linux

package seccomp

import (
	"testing"

	"golang.org/x/sys/unix"
)

// A syscall with an action of its own (uname:EPERM) gets that action and
// not the filter's, in an allow-list and in a deny-list, whichever way
// the program is asked.
func TestCompileRefusals(t *testing.T) {
	eperm, eilseq := ErrnoAction(unix.EPERM), ErrnoAction(unix.EILSEQ)
	for _, c := range []struct {
		items []string
		def   Action
		want  map[string]Action
	}{
		{[]string{"@system-service", "uname:EILSEQ"}, ActionKill,
			map[string]Action{"uname": eilseq, "read": ActionAllow, "mount": ActionKill}},
		{[]string{"uname:EILSEQ", "@system-service"}, ActionKill, // the last one counts
			map[string]Action{"uname": ActionAllow}},
		{[]string{"~uname:EILSEQ", "mount", "@swap:0"}, eperm,
			map[string]Action{"uname": eilseq, "mount": eperm, "swapon": ErrnoAction(0), "read": ActionAllow}},
		{[]string{"~uname:kill"}, eperm, map[string]Action{"uname": ActionKill, "read": ActionAllow}},
		{[]string{"~uname:EPERM"}, ActionLog, map[string]Action{"uname": eperm, "read": ActionAllow}},
		// @default out of an allow-list, and nothing left in it: still a
		// list, and it must not open the filter.
		{[]string{"@default:EPERM"}, ActionKill,
			map[string]Action{"execve": eperm, "read": ActionKill}},
	} {
		f, err := Build(c.items, ModeAllow, []string{"native"}, c.def, nil)
		if err != nil {
			t.Fatalf("%q: %v", c.items, err)
		}
		prog, err := Compile(f)
		if err != nil {
			t.Fatalf("%q: %v", c.items, err)
		}
		for name, want := range c.want {
			if got := runBPF(t, prog, nrOf(t, name)); got != want {
				t.Errorf("%q: %s returns %#x, want %#x", c.items, name, got, want)
			}
			if got := f.Denies(name); got != (want != ActionAllow) {
				t.Errorf("%q: Denies(%s) = %v", c.items, name, got)
			}
		}
	}
	for _, bad := range []string{"uname:", "uname:EWHAT", "uname:4096", "uname:-1", "uname:log", "nosuchcall:EPERM", ":EPERM"} {
		if _, err := Build([]string{"~" + bad}, ModeAllow, nil, ActionKill, nil); err == nil {
			t.Errorf("%q builds, want an error", bad)
		}
	}
}
