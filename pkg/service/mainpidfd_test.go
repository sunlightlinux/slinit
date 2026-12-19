package service

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
	"golang.org/x/sys/unix"
)

// mainPIDFDService is a started service with two processes: its main one
// and a child, whose pid is returned.
func mainPIDFDService(t *testing.T) (svc *ProcessService, child int, logger *testLogger) {
	t.Helper()
	set, logger := newTestSet()
	out := filepath.Join(t.TempDir(), "pid")
	svc = NewProcessService(set, "mpfd")
	svc.SetCommand([]string{"/bin/sh", "-c", "sleep 300 & echo $! > " + out + ".tmp; mv " + out + ".tmp " + out + "; wait"})
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	t.Cleanup(func() {
		set.StopService(svc)
		mustReachState(t, svc, StateStopped)
	})
	waitUntil(t, "the child", fileExists(out))
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if child, err = strconv.Atoi(strings.TrimSpace(string(b))); err != nil {
		t.Fatal(err)
	}
	return svc, child, logger
}

// MAINPIDFDID= ties the pid of MAINPID= to one process: a pid that went to
// another one since the message was written is refused.
func TestMainPIDFDID(t *testing.T) {
	svc, child, logger := mainPIDFDService(t)
	id, ok := process.PidfdID(child)
	if !ok {
		t.Skip("this kernel has no pidfd inode ids")
	}
	main := svc.PID()
	for _, v := range []string{strconv.FormatUint(id+1, 10), "x"} {
		svc.Record().handleNotify(process.ParseNotifyMessage([]byte("MAINPID="+strconv.Itoa(child)+"\nMAINPIDFDID="+v)), nil)
		if svc.PID() != main {
			t.Fatalf("MAINPIDFDID=%s, not the process's %d: adopted", v, id)
		}
	}
	if !logger.hasError("MAINPID=") {
		t.Error("the refusal is not logged")
	}
	svc.Record().handleNotify(process.ParseNotifyMessage([]byte("MAINPID="+strconv.Itoa(child)+"\nMAINPIDFDID="+strconv.FormatUint(id, 10))), nil)
	if svc.PID() != child {
		t.Errorf("main pid %d, want %d", svc.PID(), child)
	}
	// Back to the launched process: the same check.
	id, _ = process.PidfdID(main)
	svc.Record().handleNotify(process.ParseNotifyMessage([]byte("MAINPID="+strconv.Itoa(main)+"\nMAINPIDFDID="+strconv.FormatUint(id+1, 10))), nil)
	if svc.PID() != child {
		t.Error("the launched process taken back with another's MAINPIDFDID=")
	}
	svc.Record().handleNotify(process.ParseNotifyMessage([]byte("MAINPID="+strconv.Itoa(main)+"\nMAINPIDFDID="+strconv.FormatUint(id, 10))), nil)
	if svc.PID() != main {
		t.Errorf("main pid %d, want the launched %d back", svc.PID(), main)
	}
}

// MAINPIDFD=1 names the process by the pidfd sent along, and wins over
// MAINPID=.
func TestMainPIDFD(t *testing.T) {
	svc, child, _ := mainPIDFDService(t)
	main := svc.PID()
	pidfd := func(pid int) *os.File {
		t.Helper()
		fd, err := unix.PidfdOpen(pid, 0)
		if err != nil {
			t.Skip(err)
		}
		return os.NewFile(uintptr(fd), "pidfd")
	}
	msg := process.ParseNotifyMessage([]byte("MAINPIDFD=1\nMAINPID=" + strconv.Itoa(os.Getpid())))
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	for what, fds := range map[string][]*os.File{
		"none": nil, "two": {pidfd(child), pidfd(child)}, "no pidfd": {null}, "a stranger's": {pidfd(os.Getppid())},
	} {
		svc.Record().handleNotify(msg, fds)
		if svc.PID() != main {
			t.Fatalf("%s: main pid changed to %d", what, svc.PID())
		}
	}
	svc.Record().handleNotify(msg, []*os.File{pidfd(child)})
	if svc.PID() != child {
		t.Errorf("main pid %d, want %d", svc.PID(), child)
	}
}
