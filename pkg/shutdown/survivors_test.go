package shutdown

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// fakeProcs is a /proc of its own, with this process as PID 1.
type fakeProcs struct {
	t     *testing.T
	calls []string
}

func newFakeProcs(t *testing.T) *fakeProcs {
	t.Helper()
	p := &fakeProcs{t: t}
	origRoot, origGetpid, origKill := procRoot, getpidFunc, killFunc
	origGrace, origPoll := killGracePeriod, killPollInterval
	t.Cleanup(func() {
		procRoot, getpidFunc, killFunc = origRoot, origGetpid, origKill
		killGracePeriod, killPollInterval = origGrace, origPoll
	})
	procRoot = t.TempDir()
	getpidFunc = func() int { return 1 }
	killPollInterval = time.Millisecond
	killFunc = p.kill
	p.add(1, "/sbin/init", 0, 0x400100)
	return p
}

func (p *fakeProcs) add(pid int, argv0 string, uid int, flags uint) {
	p.t.Helper()
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
	if err := os.Mkdir(dir, 0o755); err != nil {
		p.t.Fatal(err)
	}
	for name, text := range map[string]string{
		"cmdline": argv0 + "\x00--foreground\x00",
		"status":  fmt.Sprintf("Name:\tx\nUid:\t%d\t0\t0\t0\n", uid),
		"stat":    fmt.Sprintf("%d (x) S 1 1 1 0 -1 %d 0 0 0", pid, flags),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			p.t.Fatal(err)
		}
	}
}

// kill records the call; SIGKILL ends the process.
func (p *fakeProcs) kill(pid int, sig syscall.Signal) error {
	p.calls = append(p.calls, fmt.Sprintf("%d:%d", pid, sig))
	if pid > 1 && sig == syscall.SIGKILL {
		_ = os.RemoveAll(filepath.Join(procRoot, strconv.Itoa(pid)))
	}
	return nil
}

// A root storage daemon ('@' in front of argv[0]) was killed with the
// rest, and what had to be written to / after it waited for good.
func TestKillAllSparesRootsStorageDaemons(t *testing.T) {
	p := newFakeProcs(t)
	p.add(20, "@sbin/mdmon", 0, 0x400100)
	p.add(30, "@not-root", 1000, 0x400100) // the '@' alone protects nobody
	p.add(40, "sleep", 0, 0x400100)
	p.add(50, "@kworker", 0, 0x208040) // a kernel thread
	killGracePeriod = 5 * time.Millisecond
	KillAllProcesses(testLogger())
	want := []string{"30:15", "40:15", "30:9", "40:9"}
	if !reflect.DeepEqual(p.calls, want) {
		t.Errorf("signals %v, want %v", p.calls, want)
	}
}

// What is forked while the processes are signalled one by one is found.
func TestKillAllFindsWhatWasForkedMeanwhile(t *testing.T) {
	p := newFakeProcs(t)
	p.add(20, "@iscsid", 0, 0x400100)
	p.add(30, "forker", 0, 0x400100)
	killFunc = func(pid int, sig syscall.Signal) error {
		if pid == 30 && sig == syscall.SIGKILL {
			p.add(31, "child", 0, 0x400100)
		}
		return p.kill(pid, sig)
	}
	killGracePeriod = 0
	KillAllProcesses(testLogger())
	if got := p.calls[len(p.calls)-1]; got != "31:9" {
		t.Errorf("signals %v, want 31 killed last", p.calls)
	}
}

// With no such daemon the sweep stays one kill(-1), and so it does when
// /proc does not tell.
func TestKillAllIsOneCallWithoutStorageDaemons(t *testing.T) {
	for _, mounted := range []bool{true, false} {
		p := newFakeProcs(t)
		p.add(30, "sleep", 0, 0x400100)
		if !mounted {
			procRoot = filepath.Join(t.TempDir(), "none")
		}
		killGracePeriod = 0
		KillAllProcesses(testLogger())
		if want := []string{"-1:15", "-1:9"}; !reflect.DeepEqual(p.calls, want) {
			t.Errorf("/proc %v: signals %v, want %v", mounted, p.calls, want)
		}
	}
}

// The grace is not spent waiting for a process that is to stay.
func TestStorageDaemonIsNotWaitedFor(t *testing.T) {
	p := newFakeProcs(t)
	p.add(20, "@mdmon", 0, 0x400100)
	if userProcessesLeft() {
		t.Error("a storage daemon counts as a process to wait for")
	}
	p.add(30, "sleep", 0, 0x400100)
	if !userProcessesLeft() {
		t.Error("an ordinary process does not")
	}
}
