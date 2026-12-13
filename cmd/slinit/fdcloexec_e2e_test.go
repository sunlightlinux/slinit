package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What PID 1 holds open without close-on-exec is inherited by every
// process it starts: services, hooks, and the sync child of a soft
// reboot, which can hang and then holds the descriptor for the life of
// the machine (a listener nobody else can bind again, the watchdog
// device). Only standard input, output and error may lack the flag.
func TestPID1FdsAreCloseOnExec(t *testing.T) {
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe.sh")
	// flags: in fdinfo is octal; 02000000 is O_CLOEXEC.
	if err := os.WriteFile(probe, []byte(`sleep 1
for f in /proc/1/fdinfo/*; do
	fd=${f##*/}
	flags=$(sed -n 's/^flags:[[:space:]]*//p' "$f")
	if [ $(( 0$flags & 02000000 )) -eq 0 ]; then
		echo "$fd $(readlink /proc/1/fd/$fd)"
	fi
done > `+dir+`/fds.tmp
ls -l /proc/1/fd > `+dir+`/all 2>&1
mv `+dir+`/fds.tmp `+dir+`/fds
exec sleep 100
`), 0o755); err != nil {
		t.Fatal(err)
	}
	writeService(t, dir, "boot", "type = process\ncommand = /bin/sh "+probe+"\n")
	// What the test itself was handed without close-on-exec comes down to
	// PID 1 through the harness and is nobody's to close here: GitHub's
	// runner leaves two pipes open that way (fds 142 and 145 there). The
	// start script lists what it holds that way just before it becomes
	// slinit, and those same descriptors are not counted against PID 1.
	r := startNS(t, dir, `
mount -t tmpfs none /run || exit 1
for f in /proc/$$/fdinfo/*; do
	fd=${f##*/}
	flags=$(sed -n 's/^flags:[[:space:]]*//p' "$f" 2>/dev/null)
	[ -n "$flags" ] || continue
	if [ $(( 0$flags & 02000000 )) -eq 0 ]; then
		echo "$fd $(readlink /proc/$$/fd/$fd)"
	fi
done > "$D/inherited"
exec "$B/slinit" -d "$D/sd" -p "$D/sock" --syslog-socket "$D/devlog" --no-watchdog --log-file "$D/log"`)
	var out []byte
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var err error
		if out, err = os.ReadFile(filepath.Join(dir, "fds")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the probe did not report\nstdout:\n%s\nstderr:\n%s", &r.stdout, &r.stderr)
		}
	}
	all, _ := os.ReadFile(filepath.Join(dir, "all"))
	if _, err := os.Stat(filepath.Join(dir, "sock.ro")); err != nil {
		t.Errorf("the read-only socket is not up, the listing is short of it: %v", err)
	}
	inherited := map[string]bool{}
	if b, err := os.ReadFile(filepath.Join(dir, "inherited")); err != nil {
		t.Errorf("the start script did not list what it inherited: %v", err)
	} else {
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			inherited[line] = true
		}
	}
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		n++
		switch fd := strings.Fields(line)[0]; {
		case fd == "0", fd == "1", fd == "2":
		case inherited[line]:
			t.Logf("fd %s came with the test's own environment, not counted", line)
		default:
			t.Errorf("PID 1 holds fd %s without close-on-exec: every child inherits it", line)
		}
	}
	if n == 0 {
		t.Errorf("the probe saw no descriptor without close-on-exec, not even 0-2: it is not reading the flags")
	}
	if t.Failed() {
		t.Logf("all of PID 1's descriptors:\n%s", all)
	}
}
