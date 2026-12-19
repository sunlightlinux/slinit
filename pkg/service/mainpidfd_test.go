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

// What MAINPIDFD=1 is refused for is counted and logged as MAINPID='s
// refusals are: a sender that repeats it is heard out for a burst.
func TestMainPIDFDRefusalsAreBounded(t *testing.T) {
	svc, child, logger := mainPIDFDService(t)
	count := func() int {
		logger.mu.Lock()
		defer logger.mu.Unlock()
		return len(logger.errors)
	}
	before := count()
	for range 200 {
		svc.Record().handleNotify(process.ParseNotifyMessage([]byte("MAINPIDFD=1")), nil)
		// No pid at all, with an id: a refusal like any.
		svc.Record().handleNotify(process.ParseNotifyMessage([]byte("MAINPID=x\nMAINPIDFDID=7")), nil)
	}
	if n := count() - before; n != 2 {
		t.Errorf("%d error lines for 400 messages, want the reason and the notice that the rest is ignored", n)
	}
	if !logger.hasError("MAINPIDFD=1 from pid") || logger.hasError("is not a pid") {
		t.Error("the reason logged is not MAINPIDFD='s")
	}
	if svc.PID() == child {
		t.Error("the child was adopted")
	}
}

// An id does not make a pid of what is none.
func TestMainPIDFDIDWithoutAPid(t *testing.T) {
	svc, _, logger := mainPIDFDService(t)
	svc.Record().handleNotify(process.ParseNotifyMessage([]byte("MAINPID=x\nMAINPIDFDID=7")), nil)
	if !logger.hasError("is not a pid") {
		t.Error("MAINPID=x with an id: not refused")
	}
}

// The pidfd of MAINPIDFD=1 is not for FDSTORE=1 in the same message, adopted
// or not, and is closed.
func TestMainPIDFDIsNotStored(t *testing.T) {
	svc, child, _ := mainPIDFDService(t)
	svc.Record().SetFDStoreMax(4)
	for _, pid := range []int{os.Getppid(), child} {
		fd, err := unix.PidfdOpen(pid, 0)
		if err != nil {
			t.Skip(err)
		}
		f := os.NewFile(uintptr(fd), "pidfd")
		svc.Record().handleNotify(process.ParseNotifyMessage([]byte("MAINPIDFD=1\nFDSTORE=1")), []*os.File{f})
		if n := svc.Record().FDStore().Len(); n != 0 {
			t.Errorf("%d descriptors stored", n)
		}
		waitUntil(t, "the pidfd to be closed", func() bool { return f.Close() != nil })
	}
	if svc.PID() != child {
		t.Error("the child was not adopted")
	}
}
