package config

import (
	"strings"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// success-exit-status takes normal-exit's grammar, = replaces and +=
// adds, and the loader hands both lists to the record.
func TestSuccessExitStatusParseAndLoad(t *testing.T) {
	desc, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+
		"success-exit-status = 3 SIGTERM\nsuccess-exit-status += 75\n"), "t", "t")
	if err != nil {
		t.Fatal(err)
	}
	if !equalIntSlice(desc.SuccessExitCodes, []int{3, 75}) ||
		!equalSigSlice(desc.SuccessExitSignals, []syscall.Signal{syscall.SIGTERM}) {
		t.Errorf("parsed %v %v", desc.SuccessExitCodes, desc.SuccessExitSignals)
	}
	// normal-exit is a different list: untouched.
	if len(desc.NormalExitCodes) != 0 || len(desc.NormalExitSignals) != 0 {
		t.Errorf("normal-exit filled: %v %v", desc.NormalExitCodes, desc.NormalExitSignals)
	}
	for _, bad := range []string{"256", "SIGNOPE", "-1"} {
		if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nsuccess-exit-status = "+bad+"\n"), "t", "t"); err == nil {
			t.Errorf("success-exit-status = %s accepted", bad)
		}
	}

	dir := t.TempDir()
	writeServiceFile(t, dir, "sx", "type = scripted\ncommand = /bin/true\nsuccess-exit-status = 3 SIGUSR1\n")
	ss := service.NewServiceSet(&testReloadLogger{})
	loader := NewDirLoader(ss, []string{dir})
	ss.SetLoader(loader)
	svc, err := loader.LoadService("sx")
	if err != nil {
		t.Fatal(err)
	}
	rec := svc.Record()
	exited := func(c int) service.ExitStatus {
		return service.ExitStatus{HasStatus: true, WaitStatus: syscall.WaitStatus(c << 8)}
	}
	if !rec.IsCleanExit(exited(3)) || rec.IsCleanExit(exited(4)) ||
		!rec.IsCleanExit(service.ExitStatus{HasStatus: true, WaitStatus: syscall.WaitStatus(syscall.SIGUSR1)}) {
		t.Errorf("loaded record does not take the list: %+v", rec.SuccessExit())
	}
}
