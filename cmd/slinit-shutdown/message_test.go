package main

import (
	"net"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// `shutdown now MESSAGE` dropped the message without a word; systemd and
// sysvinit put it in the warning.
func TestShutdownNowSendsItsMessage(t *testing.T) {
	for _, c := range []struct {
		args []string
		rply uint8
		wall bool
	}{
		{[]string{"shutdown", "-r", "now", "disk", "swap"}, control.RplyACK, true},
		{[]string{"shutdown", "-r", "now", "disk", "swap"}, control.RplyBadReq, true}, // refused: the reboot goes on
		{[]string{"shutdown", "-r", "--no-wall", "now", "disk", "swap"}, control.RplyACK, false},
		{[]string{"shutdown", "-r", "now"}, control.RplyACK, false},
	} {
		out, err := runCommand(t, c.args, func(conn net.Conn) {
			answer(t, conn, control.RplyCPVersion, versionReply())
			if c.wall {
				if cmd, p := answer(t, conn, c.rply, nil); cmd != control.CmdWallNotice || !strings.Contains(string(p), "disk swap") {
					t.Errorf("%q: request %d %q, want the warning with the message", c.args, cmd, p)
				}
			}
			if cmd, _ := answer(t, conn, control.RplyACK, nil); cmd != control.CmdShutdown {
				t.Errorf("%q: request %d, want the shutdown", c.args, cmd)
			}
		})
		if err != nil {
			t.Errorf("%q: %v\n%s", c.args, err, out)
		}
	}
}
