package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// After a reload has changed or removed run-as of a running service, every
// command launched without a start runs as the user of the configuration in
// force, as systemd's do after a daemon-reload.
func TestCommandsRunAsTheUserInForce(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	for _, c := range []struct {
		name string
		uid  uint32
		want string
	}{{"changed", 1, "1"}, {"removed", 0, "0"}} {
		t.Run(c.name, func(t *testing.T) {
			dir := worldWritableDir(t)
			set, log := newTestSet()
			// A file for each user a command has run as.
			id := func(what string) []string {
				return []string{"/bin/sh", "-c", "u=$(id -u); echo $u > " + filepath.Join(dir, what) + ".$u"}
			}
			ranAs := func(what string) bool {
				_, err := os.Stat(filepath.Join(dir, what+"."+c.want))
				return err == nil
			}
			notAs := func(what string) {
				t.Helper()
				if m, _ := filepath.Glob(filepath.Join(dir, what+".*")); len(m) != 1 || !strings.HasSuffix(m[0], "."+c.want) {
					t.Errorf("%s: ran as %v, want %s alone", what, m, c.want)
				}
			}

			p := NewProcessService(set, "p")
			p.SetCommand([]string{"/bin/sh", "-c", id("p-main")[2] + "; exec sleep 60"})
			p.SetSmoothRecovery(true)
			p.SetRestartDelay(0)
			b := NewBGProcessService(set, "b")
			pidFile := filepath.Join(dir, "pid")
			b.SetCommand([]string{"/bin/sh", "-c", id("b-main")[2] +
				"; rm -f " + pidFile + "; sleep 60 >/dev/null 2>&1 & echo $! > " + pidFile + "; chmod 666 " + pidFile})
			b.SetPIDFile(pidFile)
			b.SetSmoothRecovery(true)
			b.SetRestartDelay(0)
			s := NewScriptedService(set, "s")
			s.SetStartCommand(id("s-main"))

			p.SetStopCommand(id("p-stop"))
			p.SetStopTimeout(time.Second)
			b.SetStopTimeout(time.Second)
			p.SetFinishCommand(id("p-finish"))
			b.SetStopCommand(id("b-stop"))
			b.SetFinishCommand(id("b-finish"))
			s.SetStopCommand(id("s-stop"))
			s.SetFinishCommand(id("s-finish"))
			p.SetReloadCommand(id("p-reload"))
			b.SetReloadCommand(id("b-reload"))
			s.SetReloadCommand(id("s-reload"))
			for _, svc := range []Service{p, b, s} {
				svc.(interface{ SetRunAs(uid, gid uint32) }).SetRunAs(65534, 65534)
				set.AddService(svc)
				set.StartService(svc)
				if st := waitState(t, svc, StateStarted, 10*time.Second); st != StateStarted {
					t.Fatalf("%s: %v: %v", svc.Name(), st, log.errors)
				}
			}
			waitUntil(t, "the first run", func() bool {
				for _, w := range []string{"p-main", "b-main", "s-main"} {
					if _, err := os.Stat(filepath.Join(dir, w+".65534")); err != nil {
						return false
					}
				}
				return true
			})
			set.WithGraphLock(func() { // as a reload does
				for _, svc := range []Service{p, b, s} {
					svc.(interface{ SetRunAs(uid, gid uint32) }).SetRunAs(c.uid, c.uid)
				}
			})

			for _, svc := range []Service{p, b, s} {
				if _, err := set.RunReloadCommand(svc); err != nil {
					t.Errorf("%s: reload-command: %v", svc.Name(), err)
				}
				notAs(svc.Name() + "-reload")
			}
			for _, svc := range []Service{p, b} {
				var pid int
				set.WithGraphLock(func() { pid = svc.PID() })
				unix.Kill(pid, unix.SIGKILL)
				waitUntil(t, svc.Name()+" launched again", func() bool { return ranAs(svc.Name() + "-main") })
				waitUntil(t, svc.Name()+" up again", func() bool {
					n := 0
					set.WithGraphLock(func() { n = svc.PID() })
					return n > 0 && n != pid && svc.State() == StateStarted
				})
				notAs(svc.Name() + "-finish")
			}
			for _, svc := range []Service{p, b, s} {
				set.StopService(svc)
				if st := waitState(t, svc, StateStopped, 20*time.Second); st != StateStopped {
					t.Fatalf("%s: %v", svc.Name(), st)
				}
				notAs(svc.Name() + "-stop")
				notAs(svc.Name() + "-finish")
			}
		})
	}
}
