package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// convertDir converts a service directory with these files, all of them
// executable, and gives the description of the service, as slinit reads it,
// and of its log service.
func convertDir(t *testing.T, files map[string]string) (dir string, desc, log *config.ServiceDescription, warns []warning) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "svc")
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg, warns, err := convertService(dir)
	if err != nil {
		t.Fatal(err)
	}
	read := func(c *slinitConfig) *config.ServiceDescription {
		var buf bytes.Buffer
		emitSlinitFile(&buf, c)
		d, err := config.Parse(&buf, "svc", "svc")
		if err != nil {
			t.Fatalf("does not parse: %v", err)
		}
		return d
	}
	if cfg.logChild != nil {
		log = read(cfg.logChild)
	}
	return dir, read(cfg), log, warns
}

// A conf file is shell code. Read as an environment file, void-getty's gave
// every tty what it has in an "if" for the first.
func TestConfIsReadByTheShell(t *testing.T) {
	dir, desc, _, _ := convertDir(t, map[string]string{
		"run":  "#!/bin/sh\n[ -r conf ] && . ./conf\nexec echo $OPTS\n",
		"conf": "if [ -e /none ]; then\n  OPTS=wrong\nelse\n  OPTS=right\nfi\n",
	})
	cmd := exec.Command(desc.Command[0], desc.Command[1:]...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "right\n" {
		t.Errorf("%q: %v %q", desc.Command, err, out)
	}
	// Also where nothing but the conf makes it need a shell.
	_, desc, _, _ = convertDir(t, map[string]string{
		"run": "#!/bin/sh\n[ -r conf ] && . ./conf\nexec sleep 1\n", "conf": "umask 077\n",
	})
	if desc.Command[0] != "/bin/sh" {
		t.Errorf("command %q does not read the conf", desc.Command)
	}
}

// The log service was made and nothing started it: the daemon's output
// went into a pipe nobody read.
func TestLogServiceIsStarted(t *testing.T) {
	_, desc, log, _ := convertDir(t, map[string]string{
		"run": "#!/bin/sh\nexec sleep 1\n", "log/run": "#!/bin/sh\nexec cat\n",
	})
	if !slices.Contains(desc.WaitsFor, "svc-log") {
		t.Errorf("waits-for %v, want svc-log", desc.WaitsFor)
	}
	if log == nil || log.ConsumerOf != "svc" {
		t.Errorf("log service %+v", log)
	}
}

// With log/down runsv starts the service and not the log service; a
// waits-for on one that is manual never ends. It runs no finish and no
// control script for the log service either.
func TestLogServiceThatIsDown(t *testing.T) {
	_, desc, log, warns := convertDir(t, map[string]string{
		"run": "#!/bin/sh\nexec sleep 1\n", "log/run": "#!/bin/sh\nexec cat\n", "log/down": "",
		"log/finish": "#!/bin/sh\n", "log/control/t": "#!/bin/sh\n",
	})
	if len(desc.WaitsFor) != 0 || !log.ManualStart {
		t.Errorf("waits-for %v, log manual %v", desc.WaitsFor, log.ManualStart)
	}
	if len(log.FinishCommand) != 0 || len(log.ControlCommands) != 0 {
		t.Errorf("log service: finish-command %q, control-commands %q", log.FinishCommand, log.ControlCommands)
	}
	if !slices.ContainsFunc(warns, func(w warning) bool { return w.level == "WARN" && strings.Contains(w.msg, "log/down") }) {
		t.Errorf("warnings %v", warns)
	}
}

// A run that is a link to a program was given to /bin/sh.
func TestRunThatIsAProgram(t *testing.T) {
	dir, _, _, _ := convertDir(t, map[string]string{"run": "", "log/run": "", "finish": "", "check": ""})
	for _, name := range []string{"run", "log/run", "finish", "check"} {
		p := filepath.Join(dir, name)
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/proc/self/exe", p); err != nil {
			t.Fatal(err)
		}
	}
	cfg, _, err := convertService(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]string{"run": cfg.command, "log/run": cfg.logChild.command,
		"finish": cfg.finishCommand, "check": cfg.readyCheckCmd} {
		if want := joinCommand([]string{filepath.Join(dir, name)}); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// "#!/bin/sh -" ends the options, and -c is one.
func TestShellWithAnOptionEnd(t *testing.T) {
	for _, line := range []string{"#!/bin/sh -", "#!/bin/sh --", "#! /usr/bin/env -S sh -e --"} {
		argv := append(shellOf(line+"\n"), "-c", `echo "$0"`, "x")
		if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil || string(out) != "x\n" {
			t.Errorf("%s: %q: %v %q", line, argv, err, out)
		}
		if c := withoutChecks(line+"\n", "/x/run"); c == "" || strings.Contains(c, " - ") || strings.Contains(c, " -- ") {
			t.Errorf("%s: %q", line, c)
		}
	}
}

// An sv started as a program is not the function: that is said.
func TestSvAsAProgramIsWarnedAbout(t *testing.T) {
	const plain = "#!/bin/sh\nexec sleep 1\n"
	for _, line := range []string{"/usr/bin/sv check a", "exec sv t a",
		"nice -n 5 sv t a", "env LC_ALL=C sv check a", "env -i A=1 B= sv check a",
		"chpst -u nobody:nogroup sv t a", "chpst -e ./env -n 5 sv t a", "exec chpst -P sv -v t a",
		"ionice -c 3 sv t a", "timeout -k 5 10 sv t a", "/usr/bin/nice sv t a", "setsid -w sv t a"} {
		for _, files := range []map[string]string{
			{"run": "#!/bin/sh\nif true; then " + line + "; fi\nexec sleep 1\n"},
			{"run": plain, "finish": "#!/bin/sh\n" + line + "\n"},
			{"run": plain, "control/t": "#!/bin/sh\n" + line + "\n"},
		} {
			if _, _, _, warns := convertDir(t, files); !warned(warns) {
				t.Errorf("%v: no warning: %v", files, warns)
			}
		}
	}
	// sv run by the shell itself, after one of those programs or beside it.
	for _, line := range []string{"nice -n 5 true && sv t a", "env; sv t a", "chpst -u nobody true || sv t a"} {
		if svProgramRe.MatchString(line) {
			t.Errorf("%q: taken for an sv started as a program", line)
		}
	}
	_, desc, _, warns := convertDir(t, map[string]string{"run": plain, "finish": "#!/bin/sh\ncd /etc/sv && sv check a\n"})
	if warned(warns) || desc.HookTimeout < 10*time.Second {
		t.Errorf("warnings %v, hook-timeout %v: sv check waits seven seconds", warns, desc.HookTimeout)
	}
}

// runsv starts a service again for ever; three failures in ten seconds
// ended the converted one.
func TestRestartsAreNotLimited(t *testing.T) {
	cfg, _, _ := convertService(func() string {
		dir, _, _, _ := convertDir(t, map[string]string{"run": "#!/bin/sh\nexec sleep 1\n"})
		return dir
	}())
	var buf bytes.Buffer
	emitSlinitFile(&buf, cfg)
	if !strings.Contains(buf.String(), "\nrestart-limit-count = 0\n") {
		t.Errorf("no restart-limit-count = 0 in:\n%s", buf.String())
	}
}

// runsv runs finish and control scripts itself, as root and in the service
// directory: chpst is for the daemon alone.
func TestChpstIsForTheDaemonAlone(t *testing.T) {
	const chpst = "#!/bin/sh\nexec chpst -u nobody sleep 1\n"
	_, desc, _, _ := convertDir(t, map[string]string{
		"run": chpst, "finish": "#!/bin/sh\n", "control/h": "#!/bin/sh\n",
	})
	if desc.RunAs != "nobody" || !desc.Privileged.Finish {
		t.Errorf("run-as %q, finish-command as root %v", desc.RunAs, desc.Privileged.Finish)
	}
	for _, files := range []map[string]string{
		{"run": chpst, "check": "#!/bin/sh\n"},
		{"run": "#!/bin/sh\nexec chpst -C /tmp sleep 1\n", "finish": "#!/bin/sh\n"},
	} {
		dir, desc, _, _ := convertDir(t, files)
		if desc.RunAs != "" || desc.WorkingDir != dir || desc.Command[0] != "/bin/sh" {
			t.Errorf("%v: run-as %q, working-dir %q, command %q", files, desc.RunAs, desc.WorkingDir, desc.Command)
		}
	}
}

// A control script comes before the signal, which runsv then sends unless
// the script exits 0.
func TestControlScripts(t *testing.T) {
	_, desc, _, warns := convertDir(t, map[string]string{
		"run":       "#!/bin/sh\nexec sleep 1\n",
		"control/t": "#!/bin/sh\necho ran\nexit ${FAIL:-0}\n",
		"control/u": "#!/bin/sh\n",
	})
	argv := desc.ControlCommands["TERM"]
	if len(desc.ControlCommands) != 1 || len(argv) == 0 {
		t.Fatalf("%q", desc.ControlCommands)
	}
	if !slices.ContainsFunc(warns, func(w warning) bool { return w.level == "WARN" && strings.Contains(w.msg, "control/u") }) {
		t.Errorf("control/u: %v", warns)
	}
	for _, fail := range []string{"0", "1"} {
		victim := exec.Command("sleep", "300")
		if err := victim.Start(); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(argv[0], append(slices.Clone(argv[1:]), strconv.Itoa(victim.Process.Pid))...)
		cmd.Env = append(os.Environ(), "FAIL="+fail)
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != "ran\n" {
			t.Errorf("FAIL=%s: %v %q", fail, err, out)
		}
		if fail == "0" || err != nil {
			_ = victim.Process.Kill()
		}
		_ = victim.Wait()
		if got := victim.ProcessState.String(); (got == "signal: terminated") != (fail == "1") {
			t.Errorf("FAIL=%s: the process ended by %q", fail, got)
		}
	}
}

// sv.sh is read by whatever shell the script names.
func TestSvUnderSlinit(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	fake := "#!/bin/sh\necho \"$*\" >> " + log + "\n[ \"$2 $3\" != 'is-started down' ]\n"
	if err := os.WriteFile(filepath.Join(bin, "slinitctl"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(bin, "my-svc", "finish")
	if err := os.Mkdir(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, sh := range []string{"sh", "dash", "bash"} {
		if _, err := exec.LookPath(sh); err != nil {
			continue
		}
		for _, c := range []struct{ call, want string }{
			{"sv check up", "--system is-started up"},
			{"sv -w 0 check /var/service/down", "--system is-started down\n1"},
			{"sv d $(dirname $0)", "--system --no-wait stop my-svc"},
			{"sv restart a/ .", "--system --no-wait restart a\n--system --no-wait restart my-svc"},
			{"sv 1 up", "--system signal USR1 up"},
			{"sv nonsense up", "100"},
			{"echo $1 $2 >> " + log, "11 0"},
			{"sv once a", "--system once a"},
			{"sv t /etc/sv/foo/log bar/log/ ./log", "--system signal TERM foo-log\n--system signal TERM bar-log\n--system signal TERM my-svc-log"},
			{"cd / && mkdir -p " + bin + "/x/log && cd " + bin + "/x/log && sv t . ..", "--system signal TERM x-log\n--system signal TERM x"},
			{"sv t /var/service/log", "--system signal TERM log"},
		} {
			_ = os.Truncate(log, 0)
			text := "#!/usr/bin/env " + sh + "\n" + c.call + " || echo $? >> " + log + "\n"
			if err := os.WriteFile(script, []byte(text), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(sh, "-c", svShell, script, "11", "0")
			cmd.Dir = filepath.Dir(script)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
			out, _ := cmd.CombinedOutput()
			got, _ := os.ReadFile(log)
			if strings.TrimSpace(string(got)) != c.want || len(out) != 0 {
				t.Errorf("%s: %s: asked %q, want %q; output %q", sh, c.call, got, c.want, out)
			}
		}
	}
}

// Void's keyd exits until udevd's supervise/pid matches, and postgresql's
// control/t reads /run/runit/supervise.NAME/pid: files slinit does not
// keep, which went unsaid in a run script and under that path.
func TestScriptsThatReadSuperviseAreWarned(t *testing.T) {
	for name, script := range map[string]string{
		"run":   "#!/bin/sh\n[ \"$(cat /var/service/udevd/supervise/pid)\" ] || exit 1\nexec /bin/true\n",
		"check": "#!/bin/sh\nkill -0 $(cat /run/runit/supervise.x/pid)\n",
	} {
		if w := superviseWarnings(name, script); len(w) != 1 || w[0].level != "WARN" {
			t.Errorf("%s: %v", name, w)
		}
		dir := t.TempDir()
		for f, body := range map[string]string{"run": "#!/bin/sh\nexec /bin/true\n", name: script} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		_, warns, err := convertService(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(warns, func(w warning) bool { return strings.HasPrefix(w.msg, name+" reads supervise/") }) {
			t.Errorf("%s: %v", name, warns)
		}
	}
}
