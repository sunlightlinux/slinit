package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// TestStoredFDService is the service of the test below, not a test: it
// stores a listening socket at its first start, and records at each what it
// was given and which socket that is.
func TestStoredFDService(t *testing.T) {
	out := os.Getenv("SLINIT_TEST_STORED_FD_OUT")
	if out == "" {
		t.Skip("run by TestSoftRebootKeepsStoredFDs")
	}
	line := func(what string, fd int) {
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(f, "%s %d\n", what, st.Ino)
		f.Close()
	}
	fd := 3
	what := "given " + os.Getenv("LISTEN_FDNAMES")
	if os.Getenv("LISTEN_FDS") != "1" {
		var err error
		what = "made web"
		if fd, err = unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0); err != nil {
			t.Fatal(err)
		}
		if err := unix.Bind(fd, &unix.SockaddrUnix{}); err != nil { // any name
			t.Fatal(err)
		}
		if err := unix.Listen(fd, 1); err != nil {
			t.Fatal(err)
		}
	}
	c, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Sendmsg(c, []byte("FDSTORE=1\nFDNAME=web"), unix.UnixRights(fd),
		&unix.SockaddrUnix{Name: os.Getenv("NOTIFY_SOCKET")}, 0); err != nil {
		t.Fatal(err)
	}
	line(what, fd)
	time.Sleep(100 * time.Second)
}

// What a service with file-descriptor-store-preserve = yes has stored is
// there for it after a real soft reboot as PID 1, and after a second one:
// the same socket, which was never closed. No other child has it.
func TestSoftRebootKeepsStoredFDs(t *testing.T) {
	got, leak := storedFDsOverSoftReboots(t, 3, nil)
	ino, ok := strings.CutPrefix(got[0], "made web ")
	if !ok || got[1] != "given web "+ino || got[2] != got[1] {
		t.Errorf("the service was given %q", got)
	}
	if strings.Contains(leak, "socket:["+ino+"]") || strings.Contains(leak, "slinit-stored-fds") {
		t.Errorf("another service has the stored descriptor:\n%s", leak)
	}
}

// A soft reboot into a slinit that does not know the option passes nothing
// on: it would ignore the option, and leave the descriptors to its services.
func TestSoftRebootToAnOlderSlinitLeaksNoStoredFDs(t *testing.T) {
	got, leak := storedFDsOverSoftReboots(t, 2, func(slinit []byte) []byte {
		return bytes.ReplaceAll(slinit, []byte(process.StoredFDsOption), []byte("older-slin"))
	})
	ino, _ := strings.CutPrefix(got[0], "made web ")
	if !strings.HasPrefix(got[1], "made web ") {
		t.Errorf("the service was given %q", got)
	}
	if strings.Contains(leak, "socket:["+ino+"]") || strings.Contains(leak, "/memfd:") {
		t.Errorf("another service has the stored descriptor:\n%s", leak)
	}
}

// storedFDsOverSoftReboots boots gens generations of a slinit with a service
// that stores a socket, and returns what that recorded and the descriptors
// that another service had in each. After the first generation the program is
// replaced with what change makes of it.
func storedFDsOverSoftReboots(t *testing.T, gens int, change func([]byte) []byte) (got []string, leaked string) {
	t.Helper()
	dir := t.TempDir()
	slinit := filepath.Join(dir, "slinit")
	program, err := os.ReadFile(filepath.Join(nsBinDir(t), "slinit"))
	if err != nil {
		t.Fatal(err)
	}
	install := func(b []byte) {
		t.Helper()
		if err := os.WriteFile(slinit+".new", b, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(slinit+".new", slinit); err != nil {
			t.Fatal(err)
		}
	}
	install(program)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "gen")
	leak := filepath.Join(dir, "leak")
	script := filepath.Join(dir, "boot.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nls -l /proc/self/fd >>"+leak+"\necho end >>"+leak+"\nexec sleep 100\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeService(t, dir, "store", "type = process\ncommand = /usr/bin/env SLINIT_TEST_STORED_FD_OUT="+out+" "+self+
		" -test.run=TestStoredFDService\nlogfile = "+dir+"/store.log\nfile-descriptor-store-max = 4\nfile-descriptor-store-preserve = yes\n")
	writeService(t, dir, "boot", "type = process\ncommand = "+script+"\nwaits-for: store\n")
	r := startNS(t, dir, `
mount -t tmpfs none /run || exit 1
exec "$D/slinit" -d "$D/sd" -p "$D/sock" --syslog-socket "" --no-watchdog --log-file "$D/log" --log-level debug -B`)
	sock := filepath.Join(dir, "sock")
	ctl := filepath.Join(nsBinDir(t), "slinitctl")
	read := func(p string) []string {
		b, _ := os.ReadFile(p)
		return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) || r.wait(0) {
				log, _ := os.ReadFile(filepath.Join(dir, "log"))
				t.Fatalf("%s: never (PID 1: %v)\ngen: %q\nservice: %q\nstderr:\n%s\nlog:\n%s", what, r.cmd.ProcessState, read(out), read(filepath.Join(dir, "store.log")), r.stderr.String(), log)
			}
		}
	}
	run := func(args ...string) bool {
		return exec.Command(ctl, append([]string{"-p", sock}, args...)...).Run() == nil
	}
	for gen := 1; gen <= gens; gen++ {
		waitFor(fmt.Sprintf("generation %d", gen), func() bool {
			return len(read(out)) == gen && read(out)[0] != "" && strings.Count(strings.Join(read(leak), "\n"), "end") == gen
		})
		waitFor("the store", func() bool {
			b, _ := os.ReadFile(filepath.Join(dir, "log"))
			return strings.Count(string(b), "fd-store accepted 1 fd(s)") >= gen
		})
		if gen == 1 && change != nil {
			install(change(program))
		}
		if gen < gens {
			waitFor("boot started", func() bool { return run("is-started", "boot") })
			waitFor("soft reboot", func() bool { return run("softreboot") })
		}
	}
	waitFor("poweroff", func() bool { return run("poweroff") })
	if !r.wait(20 * time.Second) {
		t.Error("the last generation did not power off")
	}
	return read(out), strings.Join(read(leak), "\n")
}
