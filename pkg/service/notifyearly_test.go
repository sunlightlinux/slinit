package service

import (
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// The service can send before startProcess, which holds queueMu, has
// noted its pid.
func TestNotifyBeforeThePIDIsKnown(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "svc")
	set.AddService(svc)

	set.queueMu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Record().OnNotify(process.NotifyMessage{SenderPID: os.Getpid(), HasStatus: true, Status: "up"}, nil)
	}()
	select {
	case <-done: // dropped; seen below
	case <-time.After(50 * time.Millisecond):
	}
	svc.pidPublished.Store(int64(os.Getpid()))
	set.queueMu.Unlock()
	<-done
	if got := svc.Record().NotifyStatus(); got != "up" {
		t.Errorf("status %q, want the one sent", got)
	}

	// With no start under way it is still a stranger's, and one that
	// comes while the listener is being stopped holds up nothing.
	svc.pidPublished.Store(0)
	svc.Record().OnNotify(process.NotifyMessage{SenderPID: os.Getpid(), HasStatus: true, Status: "stranger"}, nil)
	set.queueMu.Lock()
	svc.Record().notifyClosing.Store(true)
	svc.Record().OnNotify(process.NotifyMessage{SenderPID: os.Getpid(), HasStatus: true, Status: "late"}, nil)
	set.queueMu.Unlock()
	if got := svc.Record().NotifyStatus(); got != "up" {
		t.Errorf("status %q, want no change", got)
	}
}

// A sender that is gone cannot be the process that has its pid now: the
// message is not the main process's, also when that one was started while
// the message waited.
func TestNotifyFromAReusedPID(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "svc")
	set.AddService(svc)
	send := func(pid int, status string) {
		svc.Record().OnNotify(process.NotifyMessage{SenderPID: pid, SenderGone: true, HasStatus: true, Status: status}, nil)
	}

	svc.pidPublished.Store(int64(os.Getpid()))
	send(os.Getpid(), "reused")
	if got := svc.Record().NotifyStatus(); got != "" {
		t.Errorf("status %q taken from a sender that is gone, whose pid is in use", got)
	}

	// The main process's last message, read after it was reaped, counts.
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	svc.pidPublished.Store(int64(cmd.Process.Pid))
	send(cmd.Process.Pid, "last")
	if got := svc.Record().NotifyStatus(); got != "last" {
		t.Errorf("status %q, want the main process's last one", got)
	}
}
