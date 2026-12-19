package service

import (
	"syscall"
	"testing"
)

// A signal for the main process alone leaves the others of its process
// group be; SignalService reaches them.
func TestSignalServiceMain(t *testing.T) {
	svc, child, _ := mainPIDFDService(t)
	set := svc.Record().services
	main := svc.PID()
	stopped := func(pid int) func() bool { return func() bool { return procStateOf(pid) == "T" } }
	t.Cleanup(func() { _ = syscall.Kill(-main, syscall.SIGCONT) })

	if has, err := set.SignalServiceMain(svc, syscall.SIGSTOP); !has || err != nil {
		t.Fatalf("SIGSTOP to the main process: %v, %v", has, err)
	}
	waitUntil(t, "the main process to stop", stopped(main))
	if stopped(child)() {
		t.Error("the child got the main process's signal")
	}
	if has, err := set.SignalService(svc, syscall.SIGSTOP); !has || err != nil {
		t.Fatalf("SIGSTOP to the service: %v, %v", has, err)
	}
	waitUntil(t, "the child to stop", stopped(child))
	if has, err := set.SignalService(svc, syscall.SIGCONT); !has || err != nil {
		t.Fatalf("SIGCONT to the service: %v, %v", has, err)
	}
	waitUntil(t, "both to go on", func() bool { return !stopped(main)() && !stopped(child)() })
}
