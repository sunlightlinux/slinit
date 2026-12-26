package process

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The two helpers of TestExitHeldByATracer, each this test binary again: a
// child that lets anyone trace it, and a tracer that does not wait for it.
func TestHeldExitHelper(t *testing.T) {
	switch os.Getenv("SLINIT_HELD_EXIT") {
	case "child":
		// Yama lets only an ancestor trace, unless told otherwise. EINVAL
		// without Yama.
		_ = unix.Prctl(unix.PR_SET_PTRACER, ^uintptr(0), 0, 0, 0)
		os.Stdout.WriteString("ready\n")
		_, _ = io.Copy(io.Discard, os.Stdin)
	case "tracer":
		runtime.LockOSThread() // the thread is the tracer
		pid, _ := strconv.Atoi(os.Getenv("SLINIT_HELD_EXIT_PID"))
		const ptraceSeize = 0x4206
		if _, _, e := syscall.RawSyscall6(syscall.SYS_PTRACE, ptraceSeize, uintptr(pid), 0, 0, 0, 0); e != 0 {
			os.Stdout.WriteString(e.Error() + "\n")
			return
		}
		os.Stdout.WriteString("traced\n")
		_, _ = io.Copy(io.Discard, os.Stdin)
	default:
		t.Skip("a helper of TestExitHeldByATracer")
	}
}

// A dead child whose tracer has not waited for it has a readable pidfd and no
// status for its parent. slinit asked again and again without a pause, a
// whole CPU of it, until the tracer was done. The status comes after that.
func TestExitHeldByATracer(t *testing.T) {
	helper := func(kind string, pid int) (*exec.Cmd, io.Closer, string, int) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHeldExitHelper$")
		cmd.Env = append(os.Environ(), "SLINIT_HELD_EXIT="+kind, "SLINIT_HELD_EXIT_PID="+strconv.Itoa(pid))
		pidfd := -1
		cmd.SysProcAttr = &syscall.SysProcAttr{PidFD: &pidfd}
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { in.Close() })
		line, err := bufio.NewReader(out).ReadString('\n')
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		return cmd, in, line, pidfd
	}
	child, _, _, pidfd := helper("child", 0)
	pid := child.Process.Pid
	w := newExitWatch(child.Process, pidfd)
	if w == nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		_ = child.Wait()
		t.Skip("no pidfd to wait on here")
	}
	type result struct {
		status syscall.WaitStatus
		known  bool
	}
	done := make(chan result, 1)
	go func() {
		s, known := w.wait()
		done <- result{s, known}
	}()
	tracer, letGo, line, tracerFD := helper("tracer", pid)
	unix.Close(tracerFD)
	if line != "traced\n" {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		<-done
		_ = tracer.Wait()
		t.Skipf("cannot trace here: %s", line)
	}

	cpu := func() time.Duration {
		var u syscall.Rusage
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
			t.Fatal(err)
		}
		return time.Duration(u.Utime.Nano() + u.Stime.Nano())
	}
	before := cpu()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		t.Errorf("status %#x, known %v, with the child still held", uint32(r.status), r.known)
		done <- r
	case <-time.After(time.Second):
	}
	if used := cpu() - before; used > 200*time.Millisecond {
		t.Errorf("%v of CPU time in the second the child was held", used)
	}

	letGo.Close()
	select {
	case r := <-done:
		if !r.known || !r.status.Signaled() || r.status.Signal() != syscall.SIGKILL {
			t.Errorf("status %#x, known %v, want SIGKILL", uint32(r.status), r.known)
		}
	case <-time.After(20 * time.Second):
		t.Error("no status after the tracer has ended")
	}
	_ = tracer.Wait()
}
