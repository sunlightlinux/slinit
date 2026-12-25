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

// A bad value names the directive being parsed, once; normal-exit's own
// messages are unchanged.
func TestSuccessExitStatusErrorNamesDirective(t *testing.T) {
	for _, c := range []struct{ key, value, want string }{
		{"success-exit-status", "300", "success-exit-status: exit code 300 out of range [0,255]"},
		{"normal-exit", "300", "normal-exit: exit code 300 out of range [0,255]"},
		{"restart-force-exit-status", "300", "restart-force-exit-status: exit code 300 out of range [0,255]"},
	} {
		_, err := Parse(strings.NewReader(c.key+" = "+c.value+"\n"), "t", "t")
		if err == nil {
			t.Errorf("%s = %s: no error", c.key, c.value)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s = %s: %q, want it to contain %q", c.key, c.value, err, c.want)
		}
		if c.key != "normal-exit" && strings.Contains(err.Error(), "normal-exit") {
			t.Errorf("%s = %s: %q names normal-exit", c.key, c.value, err)
		}
	}
}

// A signal in restart-force-exit-status reaches the loaded service, with
// += and beside codes, and an empty value clears it.
func TestLoadRestartForceSignals(t *testing.T) {
	dir := t.TempDir()
	ss := service.NewServiceSet(&testReloadLogger{})
	loader := NewDirLoader(ss, []string{dir})
	ss.SetLoader(loader)
	killed := func(s syscall.Signal) service.ExitStatus {
		return service.ExitStatus{HasStatus: true, WaitStatus: syscall.WaitStatus(s)}
	}
	for name, c := range map[string]struct {
		lines string
		want  bool
	}{
		"plus":  {"restart-force-exit-status = 3 SIGHUP\nrestart-force-exit-status += PIPE\n", true},
		"clear": {"restart-force-exit-status = 3 SIGPIPE\nrestart-force-exit-status =\n", false},
		"other": {"restart-force-exit-status = 13 SIGHUP\n", false},
	} {
		writeServiceFile(t, dir, name, "type = process\ncommand = /bin/true\n"+c.lines)
		svc, err := loader.LoadService(name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := svc.Record().IsForceRestartExit(killed(syscall.SIGPIPE)); got != c.want {
			t.Errorf("%s: SIGPIPE forces a restart: %v, want %v", name, got, c.want)
		}
	}
}
