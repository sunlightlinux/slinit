package control

import (
	"encoding/binary"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// An action ran in the process group of PID 1, so one that signals its
// group (`trap 'kill 0' EXIT`) signalled PID 1 with it, and a SIGTERM to
// PID 1 reboots the machine.
func TestRunActionHasAProcessGroupOfItsOwn(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	svc := service.NewProcessService(server.services, "a")
	svc.Record().SetExtraCommands(map[string][]string{
		// The shell's own line of /proc, read by the shell itself.
		"group": {"/bin/sh", "-c", `read -r pid comm state ppid pgrp rest </proc/$$/stat; echo "$pgrp"`},
	})
	server.services.AddService(svc)
	conn := connectTest(t, sockPath)
	defer conn.Close()
	_, p := request(t, conn, CmdLoadService, EncodeServiceName("a"))
	if len(p) < 5 {
		t.Fatal("load: no handle")
	}
	h := binary.LittleEndian.Uint32(p[1:5])
	rply, out := request(t, conn, CmdRunAction, append(EncodeHandle(h), EncodeServiceName("group")...))
	if rply != RplyActionOutput {
		t.Fatalf("rply = %d (%s)", rply, out)
	}
	pgrp, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pgrp <= 0 {
		t.Fatalf("process group %q: %v", out, err)
	}
	if pgrp == syscall.Getpgrp() {
		t.Errorf("the action runs in slinit's own process group (%d)", pgrp)
	}
}
