package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestEscape(t *testing.T) {
	t0 := time.Now()
	type typed struct {
		s  string
		at time.Duration
	}
	for name, c := range map[string]struct {
		in   []typed
		want bool
	}{
		"at once":       {[]typed{{"\x1d\x1d\x1d", 0}}, true},
		"one by one":    {[]typed{{"a\x1d", 0}, {"\x1d", 400 * time.Millisecond}, {"\x1d", 900 * time.Millisecond}}, true},
		"too slow":      {[]typed{{"\x1d", 0}, {"\x1d", 600 * time.Millisecond}, {"\x1d", 1200 * time.Millisecond}}, false},
		"twice":         {[]typed{{"\x1d\x1d", 0}}, false},
		"another key":   {[]typed{{"\x1d\x1dx\x1d", 0}}, false},
		"after a pause": {[]typed{{"\x1d", 0}, {"\x1d\x1d\x1d", 2 * time.Second}}, true},
	} {
		var e escapeScanner
		got := false
		for _, in := range c.in {
			got = got || e.scan([]byte(in.s), t0.Add(in.at))
		}
		if got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// ttyRun is a script of runInUserns on a terminal of its own, of which the
// test holds the other end.
type ttyRun struct {
	t      *testing.T
	master *os.File
	cmd    *exec.Cmd
	before unix.Termios

	mu  sync.Mutex
	out bytes.Buffer
}

// newTerminal makes a terminal nothing runs on yet.
func newTerminal(t *testing.T) *ttyRun {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { master.Close() })
	r := &ttyRun{t: t, master: master}
	r.ioctl(func(fd int) error { return unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0) })
	return r
}

// open opens the end the programs use.
func (r *ttyRun) open() *os.File {
	r.t.Helper()
	var n uint32
	r.ioctl(func(fd int) (err error) {
		n, err = unix.IoctlGetUint32(fd, unix.TIOCGPTN)
		return err
	})
	tty, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	return tty
}

// runOnTerminal starts script, which sees $NSPAWN, $ROOTFS, $DIR and $RUN,
// the launcher with the options every test needs.
func runOnTerminal(t *testing.T, script string) *ttyRun {
	t.Helper()
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("unshare not available")
	}
	if exec.Command(unshare, "-Urm", "true").Run() != nil {
		t.Skip("cannot create a user + mount namespace here")
	}
	dir, bin := t.TempDir(), buildNspawn(t)
	r := newTerminal(t)
	tty := r.open()
	defer tty.Close()
	r.before = r.modes()
	r.resize(33, 77)
	r.cmd = exec.Command(unshare, "-Urm", "sh", "-c", rootfsPrelude+`mkdir -p "$DIR/machines"
RUN="$NSPAWN --name con --boot $ROOTFS --machine-dir $DIR/machines --init /bin/sh --"
`+script)
	r.cmd.Env = append(os.Environ(), "NSPAWN="+bin, "ROOTFS="+filepath.Join(dir, "rootfs"), "DIR="+dir)
	r.cmd.Stdin, r.cmd.Stdout, r.cmd.Stderr = tty, tty, tty
	r.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { r.cmd.Wait(); close(waited) }()
	t.Cleanup(func() {
		select {
		case <-waited:
		case <-time.After(10 * time.Second):
			r.cmd.Process.Kill()
		}
		if t.Failed() {
			t.Logf("the terminal:\n%s", r.output())
		}
	})
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := r.master.Read(b)
			r.mu.Lock()
			r.out.Write(b[:n])
			r.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return r
}

func (r *ttyRun) ioctl(f func(fd int) error) {
	r.t.Helper()
	rc, err := r.master.SyscallConn()
	if err == nil {
		if e := rc.Control(func(fd uintptr) { err = f(int(fd)) }); e != nil {
			err = e
		}
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *ttyRun) modes() (m unix.Termios) {
	r.t.Helper()
	r.ioctl(func(fd int) error {
		p, err := unix.IoctlGetTermios(fd, unix.TCGETS)
		if err == nil {
			m = *p
		}
		return err
	})
	return m
}

func (r *ttyRun) resize(rows, cols uint16) {
	r.t.Helper()
	r.ioctl(func(fd int) error {
		return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols})
	})
}

func (r *ttyRun) output() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out.String()
}

func (r *ttyRun) typeIn(s string) {
	r.t.Helper()
	if _, err := r.master.WriteString(s); err != nil {
		r.t.Fatal(err)
	}
}

func (r *ttyRun) until(what string, cond func() bool) {
	r.t.Helper()
	for end := time.Now().Add(30 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatalf("no %s", what)
		}
	}
}

// expect waits for re in the output and returns its first group.
func (r *ttyRun) expect(re string) string {
	r.t.Helper()
	x := regexp.MustCompile(re)
	var m []string
	r.until(re, func() bool { m = x.FindStringSubmatch(r.output()); return m != nil })
	return m[len(m)-1]
}

// enterUntil is expect with Enter typed meanwhile: a shell runs a trap only
// once its read has returned.
func (r *ttyRun) enterUntil(re string) {
	r.t.Helper()
	x := regexp.MustCompile(re)
	var last time.Time
	r.until(re, func() bool {
		if time.Since(last) > 200*time.Millisecond {
			last = time.Now()
			r.typeIn("\r")
		}
		return x.MatchString(r.output())
	})
}

// The container's init has a terminal of its own: it leads a session that
// terminal controls, reads what is typed, follows the window's size, and
// gets Ctrl-C through it. Job control works.
func TestConsolePty(t *testing.T) {
	r := runOnTerminal(t, `cat >"$ROOTFS/probe" <<'PROBE'
trap 'echo WINCH $(stty size)' WINCH
trap 'echo GOT-INT' INT
read pid comm state ppid pgrp session ttynr tpgid rest </proc/self/stat
echo TTY $(tty) SESSION $(ps -o sid= -p 1 2>/dev/null || cut -d' ' -f6 /proc/1/stat) FG $(cut -d' ' -f8 /proc/1/stat) SIZE $(stty size)
echo VIA >/dev/tty && echo CONSOLE $(readlink /dev/console)
echo READY
while :; do read x && echo "typed=$x"; [ "$x" = end ] && break; done
exit 5
PROBE
$RUN /probe
echo "STATUS $?"
read y; echo "after=$y"
`)
	r.expect(`TTY /dev/pts/0 SESSION 1 FG 1 SIZE 33 77`)
	r.expect(`CONSOLE pts/0`)
	r.expect(`READY`)
	r.until("raw mode", func() bool { return r.modes() == makeRaw(r.before) })
	r.typeIn("hello\r")
	r.expect(`typed=hello`)
	r.resize(40, 99)
	r.enterUntil(`WINCH 40 99`)
	r.typeIn("\x03")
	r.enterUntil(`GOT-INT`)
	r.typeIn("end\r")
	r.expect(`STATUS 5`)
	if got := r.modes(); got != r.before {
		t.Errorf("terminal modes %+v afterwards, want %+v", got, r.before)
	}
	r.typeIn("world\n")
	r.expect(`after=world`)
}

// All the init wrote before it ended reaches the terminal.
func TestConsoleLastOutput(t *testing.T) {
	r := runOnTerminal(t, `$RUN -c 'i=0; while [ $i -lt 5000 ]; do echo "line $i of it"; i=$((i+1)); done; printf LAST'
echo "STATUS $?"
`)
	r.expect(`STATUS 0`)
	out := r.output()
	if n := strings.Count(out, " of it\r\n"); n != 5000 || !strings.Contains(out, "\r\nLAST\r\nSTATUS") {
		t.Errorf("%d lines of 5000, end %q", n, out[max(0, len(out)-60):])
	}
}

// What is still in the pty when the container is gone is copied; after a
// hangup the pty is read again once somebody opens it; and a process outside
// the container that has it open does not keep the launcher.
func TestCopyOutput(t *testing.T) {
	r := newTerminal(t)
	c := &console{gone: make(chan struct{})}
	var mu sync.Mutex
	var out bytes.Buffer
	has := func(s string) func() bool {
		return func() bool { mu.Lock(); defer mu.Unlock(); return strings.Contains(out.String(), s) }
	}
	w := writerFunc(func(b []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return out.Write(b) })
	done := make(chan byte)
	go func() { done <- c.copyOutput(w, r.master) }()
	for _, s := range []string{"one", "two", "three"} {
		tty := r.open()
		tty.WriteString(s)
		r.until(s, has(s))
		tty.Close() // nobody has it open now: EIO
	}
	tty := r.open()
	defer tty.Close()
	close(c.gone)
	select {
	case last := <-done:
		if last != 'e' {
			t.Errorf("last byte %q", last)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("waits for a process outside the container")
	}

	tty.WriteString("the end")
	if last := c.copyOutput(w, r.master); last != 'd' || !has("the end")() {
		t.Errorf("output left in the pty: copied %q", out.String())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// An init that closes its console has it again when it opens it.
func TestConsoleReopened(t *testing.T) {
	r := runOnTerminal(t, `$RUN -c 'trap "" HUP; echo ONE; exec </dev/null >/dev/null 2>&1; sleep 1; exec <>/dev/console >&0 2>&0; echo TWO; read x; echo "typed=$x"'
echo "STATUS $?"
`)
	r.expect(`ONE`)
	r.expect(`TWO`)
	r.typeIn("again\r")
	r.expect(`typed=again`)
	r.expect(`STATUS 0`)
}

func TestConsoleEscape(t *testing.T) {
	r := runOnTerminal(t, `$RUN -c 'trap "" INT TERM; echo READY; while :; do sleep 60; done'
echo "STATUS $?"
`)
	r.expect(`READY`)
	r.until("raw mode", func() bool { return r.modes() == makeRaw(r.before) })
	r.typeIn("\x1d\x1d\x1d")
	r.expect(`STATUS 137`)
	if got := r.modes(); got != r.before {
		t.Errorf("terminal modes %+v afterwards, want %+v", got, r.before)
	}
}

// A launcher that is killed leaves the terminal usable all the same.
func TestConsoleModesAfterKill(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock not available")
	}
	// Under flock, not the shell, which may set the modes itself when a
	// program it started is killed.
	r := runOnTerminal(t, `flock "$DIR/lock" sh -c 'echo "PID=$$."; exec '"$RUN"' -c "echo READY; while :; do sleep 60; done"'
echo "STATUS $?"
`)
	r.expect(`READY`)
	r.until("raw mode", func() bool { return r.modes() == makeRaw(r.before) })
	pid, err := strconv.Atoi(r.expect(`PID=(\d+)\.`))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	r.until("terminal as it was", func() bool { return r.modes() == r.before })
	r.expect(`STATUS 137`)
}

// With standard output no terminal there is no pty: the container writes to
// what the launcher was given, as it is.
func TestConsolePipe(t *testing.T) {
	r := runOnTerminal(t, `$RUN -c 'tty; [ -t 1 ] || echo PLAIN; printf "a\nb\n"' >"$DIR/out"
echo "STATUS $?"
od -c "$DIR/out"; cat "$DIR/out"
`)
	r.expect(`STATUS 0`)
	r.expect(`PLAIN`)
	r.expect(`a +\\n +b +\\n`)
	if r.modes() != r.before {
		t.Error("terminal modes changed")
	}
}
