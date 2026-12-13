package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// With --log-file, PID 1 kept the log open for writing through the
// unmount pass: the file system it is on could be neither unmounted nor
// remounted read-only, and went into every reboot in use and writable.
func TestLogFileDoesNotKeepItsFilesystemBusyAtShutdown(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sd"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "var"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sd", "boot"),
		[]byte("type = process\ncommand = /bin/sleep 1000\n"), 0644); err != nil {
		t.Fatal(err)
	}
	r := startNS(t, dir, `
mount -t tmpfs none /run && mount -t tmpfs none "$D/var" || exit 1
: > "$D/console" && mount --bind "$D/console" /dev/console || exit 1
exec "$B/slinit" -d "$D/sd" -p "$D/sock" --syslog-socket "" --no-watchdog --log-file "$D/var/slinit.log" --console-dup --log-level debug -B
`)
	sock := filepath.Join(dir, "sock")
	ctl := filepath.Join(nsBinDir(t), "slinitctl")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if exec.Command(ctl, "-p", sock, "is-started", "boot").Run() == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := exec.Command(ctl, "-p", sock, "poweroff").Run(); err != nil {
		t.Fatalf("slinitctl poweroff: %v", err)
	}
	ended := r.wait(20 * time.Second)
	console, _ := os.ReadFile(filepath.Join(dir, "console"))
	if !ended {
		t.Fatalf("PID 1 still up 20s after poweroff\nconsole:\n%s", console)
	}
	mnt := filepath.Join(dir, "var")
	if !strings.Contains(string(console), "Unmounted "+mnt+"\n") {
		var lines []string
		for _, l := range strings.Split(string(console), "\n") {
			if strings.Contains(l, mnt) || strings.Contains(l, "mount") {
				lines = append(lines, l)
			}
		}
		t.Errorf("%s was not unmounted; what the console has on it:\n%s", mnt, strings.Join(lines, "\n"))
	}
}
