package config

import (
	"slices"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/seccomp"
	"golang.org/x/sys/unix"
)

// Repeated SystemCallFilter= lines were emitted one per line and the
// parser appended them, so the common
//
//	SystemCallFilter=@system-service
//	SystemCallFilter=~@privileged @resources
//
// became "@system-service ~@privileged @resources", which seccomp.Build
// refuses (~ only on the first item): the unit loaded and its service
// could not start. systemd merges the lines: the second takes its
// syscalls out of the allow-list.
func TestSystemdSyscallFilterLinesMerge(t *testing.T) {
	build := func(unit string) *seccomp.Filter {
		t.Helper()
		desc, _ := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+unit+"\n")
		f, err := seccomp.Build(desc.SystemCallFilter, seccomp.ModeAllow, nil, seccomp.ActionKill, nil)
		if err != nil {
			t.Fatalf("%q: %v (filter %q)", unit, err, desc.SystemCallFilter)
		}
		return f
	}

	f := build("SystemCallFilter=@system-service\nSystemCallFilter=~@privileged @resources")
	if f.Mode != seccomp.ModeAllow {
		t.Errorf("allow-list then ~ became mode %v", f.Mode)
	}
	for name, want := range map[string]bool{
		"read": true, "openat": true, "execve": true,
		"setuid": false, "chown": false, "setrlimit": false, "sched_setaffinity": false,
	} {
		if got := slices.Contains(f.Syscalls, name); got != want {
			t.Errorf("@system-service ~@privileged @resources: %s allowed = %v, want %v", name, got, want)
		}
	}

	// Two deny lines join into one deny-list.
	f = build("SystemCallFilter=~@mount\nSystemCallFilter=~@debug")
	if f.Mode != seccomp.ModeDeny || !slices.Contains(f.Syscalls, "mount") || !slices.Contains(f.Syscalls, "ptrace") {
		t.Errorf("~@mount + ~@debug: mode %v, syscalls %v", f.Mode, f.Syscalls)
	}

	// A deny-list then an allow line lets that syscall through again.
	f = build("SystemCallFilter=~@mount\nSystemCallFilter=mount")
	if f.Mode != seccomp.ModeDeny || slices.Contains(f.Syscalls, "mount") || !slices.Contains(f.Syscalls, "umount2") {
		t.Errorf("~@mount + mount: mode %v, syscalls %v", f.Mode, f.Syscalls)
	}

	// An empty line resets.
	desc, _ := convertWarns(t, "[Service]\nExecStart=/bin/true\nSystemCallFilter=~@mount\nSystemCallFilter=\nSystemCallFilter=@basic-io\n")
	if len(desc.SystemCallFilter) != 1 || desc.SystemCallFilter[0] != "@basic-io" {
		t.Errorf("reset then @basic-io: %q", desc.SystemCallFilter)
	}

	// What a later line takes out of @default, which slinit's allow-list
	// always admits, is refused too: with the action the rest gets.
	f = build("SystemCallFilter=@system-service\nSystemCallFilter=~@sandbox\nSystemCallErrorNumber=EACCES")
	if act := f.Refusals["seccomp"]; !f.Denies("seccomp") || act != seccomp.ErrnoAction(unix.EACCES) || f.Denies("execve") {
		t.Errorf("@system-service ~@sandbox: seccomp denied %v with %#x, execve denied %v", f.Denies("seccomp"), act, f.Denies("execve"))
	}

	// A call taken away with an errno of its own, as in systemd's
	// test-execute units; the last item naming it counts.
	for unit, want := range map[string]seccomp.Action{
		"SystemCallFilter=~uname:EILSEQ":                                   seccomp.ErrnoAction(unix.EILSEQ),
		"SystemCallFilter=~uname:255":                                      seccomp.ErrnoAction(255),
		"SystemCallFilter=~uname:kill":                                     seccomp.ActionKill,
		"SystemCallFilter=~uname:ENOENT uname:EILSEQ":                      seccomp.ErrnoAction(unix.EILSEQ),
		"SystemCallFilter=@system-service\nSystemCallFilter=~uname:EILSEQ": seccomp.ErrnoAction(unix.EILSEQ),
		"SystemCallFilter=@system-service\nSystemCallFilter=~uname:EILSEQ\nSystemCallFilter=~@known:EPERM": seccomp.ErrnoAction(unix.EPERM),
		"SystemCallFilter=@system-service\nSystemCallFilter=~uname:EILSEQ\nSystemCallFilter=uname":         0,
		"SystemCallFilter=~uname:EILSEQ\nSystemCallFilter=uname read":                                      0,
	} {
		f := build(unit)
		if got := f.Refusals["uname"]; got != want || f.Denies("uname") != (want != 0) {
			t.Errorf("%q: uname denied %v with %#x, want %#x", unit, f.Denies("uname"), got, want)
		}
	}
}
