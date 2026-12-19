package process

import (
	"errors"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

type blockingWriter struct{ in, out chan struct{} }

func (w blockingWriter) Write(p []byte) (int, error) {
	close(w.in)
	<-w.out
	return len(p), nil
}

// A command is reaped before its output has been read to the end. Its pid
// can belong to another child by then, whose registration is not the
// command's to remove: that child's exit status would be lost.
func TestWaitAdhocLeavesAReusedPIDRegistered(t *testing.T) {
	w := blockingWriter{make(chan struct{}), make(chan struct{})}
	cmd := exec.Command("/bin/echo", "x")
	cmd.Stdout = w
	PrepareAdhoc(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- WaitAdhoc(cmd) }()
	<-w.in
	for deadline := time.Now().Add(10 * time.Second); !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the command was not reaped")
		}
	}

	routed := DefaultExitRouter.Register(pid) // the next child with its pid
	defer DefaultExitRouter.Unregister(pid)
	close(w.out)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !DefaultExitRouter.Route(pid, syscall.WaitStatus(3<<8)) {
		t.Fatal("the next child's registration is gone")
	}
	if st := <-routed; st.ExitStatus() != 3 {
		t.Errorf("status %v, want 3", st)
	}
}
