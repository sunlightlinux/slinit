package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// nsInitPID finds slinit's pid, as the host sees it, under the unshare
// that started the namespace: unshare -f forks, and the shell it runs
// execs slinit.
func nsInitPID(t *testing.T, r *nsRun) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile("/proc/" + strconv.Itoa(r.cmd.Process.Pid) + "/task/" +
			strconv.Itoa(r.cmd.Process.Pid) + "/children")
		for _, f := range strings.Fields(string(b)) {
			pid, _ := strconv.Atoi(f)
			if exe, _ := os.Readlink("/proc/" + f + "/exe"); strings.HasSuffix(exe, "/slinit") {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("cannot find the namespace's slinit")
	return 0
}

// The kernel delivers a signal sent to PID 1 only when PID 1 has a
// handler for it, and the Go runtime installs one for every signal. So
// every signal whose Go default is to crash reaches it: SIGABRT (the
// usual "dump your goroutines" request to a Go program), SIGSYS,
// SIGTRAP, SIGSTKFLT, and a kill(2)-sent SIGSEGV, SIGBUS, SIGFPE or
// SIGILL. Each ended PID 1 - a kernel panic - where dinit, with no
// handler, is never even sent it. SIGTERM/SIGINT/SIGQUIT/SIGHUP were
// claimed for this reason (SetupEarlySignals); these were not.
func TestPID1SurvivesAsyncFatalSignals(t *testing.T) {
	sigs := map[string]syscall.Signal{
		"ABRT": syscall.SIGABRT, "SYS": syscall.SIGSYS, "TRAP": syscall.SIGTRAP,
		"STKFLT": syscall.SIGSTKFLT, "SEGV": syscall.SIGSEGV, "BUS": syscall.SIGBUS,
		"FPE": syscall.SIGFPE, "ILL": syscall.SIGILL,
	}
	for name, sig := range sigs {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeService(t, dir, "boot", `
type = process
command = /bin/sleep 100
`)
			r := startNS(t, dir, `
mount -t tmpfs none /run || exit 1
exec "$B/slinit" -d "$D/sd" -p "$D/sock" --syslog-socket "" --no-watchdog --catch-all-log="$D/cal"`)
			cal := filepath.Join(dir, "cal")
			deadline := time.Now().Add(15 * time.Second)
			for {
				if b, _ := os.ReadFile(cal); strings.Contains(string(b), "[ OK ] boot") {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("boot service never started")
				}
				time.Sleep(20 * time.Millisecond)
			}
			pid := nsInitPID(t, r)
			if err := syscall.Kill(pid, sig); err != nil {
				t.Fatalf("kill %d: %v", pid, err)
			}
			if r.wait(2 * time.Second) {
				log, _ := os.ReadFile(cal)
				tail := string(log)
				if len(tail) > 600 {
					tail = tail[len(tail)-600:]
				}
				t.Fatalf("PID 1 ended on SIG%s: %v\nstderr: %s\ncatch-all tail:\n%s",
					name, r.cmd.ProcessState, r.stderr.String(), tail)
			}
		})
	}
}
