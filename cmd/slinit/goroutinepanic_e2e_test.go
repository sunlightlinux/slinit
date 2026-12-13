package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// panicBin is slinit built with -tags paniconce: the test points of
// internal/crashguard panic where SLINIT_PANIC_AT says.
var panicBin struct {
	once sync.Once
	path string
	out  []byte
	err  error
}

func panicSlinit(t *testing.T) string {
	t.Helper()
	dir := nsBinDir(t)
	panicBin.once.Do(func() {
		if os.Getenv("SLINIT_TEST_BINDIR") != "" {
			// Not ours to write to.
			if dir, panicBin.err = os.MkdirTemp("", "slinit-panicbin-"); panicBin.err != nil {
				return
			}
		}
		panicBin.path = filepath.Join(dir, "slinit-paniconce")
		cmd := exec.Command("go", "build", "-tags", "paniconce", "-o", panicBin.path, ".")
		panicBin.out, panicBin.err = cmd.CombinedOutput()
	})
	if panicBin.err != nil {
		t.Fatalf("build -tags paniconce: %v\n%s", panicBin.err, panicBin.out)
	}
	return panicBin.path
}

// A panic on a goroutine other than main ended the Go runtime: PID 1
// exited with status 2, which for an init is a kernel panic, and nothing
// was synced on the way. The goroutine that reads one client's commands
// now gives up that client only.
func TestPID1SurvivesPanicInControlHandler(t *testing.T) {
	bin := panicSlinit(t)
	dir := t.TempDir()
	writeService(t, dir, "boot", `
type = process
command = /bin/sleep 100
`)
	r := startNS(t, dir, `
mount -t tmpfs none /run || exit 1
: > "$D/console" && mount --bind "$D/console" /dev/console || exit 1
SLINIT_PANIC_AT=control-catlog exec "`+bin+`" -d "$D/sd" -p "$D/sock" --syslog-socket "" --no-watchdog --log-file "$D/log" -B`)
	sock := filepath.Join(dir, "sock")
	ctl := filepath.Join(nsBinDir(t), "slinitctl")
	readLog := func() string { b, _ := os.ReadFile(filepath.Join(dir, "log")); return string(b) }
	started := false
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if exec.Command(ctl, "-p", sock, "is-started", "boot").Run() == nil {
			started = true
			break
		}
	}
	if !started {
		t.Fatalf("boot never started\nlog:\n%s\nstderr:\n%s", readLog(), r.stderr.String())
	}

	// Each catlog panics in its handler; the client must see its
	// connection end, not hang.
	const tries = 6
	for i := 0; i < tries; i++ {
		c := exec.Command(ctl, "-p", sock, "catlog", "boot")
		done := make(chan error, 1)
		go func() { done <- c.Run() }()
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("catlog %d succeeded: the test point did not fire", i)
			}
		case <-time.After(10 * time.Second):
			c.Process.Kill()
			t.Fatalf("catlog %d: no answer and the connection was not closed\nlog:\n%s", i, readLog())
		}
		if r.wait(0) {
			console, _ := os.ReadFile(filepath.Join(dir, "console"))
			t.Fatalf("PID 1 ended after a panic in a control handler: %v\nstderr:\n%s\nconsole:\n%s\nlog:\n%s",
				r.cmd.ProcessState, r.stderr.String(), console, readLog())
		}
	}

	out, err := exec.Command(ctl, "-p", sock, "list").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "boot") {
		t.Fatalf("slinitctl list after the panics: %v\n%s\nlog:\n%s", err, out, readLog())
	}
	log := readLog()
	if n := strings.Count(log, "Recovered a panic in a control connection"); n != 3 {
		t.Errorf("%d Error lines for %d panics, want 3 (the burst that is logged)\nlog:\n%s", n, tries, log)
	}
	if !strings.Contains(log, "handleCatLog") {
		t.Errorf("no stack with the panicking handler in the log:\n%s", log)
	}
}

// Anywhere else a panic is PID 1's crash, on whatever goroutine: the
// message and the stack on the console, a bounded sync, the reboot. In
// a PID namespace reboot(2) ends the namespace's init with SIGHUP, which
// is how a completed crash path shows here; the runtime's own death by a
// panic is exit status 2.
func TestPID1CrashPathOnGoroutinePanic(t *testing.T) {
	bin := panicSlinit(t)
	for _, c := range []struct{ at, body, name string }{
		{"service-monitor", "", "service.startProcess/monitorProcess"},
		{"service-timer", "start-delay = 1\n", "service.startDelayTimer timer"},
	} {
		t.Run(c.at, func(t *testing.T) {
			dir := t.TempDir()
			writeService(t, dir, "boot", "type = process\ncommand = /bin/sleep 100\n"+c.body)
			// The crash path opens /dev/console for each line: a
			// regular file there would keep the last one only. A pty,
			// read here, outside the namespace, where the crash path's
			// kill(-1) does not reach the reader.
			ptm, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
			if err != nil {
				t.Skipf("no pty: %v", err)
			}
			defer ptm.Close()
			if err := unix.IoctlSetPointerInt(int(ptm.Fd()), unix.TIOCSPTLCK, 0); err != nil {
				t.Skipf("unlock pty: %v", err)
			}
			n, err := unix.IoctlGetInt(int(ptm.Fd()), unix.TIOCGPTN)
			if err != nil {
				t.Skipf("pty number: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, "pts"), []byte(fmt.Sprintf("/dev/pts/%d", n)), 0644); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var got []byte
			go func() {
				buf := make([]byte, 4096)
				for {
					n, err := ptm.Read(buf)
					mu.Lock()
					got = append(got, buf[:n]...)
					mu.Unlock()
					if err != nil {
						return
					}
				}
			}()
			r := startNS(t, dir, `
mount -t tmpfs none /run || exit 1
mount --bind "$(cat "$D/pts")" /dev/console || exit 1
SLINIT_PANIC_AT=`+c.at+` exec "`+bin+`" -d "$D/sd" -p "$D/sock" --syslog-socket "" --no-watchdog --log-file "$D/log" -B`)
			if !r.wait(25 * time.Second) {
				t.Fatalf("PID 1 still running; the test point did not fire or the crash path hangs")
			}
			time.Sleep(200 * time.Millisecond) // the reader, for the last lines
			mu.Lock()
			console := string(got)
			mu.Unlock()
			for _, want := range []string{
				"slinit: FATAL PANIC in " + c.name + ": test point " + c.at,
				"goroutine ", // the stack
				"slinit: PID 1 crashed — killing all processes and rebooting",
			} {
				if !strings.Contains(console, want) {
					t.Errorf("console lacks %q", want)
				}
			}
			ws, _ := r.cmd.ProcessState.Sys().(syscall.WaitStatus)
			if !ws.Signaled() || ws.Signal() != syscall.SIGHUP {
				t.Errorf("namespace ended with %v, want SIGHUP (reboot(2) reached)", r.cmd.ProcessState)
			}
			if t.Failed() {
				t.Logf("console:\n%s\nstderr:\n%s", console, r.stderr.String())
			}
		})
	}
}
