package service

import (
	"errors"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A health check slinit could not run says nothing about the service; the
// ones that run are counted as before.
func TestHealthCheckWithoutDescriptors(t *testing.T) {
	var calls atomic.Int32
	swapVar(t, &runHealthCheck, func(cmd *exec.Cmd) error {
		if calls.Add(1) <= 4 {
			return os.NewSyscallError("fork/exec", syscall.EMFILE)
		}
		return process.RunAdhoc(cmd)
	})
	set, _ := newTestSet()
	svc := NewInternalService(set, "hc")
	failed := make(chan int32, 1)
	hc := NewHealthChecker(svc, []string{"/bin/false"}, 20*time.Millisecond, 0, 2, nil, set.logger,
		func() { failed <- calls.Load() })
	hc.Start()
	defer hc.Stop()
	select {
	case n := <-failed:
		if n != 6 {
			t.Errorf("the service was failed after %d checks, want after the two that ran and failed, 6", n)
		}
	case <-time.After(20 * time.Second):
		t.Error("the checks that failed were not counted")
	}
}

// Nor does cron-on-error = stop end a job whose command could not be run.
func TestCronCommandWithoutDescriptors(t *testing.T) {
	fail := failTimes(1)
	swapVar(t, &runCronCommand, func(*exec.Cmd, func(int)) error {
		if err := fail(); err != nil {
			return err
		}
		return errors.New("exit status 1")
	})
	set, _ := newTestSet()
	cr := NewCronRunner(NewInternalService(set, "cron"), []string{"/bin/false"}, time.Minute, 0, "stop", set.logger)
	cr.stopCh = make(chan struct{})
	if !cr.runOnce() {
		t.Error("the job ended for a command that was never run")
	}
	if cr.runOnce() {
		t.Error("the job goes on after its command failed")
	}
}
