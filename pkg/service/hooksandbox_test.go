package service

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/bpfiface"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// The hooks are confined with sandbox-hooks alone, and not those with "+";
// no-new-privs stands for the rest here, which goes the same way.
func TestSandboxHooks(t *testing.T) {
	if b, err := os.ReadFile("/proc/self/status"); err != nil || strings.Contains(string(b), "NoNewPrivs:\t1") {
		t.Skip("no /proc, or every process here has no-new-privs")
	}
	runner := buildRunner(t)
	for _, tc := range []struct {
		name          string
		sandbox, plus bool
		want          string
	}{
		{"off", false, false, "0"},
		{"on", true, false, "1"},
		{"on, privileged", true, true, "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			set.SetRunnerPath(runner)
			dir := t.TempDir()
			hook := func(name string) []string {
				return []string{"/bin/sh", "-c", `while read -r k v; do [ "$k" != NoNewPrivs: ] || echo "$v $VAR"; done ` +
					"< /proc/self/status > " + dir + "/" + name + ".tmp; mv " + dir + "/" + name + ".tmp " + dir + "/" + name}
			}
			svc := NewProcessService(set, "p")
			svc.SetCommand([]string{"/bin/sleep", "60"})
			svc.Record().SetNoNewPrivs(true)
			svc.Record().SetSandboxHooks(tc.sandbox)
			svc.SetEnvVar("VAR", "its")
			svc.SetPreStartCommand(hook("pre-start"))
			svc.SetPostStartCommand(hook("post-start"))
			svc.SetPreStopHook(hook("pre-stop"))
			svc.SetFinishCommand(hook("finish"))
			svc.SetHookTimeout(time.Minute)
			svc.SetPrivilegedHooks(PrivilegedHooks{PreStart: tc.plus, PostStart: tc.plus, PreStop: tc.plus, Finish: tc.plus})
			set.AddService(svc)
			set.StartService(svc)
			mustReachState(t, svc, StateStarted)
			waitUntil(t, "the post-start-command", func() bool { return wordsIn(t, filepath.Join(dir, "post-start")) != "" })
			stopWithin(t, set, svc, 30*time.Second)
			for _, h := range []string{"pre-start", "post-start", "pre-stop", "finish"} {
				if got := wordsIn(t, filepath.Join(dir, h)); got != tc.want+" its" {
					t.Errorf("%s: NoNewPrivs and $VAR = %q, want %q", h, got, tc.want+" its")
				}
			}
		})
	}
}

// A confined hook fails the start with its status, and is killed with its
// process group when its time is up.
func TestSandboxHooksEnd(t *testing.T) {
	runner := buildRunner(t)
	for name, tc := range map[string]struct {
		script string
		limit  time.Duration
		want   string
	}{
		"status":  {"exit 7", time.Minute, "exit status 7"},
		"timeout": {"echo $$ > pid; sleep 1000; :", 2 * time.Second, "timed out"},
		"exec":    {"", time.Minute, "pre-start-command failed"},
	} {
		t.Run(name, func(t *testing.T) {
			logger := &textLogger{}
			set := NewServiceSet(logger)
			set.SetRunnerPath(runner)
			dir := t.TempDir()
			svc := NewProcessService(set, "p")
			svc.SetCommand([]string{"/bin/sleep", "60"})
			svc.SetWorkingDir(dir)
			svc.Record().SetNoNewPrivs(true)
			svc.Record().SetSandboxHooks(true)
			svc.SetHookTimeout(tc.limit)
			svc.SetPreStartCommand([]string{"/bin/sh", "-c", tc.script})
			if tc.script == "" {
				svc.SetPreStartCommand([]string{dir + "/none"})
			}
			set.AddService(svc)
			set.StartService(svc)
			waitUntil(t, "the start to fail", func() bool {
				set.queueMu.Lock()
				defer set.queueMu.Unlock()
				return svc.state.Load() == StateStopped && svc.DidStartFail()
			})
			if name == "timeout" {
				pid, err := strconv.Atoi(wordsIn(t, filepath.Join(dir, "pid")))
				if err != nil {
					t.Fatal(err)
				}
				waitUntil(t, "the hook's end", func() bool { return syscall.Kill(pid, 0) == syscall.ESRCH })
			}
			logger.mu.Lock()
			defer logger.mu.Unlock()
			if log := strings.Join(logger.errors, "\n"); !strings.Contains(log, tc.want) {
				t.Errorf("no %q in the log:\n%s", tc.want, log)
			}
		})
	}
}

// A hook leaves the record of the filters the service's process runs under
// alone: the stop-command and the reload-command are to run under the same.
func TestSandboxHooksKeepTheFilters(t *testing.T) {
	runner := buildRunner(t)
	set, _ := newTestSet()
	set.SetRunnerPath(runner)
	dir := t.TempDir()
	hook := func(name string) []string { return []string{"/bin/sh", "-c", ": > " + filepath.Join(dir, name)} }
	svc := NewProcessService(set, "p")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.Record().SetNoNewPrivs(true)
	svc.Record().SetSandboxHooks(true)
	svc.SetHookTimeout(time.Minute)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)

	dev, iface := &process.DeviceFilter{Policy: "closed", On: true}, &bpfiface.Filter{}
	set.WithGraphLock(func() {
		svc.deviceRun, svc.ifaceRun = dev, iface
		svc.SetPostStartCommand(hook("post-start"))
		svc.SetControlCommands(map[string][]string{"HUP": hook("control")})
		svc.SetPreStopHook(hook("pre-stop"))
		svc.SetFinishCommand(hook("finish"))
		svc.launchPostStartCommand()
	})
	// Under the lock once the hook has run: it is started under it.
	check := func(name string) {
		t.Helper()
		waitUntil(t, "the "+name+" hook", fileExists(filepath.Join(dir, name)))
		set.WithGraphLock(func() {
			if svc.deviceRun != dev {
				t.Errorf("%s: the device filter's record is now %+v", name, svc.deviceRun)
			}
			if svc.ifaceRun != iface {
				t.Errorf("%s: the interface filter's record was replaced", name)
			}
			svc.deviceRun, svc.ifaceRun = dev, iface
		})
	}
	check("post-start")
	if _, err := set.SignalService(svc, syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	check("control")
	stopWithin(t, set, svc, 30*time.Second)
	check("pre-stop")
	check("finish")
}
