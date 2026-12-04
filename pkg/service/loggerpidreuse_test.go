package service

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// A logger that exits on EOF when its service dies stays in loggerSup
// (reaped, its pid number free) until the next start retires it, a
// restart-delay later; retire then calls Stop, which sent SIGKILL to
// -pid. If the number had been handed to another process group leader
// in between, that group was killed.
//
// Proof needs the number reused on purpose: the test sets ns_last_pid,
// which it can only do as root of its own pid namespace. Run it as
//
//	go test -c -o /tmp/svc.test ./pkg/service/
//	unshare -Urp --fork --mount-proc /tmp/svc.test -test.run TestRetiredLoggerKillsReusedPid -test.v
func TestRetiredLoggerKillsReusedPid(t *testing.T) {
	const lastPid = "/proc/sys/kernel/ns_last_pid"
	if cur, err := os.ReadFile(lastPid); err != nil {
		t.Skipf("cannot steer pid allocation (%v); run in its own pid+user namespace", err)
	} else if err := os.WriteFile(lastPid, cur, 0); err != nil {
		t.Skipf("cannot steer pid allocation (%v); run in its own pid+user namespace", err)
	}

	set, _ := newTestSet()
	p := NewProcessService(set, "crashy")
	// Dies after a moment; the logger (cat) reads EOF and exits too.
	p.SetCommand([]string{"/bin/sh", "-c", "echo hi; sleep 0.2; exit 1"})
	p.SetLogType(LogToCommand)
	p.SetOutputLogger([]string{"/bin/cat"})
	p.SetRestartDelay(1500 * time.Millisecond)
	p.Record().SetAutoRestart(RestartAlways)
	set.AddService(p)
	set.StartService(p)
	t.Cleanup(func() {
		set.StopService(p)
		time.Sleep(200 * time.Millisecond)
	})

	set.queueMu.Lock()
	sup := p.loggerSup
	set.queueMu.Unlock()
	if sup == nil {
		t.Fatal("no logger supervisor")
	}
	loggerPID := sup.PID()
	if loggerPID <= 0 {
		t.Fatal("no logger pid")
	}

	// Wait for the logger to have exited and been reaped.
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat("/proc/" + strconv.Itoa(loggerPID)); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("logger %d did not exit", loggerPID)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Hand its number to an unrelated process group leader.
	if err := os.WriteFile(lastPid, []byte(strconv.Itoa(loggerPID-1)), 0); err != nil {
		t.Fatal(err)
	}
	victim := exec.Command("/bin/sleep", "30")
	victim.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := victim.Start(); err != nil {
		t.Fatal(err)
	}
	if victim.Process.Pid != loggerPID {
		victim.Process.Kill()
		victim.Wait()
		t.Skipf("victim got pid %d, not %d", victim.Process.Pid, loggerPID)
	}
	waitErr := make(chan error, 1)
	go func() { waitErr <- victim.Wait() }()

	// The restart (1.5 s after the crash) retires the old supervisor.
	select {
	case err := <-waitErr:
		t.Fatalf("unrelated process %d (pgid reused from the exited logger) was killed: %v",
			loggerPID, err)
	case <-time.After(3 * time.Second):
		victim.Process.Kill()
		<-waitErr
	}
}
