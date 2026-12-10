package main

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// A non-root boot-time report goes to the system manager's read-only
// socket unless --user, a socket path or the env names another target.
func TestReadOnlyBootSocket(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root always uses the system's main socket")
	}
	t.Setenv("DINIT_SOCKET_PATH", "")
	t.Setenv("SLINIT_SOCKET_PATH", "")
	const ro = "/run/slinit-ro.socket"
	for _, c := range []struct {
		cmd      string
		args     []string
		sock     string
		sys, usr bool
		want     string
		explicit bool
	}{
		{cmd: "boot-time", want: ro},
		{cmd: "boot-time", sys: true, want: ro, explicit: true},
		{cmd: "analyze", want: ro},
		{cmd: "analyze", args: []string{"blame"}, want: ro},
		{cmd: "analyze", args: []string{"critical-chain", "x"}},
		{cmd: "analyze", args: []string{"plot"}, want: ro},
		{cmd: "analyze", args: []string{"dot"}},
		{cmd: "boot-time", usr: true},
		{cmd: "boot-time", sock: "/tmp/x"},
		{cmd: "list"},
		{cmd: "status", args: []string{"boot"}},
		// The lists and the overview: with --system only.
		{cmd: "list", sys: true, want: ro, explicit: true},
		{cmd: "ls", args: []string{"--failed"}, sys: true, want: ro, explicit: true},
		{cmd: "status", sys: true, want: ro, explicit: true},
		{cmd: "is-system-running", sys: true, want: ro, explicit: true},
		{cmd: "is-system-running", args: []string{"--wait"}, sys: true},
		{cmd: "is-system-running"},
		{cmd: "status", args: []string{"boot"}, sys: true, want: ro, explicit: true},
		{cmd: "status", args: []string{"a", "b", "c"}, sys: true},
		{cmd: "status", args: []string{"-l", "boot"}, sys: true},
		{cmd: "list", args: []string{"--bogus"}, sys: true},
		// --json and -j (since 4.17.0), in each spelling.
		{cmd: "list", args: []string{"--json=short"}, sys: true, want: ro, explicit: true},
		{cmd: "list", args: []string{"--failed", "-j"}, sys: true, want: ro, explicit: true},
		{cmd: "status", args: []string{"--json", "pretty", "a", "b"}, sys: true, want: ro, explicit: true},
		{cmd: "status", args: []string{"-j", "a", "b", "c"}, sys: true},
		{cmd: "status", args: []string{"--json=short", "-l", "a"}, sys: true},
		{cmd: "status", args: []string{"--json"}, sys: true},
		{cmd: "list", sys: true, usr: true},
	} {
		got, explicit := readOnlyBootSocket(c.cmd, c.args, c.sock, c.sys, c.usr)
		if got != c.want || explicit != c.explicit {
			t.Errorf("%s %v sock=%q sys=%v usr=%v: got (%q, %v), want (%q, %v)",
				c.cmd, c.args, c.sock, c.sys, c.usr, got, explicit, c.want, c.explicit)
		}
	}
	t.Setenv("SLINIT_SOCKET_PATH", "/tmp/y")
	if got, _ := readOnlyBootSocket("boot-time", nil, "", false, false); got != "" {
		t.Errorf("SLINIT_SOCKET_PATH set: got %q, want the env's socket", got)
	}
}

// An older system manager's read-only socket refuses the list: the
// error says why instead of "unexpected reply: 52".
func TestReadOnlyRefusalExplained(t *testing.T) {
	got := readOnlyRefusal(fmt.Errorf("unexpected reply: %d", control.RplyBadReq), "list").Error()
	if !strings.Contains(got, "older than this slinitctl") || !strings.Contains(got, "list") {
		t.Errorf("got %q", got)
	}
	other := fmt.Errorf("unexpected reply: 99")
	if readOnlyRefusal(other, "list") != other {
		t.Error("another error was rewritten")
	}
}
