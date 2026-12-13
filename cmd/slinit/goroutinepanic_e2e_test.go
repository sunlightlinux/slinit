package main

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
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
// was synced on the way. On the read-only socket, which anyone may
// connect to and which changes nothing, the goroutine answering one
// client now gives up that client only.
func TestPID1SurvivesPanicInReadOnlyHandler(t *testing.T) {
	bin := panicSlinit(t)
	dir := t.TempDir()
	writeService(t, dir, "boot", `
type = process
command = /bin/sleep 100
`)
	r := startNS(t, dir, `
mount -t tmpfs none /run || exit 1
: > "$D/console" && mount --bind "$D/console" /dev/console || exit 1
SLINIT_PANIC_AT=ro-list exec "`+bin+`" -d "$D/sd" -p "$D/sock" --syslog-socket "" --no-watchdog --log-file "$D/log" -B`)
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

	// Each list request panics in its handler; the client must see its
	// connection end, not hang, and get no reply.
	const tries = 6
	for i := 0; i < tries; i++ {
		conn, err := net.DialTimeout("unix", sock+".ro", 5*time.Second)
		if err != nil {
			t.Fatalf("request %d: %v\nlog:\n%s", i, err, readLog())
		}
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		if err := control.WritePacket(conn, control.CmdListServices, nil); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if n, err := conn.Read(make([]byte, 64)); err != io.EOF {
			t.Fatalf("request %d: read %d bytes, %v; want the connection closed with no reply\nlog:\n%s",
				i, n, err, readLog())
		}
		conn.Close()
		if r.wait(0) {
			console, _ := os.ReadFile(filepath.Join(dir, "console"))
			t.Fatalf("PID 1 ended after a panic in a read-only handler: %v\nstderr:\n%s\nconsole:\n%s\nlog:\n%s",
				r.cmd.ProcessState, r.stderr.String(), console, readLog())
		}
	}

	out, err := exec.Command(ctl, "-p", sock, "list").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "boot") {
		t.Fatalf("slinitctl list after the panics: %v\n%s\nlog:\n%s", err, out, readLog())
	}
	log := readLog()
	if n := strings.Count(log, "Recovered a panic in a read-only control connection"); n != 3 {
		t.Errorf("%d Error lines for %d panics, want 3 (the burst that is logged)\nlog:\n%s", n, tries, log)
	}
	if !strings.Contains(log, "serveReadOnly") {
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
		// On the control socket a handler's panic is no different:
		// its peer is root and its handlers change the service set.
		{"control-catlog", "", "a control connection"},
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
			if c.at == "control-catlog" {
				sock := filepath.Join(dir, "sock")
				ctl := filepath.Join(nsBinDir(t), "slinitctl")
				for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
					if exec.Command(ctl, "-p", sock, "is-started", "boot").Run() == nil {
						break
					}
				}
				exec.Command(ctl, "-p", sock, "catlog", "boot").Run()
			}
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

// The crash path wrote to /dev/console with blocking writes and had no
// bound of its own: with a console that takes no more (a serial line
// with flow control and nobody listening; here a pty that is full and
// never read) a PID 1 that had panicked sat in its first message for
// ever - no sweep, no reboot, and where a kernel panic would have been
// ended by panic=N or the hardware watchdog, a machine up and dead.
func TestPID1CrashPathRebootsWithAFullConsole(t *testing.T) {
	bin := panicSlinit(t)
	dir := t.TempDir()
	writeService(t, dir, "boot", "type = process\ncommand = /bin/sleep 100\nstart-delay = 4\n")
	ptm, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer ptm.Close() // held open, never read
	if err := unix.IoctlSetPointerInt(int(ptm.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Skipf("unlock pty: %v", err)
	}
	n, err := unix.IoctlGetInt(int(ptm.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Skipf("pty number: %v", err)
	}
	pts := fmt.Sprintf("/dev/pts/%d", n)
	if err := os.WriteFile(filepath.Join(dir, "pts"), []byte(pts), 0644); err != nil {
		t.Fatal(err)
	}
	r := startNS(t, dir, `
mount -t tmpfs none /run || exit 1
mount --bind "$(cat "$D/pts")" /dev/console || exit 1
SLINIT_PANIC_AT=service-timer exec "`+bin+`" -d "$D/sd" -p "$D/sock" --syslog-socket "" --no-watchdog --log-file "$D/log" -B`)
	// Let slinit boot and write what it wants, then fill the console
	// before the start-delay timer panics.
	sock := filepath.Join(dir, "sock")
	ctl := filepath.Join(nsBinDir(t), "slinitctl")
	up := false
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if exec.Command(ctl, "-p", sock, "list").Run() == nil {
			up = true
			break
		}
	}
	if !up {
		t.Fatalf("slinit not up within 3s, before the timer fires\nstderr:\n%s", r.stderr.String())
	}
	fd, err := unix.Open(pts, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open %s: %v", pts, err)
	}
	defer unix.Close(fd)
	filled := 0
	// Full, and still full a moment later: the kernel moves what was
	// written towards the reader in the background, which makes a
	// little room again after the first refusal.
	for chunk, refused := bytes.Repeat([]byte("x"), 1024), 0; refused < 10; {
		n, err := unix.Write(fd, chunk)
		if err == unix.EAGAIN {
			refused++
			time.Sleep(20 * time.Millisecond)
			continue
		} else if err != nil && err != unix.EINTR {
			t.Fatalf("filling the console: %v", err)
		}
		refused = 0
		if n > 0 {
			filled += n
		}
	}
	start := time.Now()
	// The panic comes up to 4s from now; the crash path then gives the
	// console 1s a line and 3s for the stack and, at worst, a step 15s.
	if !r.wait(40 * time.Second) {
		log, _ := os.ReadFile(filepath.Join(dir, "log"))
		t.Fatalf("PID 1 still up 40s after its console filled (%d bytes): the crash path is stuck\nlog:\n%s", filled, log)
	}
	ws, _ := r.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ws.Signaled() || ws.Signal() != syscall.SIGHUP {
		t.Errorf("namespace ended with %v, want SIGHUP (reboot(2) reached)", r.cmd.ProcessState)
	}
	t.Logf("console full at %d bytes; reboot %v later (the timer fires within 4s)", filled, time.Since(start).Round(100*time.Millisecond))
}

// In a container the crash message goes to standard error and slinit
// exits with status 111. With the catch-all logger (the default) fds 1
// and 2 are its pipe, and the exit came before the pipe was drained: the
// runtime's log got nothing at all about why the container was gone.
func TestContainerCrashMessageReachesTheRuntime(t *testing.T) {
	bin := panicSlinit(t)
	dir := t.TempDir()
	writeService(t, dir, "boot", "type = process\ncommand = /bin/sleep 100\n")
	r := startNS(t, dir, `
mount -t tmpfs none /run || exit 1
SLINIT_PANIC_AT=service-monitor exec "`+bin+`" -o -d "$D/sd" -p "$D/sock" --syslog-socket ""`)
	if !r.wait(20 * time.Second) {
		t.Fatalf("the container did not exit\nstdout:\n%s\nstderr:\n%s", &r.stdout, &r.stderr)
	}
	if code := r.cmd.ProcessState.ExitCode(); code != 111 {
		t.Errorf("exit status %d, want 111", code)
	}
	out := r.stdout.String() + r.stderr.String()
	for _, want := range []string{
		"slinit: FATAL PANIC in service.startProcess/monitorProcess: test point service-monitor",
		"goroutine ",
		"slinit: container init crashed, exiting",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the runtime's stdout and stderr lack %q", want)
		}
	}
	if t.Failed() {
		t.Logf("stdout (%d bytes):\n%s\nstderr (%d bytes):\n%s", r.stdout.Len(), &r.stdout, r.stderr.Len(), &r.stderr)
	}
}
