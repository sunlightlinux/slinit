package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// As PID 1 nothing on the command line may end init (sysargs.go): the
// scan reports and ignores what it cannot use. Some options are only
// checked after the scan, though, and their check exited: an exit of
// PID 1 is "Attempted to kill init!", a kernel panic. Each case gives
// PID 1 one such option and expects the boot to go on.
func TestPID1SurvivesBadOptionValue(t *testing.T) {
	cases := map[string]string{
		"rlimits":    "--rlimits=bogus",
		"securebits": "--securebits=bogus",
		"sys":        "--sys=bogus",
		"version":    "--version",
		"wait-fd":    "--wait-fd=2",
	}
	for name, opt := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeService(t, dir, "boot", `
type = process
command = /bin/sleep 100
`)
			r := startNS(t, dir, `
mount -t tmpfs none /run || exit 1
exec "$B/slinit" -d "$D/sd" -p "$D/sock" --syslog-socket "" --no-watchdog --catch-all-log="$D/cal" `+opt)
			cal := filepath.Join(dir, "cal")
			deadline := time.Now().Add(15 * time.Second)
			for time.Now().Before(deadline) {
				if b, _ := os.ReadFile(cal); strings.Contains(string(b), "[ OK ] boot") {
					return
				}
				if r.wait(50 * time.Millisecond) {
					log, _ := os.ReadFile(cal)
					t.Fatalf("PID 1 exited on %s: %v\nstdout:\n%s\nstderr:\n%s\ncatch-all log:\n%s",
						opt, r.cmd.ProcessState, r.stdout.String(), r.stderr.String(), log)
				}
			}
			log, _ := os.ReadFile(cal)
			t.Fatalf("boot service never started\ncatch-all log:\n%s", log)
		})
	}
}
