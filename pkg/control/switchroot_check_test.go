package control

import (
	"errors"
	"strings"
	"testing"
)

// nothing, and a mistyped root read as a switch under way.
func TestSwitchRootCheckSeesTheRequest(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	called := make(chan struct{}, 1)
	server.SwitchRootReady = func(newroot, newinit string) error {
		if newroot == "/r" && newinit == "/i" {
			return errors.New("newroot: no such directory")
		}
		return nil
	}
	server.SwitchRootFunc = func(string, string) error {
		called <- struct{}{}
		return nil
	}
	conn := connectTest(t, sockPath)
	defer conn.Close()
	rply, msg := request(t, conn, CmdSwitchRoot, []byte{2, 0, '/', 'r', 2, 0, '/', 'i'})
	if rply != RplyBadReq || !strings.Contains(string(msg), "no such directory") {
		t.Errorf("reply %d %q, want BadReq with the reason", rply, msg)
	}
	if len(called) != 0 {
		t.Error("switch attempted")
	}
}
