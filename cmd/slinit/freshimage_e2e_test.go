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

// replacedSlinitNS boots bin as PID 1 from a file system of its own,
// with a --log-file on another and the catch-all logger running, then
// renames a copy over the binary, as a package update does, and returns
// once that has happened. console is what the script binds on
// /dev/console ("" for the file $D/console); env goes before the exec.
func replacedSlinitNS(t *testing.T, dir, bin, console, env string) *nsRun {
	t.Helper()
	if console == "" {
		console = `: > "$D/console" && mount --bind "$D/console" /dev/console || exit 1`
	}
	for _, d := range []string{"sd", "var", "bin"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	update := filepath.Join(dir, "update.sh")
	if err := os.WriteFile(update, []byte(`cp `+dir+`/bin/slinit `+dir+`/bin/slinit.new || exit 1
mv `+dir+`/bin/slinit.new `+dir+`/bin/slinit || exit 1
: > `+dir+`/replaced
exec sleep 1000
`), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sd", "boot"),
		[]byte("type = process\ncommand = /bin/sh "+update+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	r := startNS(t, dir, `
mount -t tmpfs none /run && mount -t tmpfs none "$D/var" && mount -t tmpfs none "$D/bin" || exit 1
`+console+`
cp "`+bin+`" "$D/bin/slinit" || exit 1
`+env+` exec "$D/bin/slinit" -d "$D/sd" -p "$D/sock" --syslog-socket "" --no-watchdog --log-file "$D/var/slinit.log" --log-level debug
`)
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "replaced")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			console, _ := os.ReadFile(filepath.Join(dir, "console"))
			t.Fatalf("the binary was not replaced within 15s\nconsole:\n%s\nstderr:\n%s", console, r.stderr.String())
		}
	}
	return r
}

// A PID 1 whose binary was replaced on disk finishes its shutdown from
// a fresh image. That image holds nothing of the old one: the file
// system the deleted binary is on can be unmounted, and so can the one
// with the --log-file, which the first image lets go of only after the
// catch-all logger was stopped for the exec (the other way round the
// logger's pipe was on the log file's descriptor and its stop never
// returned).
func TestShutdownFromAFreshImageUnmountsWhatTheOldImageHeld(t *testing.T) {
	dir := t.TempDir()
	r := replacedSlinitNS(t, dir, filepath.Join(nsBinDir(t), "slinit"),
		unmountingHook("$D/bin $D/var")+`
: > "$D/console" && mount --bind "$D/console" /dev/console || exit 1`, "")
	ctl := filepath.Join(nsBinDir(t), "slinitctl")
	if err := exec.Command(ctl, "-p", filepath.Join(dir, "sock"), "poweroff").Run(); err != nil {
		t.Fatalf("slinitctl poweroff: %v", err)
	}
	ended := r.wait(20 * time.Second)
	console, _ := os.ReadFile(filepath.Join(dir, "console"))
	if !ended {
		t.Fatalf("PID 1 still up 20s after poweroff\nconsole:\n%s", console)
	}
	for _, want := range []string{
		"Shutdown continues in a fresh image",
		"Hook unmounted " + filepath.Join(dir, "bin"),
		"Hook unmounted " + filepath.Join(dir, "var"),
	} {
		if !strings.Contains(string(console), want) {
			t.Errorf("console lacks %q", want)
		}
	}
	// reboot(2) with POWER_OFF ends a PID namespace's init with SIGINT.
	ws, _ := r.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ws.Signaled() || ws.Signal() != syscall.SIGINT {
		t.Errorf("namespace ended with %v, want SIGINT (the power-off reached)", r.cmd.ProcessState)
	}
	if t.Failed() {
		t.Logf("console:\n%s\nstderr:\n%s", console, r.stderr.String())
	}
}

// The fresh image is PID 1 while the shutdown hook runs, and a signal it
// has no handler for ends it: it claims the signals the booting image
// claims before it does anything else. The hook here sends it SIGQUIT,
// on which a Go program that did not ask for it dumps its stacks and
// exits.
func TestFreshImageHoldsTheSignalsOfPID1(t *testing.T) {
	dir := t.TempDir()
	r := replacedSlinitNS(t, dir, filepath.Join(nsBinDir(t), "slinit"), `mount -t tmpfs none /etc || exit 1
mkdir /etc/slinit
printf '#!/bin/sh\nkill -QUIT 1\nsleep 0.5\n: >"$D/after-signal"\nexit 1\n' >/etc/slinit/shutdown-hook
chmod 755 /etc/slinit/shutdown-hook
: > "$D/console" && mount --bind "$D/console" /dev/console || exit 1`, "")
	ctl := filepath.Join(nsBinDir(t), "slinitctl")
	if err := exec.Command(ctl, "-p", filepath.Join(dir, "sock"), "poweroff").Run(); err != nil {
		t.Fatalf("slinitctl poweroff: %v", err)
	}
	ended := r.wait(20 * time.Second)
	console, _ := os.ReadFile(filepath.Join(dir, "console"))
	if !ended {
		t.Fatalf("PID 1 still up 20s after poweroff\nconsole:\n%s", console)
	}
	if !strings.Contains(string(console), "Shutdown continues in a fresh image") {
		t.Errorf("the shutdown did not go to a fresh image")
	}
	if _, err := os.Stat(filepath.Join(dir, "after-signal")); err != nil {
		t.Errorf("the hook did not outlive its signal to PID 1: %v", err)
	}
	ws, _ := r.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ws.Signaled() || ws.Signal() != syscall.SIGINT {
		t.Errorf("namespace ended with %v, want SIGINT (the power-off reached)", r.cmd.ProcessState)
	}
	if t.Failed() {
		t.Logf("console:\n%s\nstderr:\n%s", console, r.stderr.String())
	}
}

// A panic in the fresh image is PID 1's crash like any other, and ends
// in the shutdown that was under way. The image enters main and leaves
// it for the rest of the shutdown long before the place where the crash
// path is installed, and knew of no shutdown: a panic there was the
// death of PID 1 (exit status 2; on a machine, a kernel panic).
func TestPanicInTheFreshImageEndsInTheShutdownUnderWay(t *testing.T) {
	bin := panicSlinit(t)
	dir := t.TempDir()
	// A pty for the console, read here: the crash path opens
	// /dev/console for each line, and a regular file would keep the
	// last one only.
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
	r := replacedSlinitNS(t, dir, bin,
		fmt.Sprintf("mount --bind /dev/pts/%d /dev/console || exit 1", n),
		"SLINIT_PANIC_AT=shutdown-finish")
	ctl := filepath.Join(nsBinDir(t), "slinitctl")
	if err := exec.Command(ctl, "-p", filepath.Join(dir, "sock"), "poweroff").Run(); err != nil {
		t.Fatalf("slinitctl poweroff: %v", err)
	}
	ended := r.wait(25 * time.Second)
	time.Sleep(200 * time.Millisecond) // the reader, for the last lines
	mu.Lock()
	console := string(got)
	mu.Unlock()
	if !ended {
		t.Fatalf("PID 1 still up 25s after poweroff\nconsole:\n%s", console)
	}
	for _, want := range []string{
		"Shutdown continues in a fresh image",
		"slinit: FATAL PANIC: test point shutdown-finish",
		"slinit: PID 1 crashed during a poweroff — killing all processes and powering off",
	} {
		if !strings.Contains(console, want) {
			t.Errorf("console lacks %q", want)
		}
	}
	// reboot(2) with POWER_OFF ends a PID namespace's init with SIGINT;
	// the runtime's own death by a panic is exit status 2.
	ws, _ := r.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ws.Signaled() || ws.Signal() != syscall.SIGINT {
		t.Errorf("namespace ended with %v, want SIGINT (the crash path's power-off)", r.cmd.ProcessState)
	}
	if t.Failed() {
		t.Logf("console:\n%s\nstderr:\n%s", console, r.stderr.String())
	}
}

// PID 1 handed a state it cannot use went on into main: a normal boot
// on top of whatever the shutdown had left. It reboots; anything that
// is not PID 1 exits with the status of a bad argument.
func TestResumeShutdownWithAnUnusableState(t *testing.T) {
	bin := filepath.Join(nsBinDir(t), "slinit")
	out, err := exec.Command(bin, "--resume-shutdown", "garbage").CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 2 {
		t.Errorf("not PID 1: %v, want exit status 2\n%s", err, out)
	}
	if !strings.Contains(string(out), "only PID 1 resumes a shutdown") {
		t.Errorf("not PID 1: output %q", out)
	}

	dir := t.TempDir()
	r := startNS(t, dir, `
mount -t tmpfs none /run || exit 1
exec "$B/slinit" --resume-shutdown garbage`)
	if !r.wait(20 * time.Second) {
		t.Fatalf("PID 1 still up after 20s\nstdout:\n%s\nstderr:\n%s", r.stdout.String(), r.stderr.String())
	}
	// reboot(2) with RESTART ends a PID namespace's init with SIGHUP.
	ws, _ := r.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ws.Signaled() || ws.Signal() != syscall.SIGHUP {
		t.Errorf("namespace ended with %v, want SIGHUP (the reboot reached)", r.cmd.ProcessState)
	}
	if got := r.stdout.String() + r.stderr.String(); !strings.Contains(got, "--resume-shutdown: shutdown state:") || !strings.Contains(got, "rebooting") {
		t.Errorf("the reason was not logged:\n%s", got)
	}
}
