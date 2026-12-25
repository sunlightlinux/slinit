package shutdown

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// shellSession is an interactive bash on a terminal of its own, and what it
// runs. The sweep sees nothing else in its /proc, and what it sends, -1
// included, goes only to processes of that session.
type shellSession struct {
	t    *testing.T
	pid  int
	dir  string
	tty  *os.File
	gone chan struct{}
}

func startShellSession(t *testing.T) *shellSession {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash here")
	}
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pty here: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	s := &shellSession{t: t, dir: t.TempDir(), tty: master, gone: make(chan struct{})}
	cmd := exec.Command(bash, "--norc", "--noprofile", "-i")
	cmd.Dir = s.dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + s.dir, "HISTFILE=" + s.dir + "/history", "TERM=dumb"}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	err = cmd.Start()
	slave.Close()
	if err != nil {
		t.Fatal(err)
	}
	s.pid = cmd.Process.Pid
	go func() { _ = cmd.Wait(); close(s.gone) }()
	go func() { // what it prints, so that it never waits for a reader
		buf := make([]byte, 4096)
		for {
			if _, err := master.Read(buf); err != nil {
				return
			}
		}
	}()

	newFakeProcs(t) // puts the seams back, and has PID 1 in its /proc
	killPollInterval = 5 * time.Millisecond
	killFunc = s.kill
	origReap := reapFunc
	reapFunc = func() { origReap(); s.show() } // at every look, as /proc is
	t.Cleanup(func() {
		reapFunc = origReap
		_ = s.kill(-1, syscall.SIGKILL)
		<-s.gone
		master.Close()
	})
	return s
}

// show puts the processes of the session in the sweep's /proc.
func (s *shellSession) show() {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		s.t.Fatal(err)
	}
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil && s.mine(pid) {
			_ = os.Symlink(filepath.Join("/proc", e.Name()), filepath.Join(procRoot, e.Name()))
		}
	}
}

func (s *shellSession) mine(pid int) bool {
	if pid <= 1 || pid == os.Getpid() {
		return false
	}
	sid, err := unix.Getsid(pid)
	return err == nil && sid == s.pid
}

func (s *shellSession) kill(pid int, sig syscall.Signal) error {
	s.show()
	if pid != -1 {
		if !s.mine(pid) {
			return syscall.ESRCH
		}
		return syscall.Kill(pid, sig)
	}
	entries, _ := os.ReadDir(procRoot)
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil && s.mine(pid) {
			_ = syscall.Kill(pid, sig)
		}
	}
	return nil
}

// run types a command and waits for the file it makes.
func (s *shellSession) run(line, ready string) {
	s.t.Helper()
	if _, err := s.tty.WriteString(line + "\n"); err != nil {
		s.t.Fatal(err)
	}
	for end := time.Now().Add(30 * time.Second); s.read(ready) == ""; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			s.t.Fatalf("%q did not start", line)
		}
	}
	s.show()
}

func (s *shellSession) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(s.dir, name))
	return strings.TrimSpace(string(b))
}

// What was started from an interactive shell, the usual case, is hung up
// with it: by the shell on its way out, and by the kernel in the foreground.
func TestAProgramOfAShellSavesOnSIGTERM(t *testing.T) {
	const script = `trap 'sleep 0.3; echo saved > "$1.saved"; exit 0' TERM
echo $$ > "$1.ready"
while :; do sleep 0.05; done
`
	s := startShellSession(t)
	if err := os.WriteFile(filepath.Join(s.dir, "save.sh"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	s.run("sh save.sh back &", "back.ready")
	s.run("sh save.sh fore", "fore.ready")
	killGracePeriod = 60 * time.Second
	KillAllProcesses(testLogger())
	for _, job := range []string{"back", "fore"} {
		if s.read(job+".saved") != "saved" {
			t.Errorf("the %sground job was ended while it saved", job)
		}
	}
	if !strings.Contains(s.read("history"), "save.sh fore") {
		t.Error("the shell did not write its history")
	}
}

// A shell can miss the hangup: it had it between the end of its foreground
// job and the next line it read, and stayed for the whole grace.
func TestAShellThatMissedTheHangupGetsAnother(t *testing.T) {
	s := startShellSession(t)
	if b, err := os.ReadFile("/proc/self/wchan"); err != nil || len(b) == 0 {
		t.Skip("the kernel does not say where a process waits")
	}
	s.run("echo ready > shell.ready", "shell.ready")
	missed := false
	killFunc = func(pid int, sig syscall.Signal) error {
		if sig == syscall.SIGHUP && pid == s.pid && !missed {
			missed = true
			return nil
		}
		return s.kill(pid, sig)
	}
	hangUpSoon(t)
	killGracePeriod = 60 * time.Second
	start := time.Now()
	KillAllProcesses(testLogger())
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("the shell stayed for %v", took)
	}
	if !missed || !strings.Contains(s.read("history"), "shell.ready") {
		t.Error("the shell did not write its history")
	}
}

// One that has it and is not ready yet gets no other, which would end it.
func TestAShellThatLeavesIsNotHungUpAgain(t *testing.T) {
	s := startShellSession(t)
	s.run("trap 'sleep 1; echo saved > shell.saved' EXIT; echo ready > shell.ready", "shell.ready")
	hangUpSoon(t)
	killGracePeriod = 30 * time.Second
	KillAllProcesses(testLogger())
	if s.read("shell.saved") != "saved" {
		t.Error("the shell was ended while it saved")
	}
}

// hangUpSoon has the second hangup come while a shell of these tests is at it.
func hangUpSoon(t *testing.T) {
	orig := hangUpAgainAfter
	hangUpAgainAfter = 300 * time.Millisecond
	t.Cleanup(func() { hangUpAgainAfter = orig })
}

// One that hands the saving to a program it starts, and leaves. In the
// foreground that is saved by not being hung up itself, in the background by
// the shell having to wait for it.
func TestWhatAProgramStartsToSaveHasItsTime(t *testing.T) {
	// It stays a little, for the sweep to see the other one first: the rig
	// shows the processes of the look before.
	const script = `trap 'sh -c "sleep 0.3; echo saved > $1.saved" & sleep 0.05; exit 0' TERM
echo $$ > "$1.ready"
while :; do sleep 0.05; done
`
	s := startShellSession(t)
	if err := os.WriteFile(filepath.Join(s.dir, "hand.sh"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	s.run("sh hand.sh back &", "back.ready")
	s.run("sh hand.sh fore", "fore.ready")
	killGracePeriod = 60 * time.Second
	KillAllProcesses(testLogger())
	for _, job := range []string{"back", "fore"} {
		if s.read(job+".saved") != "saved" {
			t.Errorf("what the %sground job started to save its work was ended", job)
		}
	}
	if !strings.Contains(s.read("history"), "hand.sh fore") {
		t.Error("the shell did not write its history")
	}
}

// A program that takes the SIGTERM and stays does not take the shell's time
// with it, nor does the sweep wait any longer than the grace.
func TestAProgramThatStaysLeavesTheShellItsTime(t *testing.T) {
	s := startShellSession(t)
	if err := os.WriteFile(filepath.Join(s.dir, "stay.sh"),
		[]byte("trap : TERM HUP\necho $$ > ready\nwhile :; do sleep 0.05; done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.run("sh stay.sh &", "ready")
	killGracePeriod = 4 * time.Second
	var hungUp, killed time.Duration
	begun := time.Now()
	killFunc = func(pid int, sig syscall.Signal) error {
		if sig == syscall.SIGKILL && killed == 0 {
			killed = time.Since(begun)
		}
		if sig == syscall.SIGHUP && pid == s.pid {
			hungUp = time.Since(begun)
		}
		return s.kill(pid, sig)
	}
	KillAllProcesses(testLogger())
	if !strings.Contains(s.read("history"), "stay.sh") {
		t.Error("the shell did not write its history")
	}
	if hungUp < killGracePeriod/2 || hungUp > killGracePeriod*3/4 {
		t.Errorf("the shell was hung up after %v, want half the grace of %v", hungUp, killGracePeriod)
	}
	if killed < killGracePeriod || killed > killGracePeriod*7/5 {
		t.Errorf("killed after %v, want the grace of %v", killed, killGracePeriod)
	}
}
