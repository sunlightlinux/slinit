package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// What review found around "NAME.service is the service NAME", against
// a live slinit: masks under either name, links and pins made under the
// suffix name, template instances, a doubled suffix, and the wording.
func TestServiceSuffixMasksLinksAndNamesE2E(t *testing.T) {
	const sleeper = "type = process\ncommand = /bin/sleep 1000\n"
	ctl0, sd := e2eDaemon(t, map[string]string{
		"boot": "type = internal\nwaits-for.d = boot.d\n",
		"ua":   sleeper, "uc": sleeper, "ue": sleeper, "nat": sleeper,
		"tp":     "type = process\ncommand = /bin/sh -c \"exec sleep 1000 # $1\"\n",
		"puller": "type = internal\nwaits-for: ua\n",
	})
	ctl := func(args ...string) (int, string, string) { return ctl0(append([]string{"-d", sd}, args...)...) }
	exists := func(rel string) bool { _, err := os.Lstat(filepath.Join(sd, rel)); return err == nil }
	link := func(target, rel string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(sd, rel)); err != nil {
			t.Fatal(err)
		}
	}

	// mask and unmask take the service's name whichever is typed.
	if rc, _, stderr := ctl("mask", "ghost.service"); rc != 0 || !exists("ghost") || exists("ghost.service") {
		t.Errorf("mask ghost.service: exit %d (%s); link ghost %v, ghost.service %v", rc, stderr, exists("ghost"), exists("ghost.service"))
	}
	if rc, out, _ := ctl("is-enabled", "ghost.service"); rc != 1 || strings.TrimSpace(out) != "masked" {
		t.Errorf("is-enabled ghost.service: %q (exit %d), want masked", out, rc)
	}
	if rc, _, stderr := ctl("unmask", "ghost.service"); rc != 0 || exists("ghost") {
		t.Errorf("unmask ghost.service: exit %d (%s); link ghost still there %v", rc, stderr, exists("ghost"))
	}
	link(os.DevNull, "old.service") // a mask made before the change
	if rc, _, stderr := ctl("unmask", "old"); rc != 0 || exists("old.service") {
		t.Errorf("unmask old, masked as old.service: exit %d (%s); link still there %v", rc, stderr, exists("old.service"))
	}
	// A service whose description is here is not masked over under
	// another name either.
	if rc, _, _ := ctl("mask", "nat.service"); rc == 0 || exists("nat.service") {
		t.Errorf("mask nat.service beside the description nat: exit %d, link nat.service made %v", rc, exists("nat.service"))
	}

	// A mask under the suffix name masks the service: not started by
	// either name, nor pulled in.
	link(os.DevNull, "ua.service")
	for _, name := range []string{"ua", "ua.service"} {
		rc, _, stderr := ctl("start", name)
		if rc == 0 || !strings.Contains(stderr, "is masked") || strings.Contains(stderr, "depends on") {
			t.Errorf("start %s, masked as ua.service: exit %d: %s", name, rc, stderr)
		}
	}
	if rc, _, stderr := ctl("start", "puller"); rc != 0 {
		t.Errorf("start puller: exit %d: %s", rc, stderr)
	}
	if rc, out, _ := ctl("is-active", "ua"); rc == 0 {
		t.Errorf("ua, masked as ua.service, is %s after its puller started", strings.TrimSpace(out))
	}
	// Loaded and stopped, then masked under the other name.
	for _, args := range [][]string{{"start", "uc.service"}, {"stop", "uc.service"}} {
		if rc, _, stderr := ctl(args...); rc != 0 {
			t.Fatalf("%v: exit %d: %s", args, rc, stderr)
		}
	}
	link(os.DevNull, "uc.service")
	for _, name := range []string{"uc.service", "uc"} {
		if rc, _, stderr := ctl("start", name); rc == 0 {
			t.Errorf("start %s after the mask: started (%s)", name, stderr)
		}
	}

	// An enable link made under the suffix name: is-enabled sees it by
	// either name, and disable by either name removes it.
	link("../ue", "boot.d/ue.service")
	for _, name := range []string{"ue", "ue.service"} {
		if rc, out, _ := ctl("is-enabled", name); rc != 0 || strings.TrimSpace(out) != "enabled" {
			t.Errorf("is-enabled %s with the link boot.d/ue.service: %q (exit %d)", name, strings.TrimSpace(out), rc)
		}
	}
	if rc, _, stderr := ctl("enable", "ue"); rc != 0 || exists("boot.d/ue") {
		t.Errorf("enable ue, enabled as ue.service: exit %d (%s); a second link made %v", rc, stderr, exists("boot.d/ue"))
	}
	if rc, _, stderr := ctl("disable", "ue"); rc != 0 || exists("boot.d/ue.service") || exists("boot.d/ue") {
		t.Errorf("disable ue: exit %d (%s); links left: ue.service %v, ue %v", rc, stderr, exists("boot.d/ue.service"), exists("boot.d/ue"))
	}
	if rc, out, _ := ctl("is-enabled", "ue.service"); rc != 1 || strings.TrimSpace(out) != "disabled" {
		t.Errorf("is-enabled ue.service after disable: %q (exit %d)", strings.TrimSpace(out), rc)
	}
	if rc, _, stderr := ctl("enable", "ue.service"); rc != 0 || !exists("boot.d/ue") || exists("boot.d/ue.service") {
		t.Errorf("enable ue.service: exit %d (%s); link ue %v, ue.service %v", rc, stderr, exists("boot.d/ue"), exists("boot.d/ue.service"))
	}
	if rc, _, stderr := ctl("disable", "ue.service"); rc != 0 || exists("boot.d/ue") {
		t.Errorf("disable ue.service: exit %d (%s); link ue left %v", rc, stderr, exists("boot.d/ue"))
	}

	// The argument of a native template is its own: tp@22.service is
	// the instance with the argument "22.service", beside tp@22.
	for _, name := range []string{"tp@22.service", "tp@22"} {
		if rc, _, stderr := ctl("start", name); rc != 0 {
			t.Fatalf("start %s: exit %d: %s", name, rc, stderr)
		}
	}
	_, list, _ := ctl("list")
	if n := strings.Count(list, "tp@22"); n != 2 || !strings.Contains(list, "tp@22.service") {
		t.Errorf("tp@22 and tp@22.service are listed %d times, want the two instances:\n%s", n, list)
	}
	if rc, out, _ := ctl("is-active", "tp@22.service"); rc != 0 {
		t.Errorf("tp@22.service, argument 22.service: %s (exit %d)", strings.TrimSpace(out), rc)
	}

	// A doubled suffix is no name of the service; what is not found is
	// said to be not found, under the name asked for.
	if rc, _, _ := ctl("start", "nat.service.service"); rc == 0 {
		t.Error("start nat.service.service: exit 0")
	}
	if rc, out, _ := ctl("is-active", "nat"); rc == 0 {
		t.Errorf("nat is %s after start nat.service.service", strings.TrimSpace(out))
	}
	if rc, _, stderr := ctl("start", "nosuch.service"); rc == 0 || !strings.Contains(stderr, "service 'nosuch.service' not found") {
		t.Errorf("start nosuch.service: exit %d: %s", rc, stderr)
	}

	// status says which service it is; find (is-active, no load) knows
	// the suffix name of a service loaded under its own.
	if rc, _, stderr := ctl("start", "nat"); rc != 0 {
		t.Fatalf("start nat: exit %d: %s", rc, stderr)
	}
	if rc, out, _ := ctl("is-active", "nat.service"); rc != 0 {
		t.Errorf("is-active nat.service, loaded as nat: %s (exit %d)", strings.TrimSpace(out), rc)
	}
	if _, out, _ := ctl("status", "nat.service"); !strings.Contains(out, "Service: nat\n") {
		t.Errorf("status nat.service does not name the service nat:\n%s", out)
	}
}

// is-failed --quiet prints nothing and the exit status answers, as
// systemctl's; it printed FAILED or the state all the same.
func TestIsFailedQuietPrintsNothingE2E(t *testing.T) {
	ctl, _ := e2eDaemon(t, map[string]string{
		"boot": "type = internal\nwaits-for.d = boot.d\n",
		"ok":   "type = internal\n",
		"bad":  "type = process\ncommand = /bin/false\nrestart = no\n",
	})
	for _, n := range []string{"ok", "bad"} {
		if rc, _, stderr := ctl("start", n); rc != 0 {
			t.Fatalf("start %s: exit %d: %s", n, rc, stderr)
		}
	}
	// The process of bad ends on its own, a moment after the start.
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if rc, _, _ := ctl("is-failed", "-q", "bad"); rc == 0 {
			break
		}
	}
	for name, want := range map[string]int{"bad": 0, "ok": 1} {
		for _, flag := range []string{"-q", "--quiet"} {
			if rc, out, _ := ctl("is-failed", flag, name); out != "" || rc != want {
				t.Errorf("is-failed %s %s: exit %d (want %d), printed %q", flag, name, rc, want, out)
			}
		}
		if rc, out, _ := ctl("is-failed", name); out == "" || rc != want {
			t.Errorf("is-failed %s: exit %d (want %d), printed %q: without -q it says the state", name, rc, want, out)
		}
	}
}
