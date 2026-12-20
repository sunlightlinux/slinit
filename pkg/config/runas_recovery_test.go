package config

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A running service reloaded with a run-as that does not resolve is not
// launched again with the user it had: the run ends when its process does.
func TestNoRecoveryWithoutTheUser(t *testing.T) {
	for _, typ := range []string{"process", "process, env-generator", "bgprocess"} {
		t.Run(typ, func(t *testing.T) {
			dir := t.TempDir()
			ran, pidFile := filepath.Join(dir, "ran"), filepath.Join(dir, "pid")
			sh := filepath.Join(dir, "run.sh")
			body := "type = process\ncommand = " + sh + "\n"
			script := "#!/bin/sh\necho main >> " + ran + "\nexec sleep 60\n"
			switch typ {
			case "bgprocess":
				body = "type = bgprocess\ncommand = " + sh + "\npid-file = " + pidFile + "\n"
				script = "#!/bin/sh\necho main >> " + ran + "\nsleep 60 >/dev/null 2>&1 &\necho $! > " + pidFile + "\n"
			case "process, env-generator":
				gen := filepath.Join(dir, "gen.sh")
				if err := os.WriteFile(gen, []byte("#!/bin/sh\necho generator >> "+ran+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				body += "env-generator = " + gen + "\n"
			}
			body += "smooth-recovery = true\nrestart-delay = 0\n"
			if err := os.WriteFile(sh, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			sd, set, dl := newReloadTestLoader(t)
			writeServiceFile(t, sd, "svc", body)
			svc, err := dl.LoadService("svc")
			if err != nil {
				t.Fatal(err)
			}
			pid := func() (pid int) {
				set.WithGraphLock(func() { pid = svc.PID() })
				return pid
			}
			wait := func(what string, done func() bool) {
				t.Helper()
				for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(time.Millisecond) {
					if time.Now().After(end) {
						t.Fatalf("%s: %v", what, svc.State())
					}
				}
			}
			runs := func() string { b, _ := os.ReadFile(ran); return string(b) }
			set.StartService(svc)
			wait("the start", func() bool {
				return svc.State() == service.StateStarted && pid() > 0 && strings.Contains(runs(), "main")
			})
			before := runs()
			writeServiceFile(t, sd, "svc", body+"run-as = slinit-test-nobody\n")
			set.WithGraphLock(func() { _, err = dl.ReloadService(svc) })
			if err != nil {
				t.Fatal(err)
			}
			first := pid()
			if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			wait("the end of the run", func() bool { return svc.State() == service.StateStopped || pid() != first && pid() > 0 })
			if svc.State() != service.StateStopped {
				t.Errorf("process %d launched, with the user of the configuration before", pid())
				set.StopService(svc)
				wait("the stop", func() bool { return svc.State() == service.StateStopped })
			}
			if got := runs(); got != before {
				t.Errorf("ran %q, then %q", before, strings.TrimPrefix(got, before))
			}
		})
	}
}
