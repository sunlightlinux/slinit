package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// convertedUnit is the slinit description slinit-systemd-convert writes
// for a systemd unit, for a test that runs it.
func convertedUnit(t *testing.T, name, unit string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name+".service")
	if err := os.WriteFile(p, []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := config.ConvertSystemdUnit(p)
	if err != nil {
		t.Fatalf("convert %s: %v", name, err)
	}
	var buf bytes.Buffer
	config.EmitSlinitFile(&buf, cfg)
	return buf.String()
}

// RefuseManualStart=yes: systemd refuses a start asked for by hand and
// starts the unit as a dependency; RefuseManualStop=yes refuses the stop
// (systemd.unit(5)). The converted service does the same.
func TestConvertedRefuseManualE2E(t *testing.T) {
	ctl, _ := e2eDaemon(t, map[string]string{
		"boot":   "type = internal\nwaits-for.d = boot.d\n",
		"rs":     convertedUnit(t, "rs", "[Unit]\nRefuseManualStart=yes\n[Service]\nExecStart=/bin/sleep 1000\n"),
		"puller": "type = internal\ndepends-on: rs\n",
		"st":     convertedUnit(t, "st", "[Unit]\nRefuseManualStop=yes\n[Service]\nExecStart=/bin/sleep 1000\n"),
	})
	if rc, _, _ := ctl("start", "rs"); rc == 0 {
		t.Errorf("start rs by hand: exit 0, want a refusal")
	}
	if rc, out, _ := ctl("is-active", "rs"); rc == 0 {
		t.Errorf("rs is %s after a refused start", strings.TrimSpace(out))
	}
	// restart of the stopped service is refused in words, not "reply 114".
	if rc, _, stderr := ctl("restart", "rs"); rc == 0 || !strings.Contains(stderr, "refuses manual start") {
		t.Errorf("restart rs while stopped: exit %d: %s", rc, stderr)
	}
	// A pattern is no service name, and the error says so.
	if rc, _, stderr := ctl("start", "r*"); rc == 0 || !strings.Contains(stderr, "takes no pattern") || strings.Contains(stderr, "unexpected reply") {
		t.Errorf("start 'r*': exit %d: %s", rc, stderr)
	}
	if rc, _, stderr := ctl("start", "puller"); rc != 0 {
		t.Fatalf("start puller: exit %d: %s", rc, stderr)
	}
	if rc, out, _ := ctl("is-active", "rs"); rc != 0 {
		t.Errorf("rs is %s after its dependent started, want active", strings.TrimSpace(out))
	}
	if rc, _, stderr := ctl("start", "st"); rc != 0 {
		t.Fatalf("start st: exit %d: %s", rc, stderr)
	}
	if rc, _, _ := ctl("stop", "st"); rc == 0 {
		t.Errorf("stop st by hand: exit 0, want a refusal")
	}
	if rc, out, _ := ctl("is-active", "st"); rc != 0 {
		t.Errorf("st is %s after a refused stop, want active", strings.TrimSpace(out))
	}
}

// A Type=oneshot or Type=forking unit's ExecStartPre= and ExecStartPost=
// run around its ExecStart=, and a failing ExecStartPre= fails the start
// before the command runs (systemd.service(5)). slinit ignored the hooks
// of both types.
func TestConvertedStartHooksE2E(t *testing.T) {
	d := t.TempDir()
	logTo := func(word, file string) string {
		return "/bin/sh -c 'echo " + word + " >> " + filepath.Join(d, file) + "'"
	}
	ctl, _ := e2eDaemon(t, map[string]string{
		"boot": "type = internal\nwaits-for.d = boot.d\n",
		"one": convertedUnit(t, "one", "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStartPre="+logTo("pre", "one")+
			"\nExecStart="+logTo("main", "one")+"\nExecStartPost="+logTo("post", "one")+"\n"),
		"fork": convertedUnit(t, "fork", "[Service]\nType=forking\nPIDFile="+filepath.Join(d, "fork.pid")+
			"\nExecStartPre="+logTo("pre", "fork")+
			"\nExecStart=/bin/sh -c 'echo main >> "+filepath.Join(d, "fork")+"; sleep 1000 & echo $! > "+filepath.Join(d, "fork.pid")+"'"+
			"\nExecStartPost="+logTo("post", "fork")+"\n"),
		"bad": convertedUnit(t, "bad", "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStartPre=/bin/false\nExecStart="+logTo("main", "bad")+"\n"),
		// SuccessExitStatus= applies to every step: the pre step's 7
		// goes on, the command's 7 is a success and the post step runs.
		"sx": convertedUnit(t, "sx", "[Service]\nType=oneshot\nRemainAfterExit=yes\nSuccessExitStatus=7\nExecStartPre=/bin/sh -c 'exit 7'"+
			"\nExecStart=/bin/sh -c 'echo main >> "+filepath.Join(d, "sx")+"; exit 7'\nExecStartPost="+logTo("post", "sx")+"\n"),
	})
	if rc, _, stderr := ctl("start", "sx"); rc != 0 {
		t.Errorf("start sx: exit %d: %s", rc, stderr)
	}
	if got, _ := os.ReadFile(filepath.Join(d, "sx")); string(got) != "main\npost\n" {
		t.Errorf("sx ran %q, want main, post", got)
	}
	for _, name := range []string{"one", "fork"} {
		if rc, _, stderr := ctl("start", name); rc != 0 {
			t.Fatalf("start %s: exit %d: %s", name, rc, stderr)
		}
		got, _ := os.ReadFile(filepath.Join(d, name))
		if string(got) != "pre\nmain\npost\n" {
			t.Errorf("%s ran %q, want pre, main, post", name, got)
		}
		if rc, out, _ := ctl("is-active", name); rc != 0 {
			t.Errorf("%s is %s, want active", name, strings.TrimSpace(out))
		}
	}
	if rc, _, _ := ctl("start", "bad"); rc == 0 {
		t.Errorf("start bad: exit 0, want a failure from its ExecStartPre=")
	}
	if got, err := os.ReadFile(filepath.Join(d, "bad")); err == nil {
		t.Errorf("bad ran its ExecStart= after a failed ExecStartPre=: %q", got)
	}
}

// systemctl takes sshd and sshd.service as the one unit. `slinitctl
// start NAME.service` loaded a second service of that name beside NAME,
// with its own copy of the daemon, and is-active NAME.service answered
// inactive for a running native service.
func TestServiceSuffixNamesTheSameServiceE2E(t *testing.T) {
	ctl, _ := e2eDaemon(t, map[string]string{
		"boot": "type = internal\nwaits-for.d = boot.d\n",
		"run1": "type = process\ncommand = /bin/sleep 1000\n",
	})
	if rc, _, stderr := ctl("start", "run1.service"); rc != 0 {
		t.Fatalf("start run1.service: exit %d: %s", rc, stderr)
	}
	if rc, _, stderr := ctl("start", "run1"); rc != 0 {
		t.Fatalf("start run1: exit %d: %s", rc, stderr)
	}
	for _, name := range []string{"run1", "run1.service"} {
		if rc, out, _ := ctl("is-active", name); rc != 0 {
			t.Errorf("is-active %s: %s (exit %d), want active", name, strings.TrimSpace(out), rc)
		}
	}
	_, list, _ := ctl("list")
	if n := strings.Count(list, "run1"); n != 1 {
		t.Errorf("run1 is listed %d times, want once:\n%s", n, list)
	}
	if rc, _, stderr := ctl("stop", "run1.service"); rc != 0 {
		t.Fatalf("stop run1.service: exit %d: %s", rc, stderr)
	}
	if rc, out, _ := ctl("is-active", "run1"); rc != 3 {
		t.Errorf("is-active run1 after stop run1.service: %s (exit %d), want inactive (3)", strings.TrimSpace(out), rc)
	}
	if rc, _, _ := ctl("start", "nosuch.service"); rc == 0 {
		t.Error("start nosuch.service: exit 0")
	}
}
