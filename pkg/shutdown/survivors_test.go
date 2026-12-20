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

func (p *fakeProcs) remove(pid int) {
	_ = os.RemoveAll(filepath.Join(procRoot, strconv.Itoa(pid)))
}

// kill records the call; SIGKILL ends the process.
func (p *fakeProcs) kill(pid int, sig syscall.Signal) error {
	p.calls = append(p.calls, fmt.Sprintf("%d:%d", pid, sig))
	if pid > 1 && sig == syscall.SIGKILL {
		p.remove(pid)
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
	want := []string{"30:15", "40:15", "30:18", "40:18", "30:9", "40:9"}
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
		want := []string{"-1:15", "-1:18", "-1:9"}
		if !mounted {
			want = []string{"-1:15", "-1:9"}
		}
		if !reflect.DeepEqual(p.calls, want) {
			t.Errorf("/proc %v: signals %v, want %v", mounted, p.calls, want)
		}
	}
}

// An interactive shell ignores SIGTERM and a stopped process does not see
// it: both sat out the grace and were killed, the shell's history and the
// editor's recovery file unwritten. As from systemd, what has a terminal
// gets a SIGHUP too, and everything a SIGCONT.
func TestKillAllHangsUpTerminalsAndWakesTheStopped(t *testing.T) {
	for _, daemon := range []bool{false, true} {
		p := newFakeProcs(t)
		p.add(30, "sleep", 0, 0x400100)
		p.add(40, "bash", 1000, 0x400100)
		stat := fmt.Sprintf("40 (x) y) S 1 40 40 %d 40 %d 0 0 0", 4<<8|1, 0x400100)
		if err := os.WriteFile(filepath.Join(procRoot, "40", "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
		want := []string{"-1:15", "-1:18", "40:1", "-1:9"}
		if daemon {
			p.add(50, "@iscsid", 0, 0x400100)
			want = []string{"30:15", "40:15", "30:18", "40:18", "40:1", "30:9", "40:9"}
		}
		killGracePeriod = 0
		KillAllProcesses(testLogger())
		if !reflect.DeepEqual(p.calls, want) {
			t.Errorf("storage daemon %v: signals %v, want %v", daemon, p.calls, want)
		}
	}
}

// What appears on a terminal after the SIGTERM has none to act on, and is not
// hung up at the end of the shell's wait.
func TestKillAllSparesWhatStartedAfterTheSIGTERM(t *testing.T) {
	const hup, term = 1 << 0, 1 << 14
	p := newFakeProcs(t)
	p.onTerminal(50, 0, 0, term, hup) // the shell
	killFunc = func(pid int, sig syscall.Signal) error {
		if sig == syscall.SIGTERM {
			p.onTerminal(60, 0, 0, 0, 0)
		}
		return p.kill(pid, sig)
	}
	killGracePeriod = 0
	KillAllProcesses(testLogger())
	if want := []string{"-1:15", "-1:18", "50:1", "-1:9"}; !reflect.DeepEqual(p.calls, want) {
		t.Errorf("signals %v, want %v", p.calls, want)
	}
}

// onTerminal gives a fake process a terminal and signal masks.
func (p *fakeProcs) onTerminal(pid int, pending, blocked, ignored, caught uint64) {
	p.t.Helper()
	p.add(pid, "x", 1000, 0x400100)
	for name, text := range map[string]string{
		"stat": fmt.Sprintf("%d (x) S 1 40 40 %d 40 %d 0 0 0", pid, 4<<8|1, 0x400100),
		"status": fmt.Sprintf("Name:\tx\nSigPnd:\t%016x\nShdPnd:\t%016x\nSigBlk:\t%016x\nSigIgn:\t%016x\nSigCgt:\t%016x\n",
			0, pending, blocked, ignored, caught),
	} {
		if err := os.WriteFile(filepath.Join(procRoot, strconv.Itoa(pid), name), []byte(text), 0o644); err != nil {
			p.t.Fatal(err)
		}
	}
}

// A program that saves its work on SIGTERM has the time for it: the hangup
// that ends an interactive shell, and with it what was started from there,
// comes once no such program is left. One that never ends does not take the
// shell's time to write its history, and is not hung up itself if it would
// die of that.
func TestKillAllLetsATerminalProgramSave(t *testing.T) {
	const hup, term = 1 << 0, 1 << 14
	for _, c := range []struct {
		name                              string
		pending, blocked, ignored, caught uint64
		holds, hangup                     bool
	}{
		{"saves on SIGTERM", 0, 0, 0, term, true, false},
		{"handles both", 0, 0, 0, term | hup, true, true},
		{"saves on SIGTERM, ignores SIGHUP", 0, 0, hup, term, true, true},
		{"waits for SIGTERM", 0, term, 0, 0, true, false},
		{"waits for both", 0, term | hup, 0, 0, true, true},
		{"has yet to see it", term, 0, 0, 0, true, false},
		{"another shell", 0, 0, term, hup, false, true},
		{"neither", 0, 0, 0, 0, false, true},
	} {
		for _, ends := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, ends %v", c.name, ends), func(t *testing.T) {
				p := newFakeProcs(t)
				p.onTerminal(40, c.pending, c.blocked, c.ignored, c.caught)
				p.onTerminal(50, 0, 0, term, hup) // the shell
				killGracePeriod = 0
				want := []string{"-1:15", "-1:18", "40:1", "50:1", "-1:9"}
				if !c.hangup {
					want = []string{"-1:15", "-1:18", "50:1", "-1:9"}
				}
				if ends && c.holds {
					// Gone at the third look, the shell at its SIGHUP.
					killGracePeriod = time.Hour
					looks, origReap := 0, reapFunc
					t.Cleanup(func() { reapFunc = origReap })
					reapFunc = func() {
						if looks++; looks == 3 {
							if len(p.calls) != 2 {
								t.Errorf("signals %v while it saves", p.calls)
							}
							p.remove(40)
						}
					}
					killFunc = func(pid int, sig syscall.Signal) error {
						if pid == 50 {
							p.remove(50)
						}
						return p.kill(pid, sig)
					}
					want = []string{"-1:15", "-1:18", "50:1", "-1:9"}
				}
				KillAllProcesses(testLogger())
				if !reflect.DeepEqual(p.calls, want) {
					t.Errorf("signals %v, want %v", p.calls, want)
				}
			})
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
