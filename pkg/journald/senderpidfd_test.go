package journald

import (
	"encoding/binary"
	"os"
	"os/exec"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"golang.org/x/sys/unix"
)

// The sender has exited and its pid is another process's (the test's) when
// /proc is read: the event gets the pid and nobody's name.
func TestStampDoesNotNameAReusedPID(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	fd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if err != nil {
		t.Skipf("no pidfd_open: %v", err)
	}
	defer unix.Close(fd)
	oob := credOOB(os.Getpid(), 4300)
	evt := &journal.Event{Msg: "m"}
	stampFromSCM(evt, oob)
	if evt.Comm == "" || evt.Exe == "" || evt.Cmdline == "" {
		t.Fatalf("no identity for a live sender: %+v", evt)
	}
	b := make([]byte, unix.CmsgSpace(4))
	binary.NativeEndian.PutUint64(b, uint64(unix.CmsgLen(4)))
	binary.NativeEndian.PutUint32(b[8:], unix.SOL_SOCKET)
	binary.NativeEndian.PutUint32(b[12:], unix.SCM_PIDFD)
	binary.NativeEndian.PutUint32(b[16:], uint32(fd))
	evt = &journal.Event{Msg: "m"}
	stampFromSCM(evt, append(oob, b...))
	if evt.Pid != os.Getpid() || evt.Comm != "" || evt.Exe != "" || evt.Cmdline != "" {
		t.Errorf("a reused pid was named: pid %d %q %q %q", evt.Pid, evt.Comm, evt.Exe, evt.Cmdline)
	}
}
