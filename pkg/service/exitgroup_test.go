package service

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// With exit-type = cgroup what the main process started and left in its own
// process group, as a shell's background job is, is the service from then
// on. It was killed with the group at the exit of the main process.
func TestExitTypeCgroupKeepsTheGroupOfTheMainProcess(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  ExitType
		left bool
	}{
		{"cgroup", ExitTypeCgroup, true},
		{"main", ExitTypeMain, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			cg := filepath.Join(dir, "cg")
			if err := os.Mkdir(cg, 0o755); err != nil {
				t.Fatal(err)
			}
			write := func(name, v string) {
				tmp := filepath.Join(dir, name+".tmp")
				if err := os.WriteFile(tmp, []byte(v), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(tmp, filepath.Join(cg, name)); err != nil {
					t.Fatal(err)
				}
			}
			workerFile := filepath.Join(dir, "worker.pid")
			script := filepath.Join(dir, "launch.sh")
			if err := os.WriteFile(script, []byte("sleep 300 &\necho $! > "+workerFile+
				"\necho $$ > "+filepath.Join(dir, "main.pid")+"\nwait\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			svc := NewProcessService(set, "p")
			svc.SetCommand([]string{"/bin/sh", script})
			svc.SetExitType(tc.typ)
			main := startStopTest(t, set, svc, dir)
			worker := waitPIDFile(t, workerFile)
			t.Cleanup(func() { killIfAlive(worker) })
			if pgid, err := syscall.Getpgid(worker); err != nil || pgid != main {
				t.Fatalf("process group of the worker = %d, %v; want that of the main process %d", pgid, err, main)
			}
			write("cgroup.events", "populated 1\nfrozen 0\n")
			write("cgroup.procs", strconv.Itoa(worker)+"\n")
			runsIn(svc.Record(), cg)

			killIfAlive(main)
			if tc.left {
				waitUntil(t, "the exit of the main process to be acted on", func() bool {
					set.queueMu.Lock()
					defer set.queueMu.Unlock()
					return svc.drain != nil
				})
				if st := procStateOf(worker); st == "" || st == "Z" {
					t.Errorf("the worker left in the cgroup is gone (state %q)", st)
				}
				if st := svc.State(); st != StateStarted {
					t.Errorf("state = %v, want STARTED on the worker", st)
				}
				// slinitctl signal reaches it, the service's process now.
				if has, err := set.SignalService(svc, syscall.SIGKILL); !has || err != nil {
					t.Errorf("signal to the service = %v, %v; want it sent", has, err)
				}
				waitUntil(t, "the signal to end the worker", func() bool {
					st := procStateOf(worker)
					return st == "" || st == "Z"
				})
				write("cgroup.events", "populated 0\nfrozen 0\n")
			}
			if got := waitState(t, svc, StateStopped, 10*time.Second); got != StateStopped {
				t.Fatalf("state = %v, want STOPPED", got)
			}
			waitUntil(t, "the worker to be gone", func() bool {
				st := procStateOf(worker)
				return st == "" || st == "Z"
			})
		})
	}
}

// procStateOf is the state letter of /proc/PID/stat, "" for no process.
func procStateOf(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	_, rest, _ := strings.Cut(string(b), ") ")
	return rest[:1]
}

// A start cut short, by a stop or by its start-timeout, ends what the main
// process had started too. The interrupt goes to the process group, and a
// shell's background job ignores it: exit-type = cgroup then waited 30 s for
// it, sent it nothing, and left it running.
func TestInterruptedStartEndsTheCgroup(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		t.Run("timeout="+strconv.FormatBool(timeout), func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			cg := filepath.Join(dir, "cg")
			if err := os.Mkdir(cg, 0o755); err != nil {
				t.Fatal(err)
			}
			wf := filepath.Join(dir, "worker.pid")
			script := filepath.Join(dir, "s.sh")
			// A background job of a shell ignores SIGINT.
			if err := os.WriteFile(script, []byte("sleep 300 &\necho $! > "+wf+"\nwait\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			svc := NewProcessService(set, "p")
			svc.SetCommand([]string{"/bin/sh", script})
			svc.SetExitType(ExitTypeCgroup)
			svc.SetReadyNotification(3, "")
			svc.SetStartTimeout(time.Hour)
			set.AddService(svc)
			set.StartService(svc)
			worker := waitPIDFile(t, wf)
			t.Cleanup(func() { killIfAlive(worker) })
			if err := os.WriteFile(filepath.Join(cg, "cgroup.events"), []byte("populated 1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cg, "cgroup.procs"), []byte(strconv.Itoa(worker)+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			set.queueMu.Lock()
			svc.Record().SetCgroupPath(cg)
			svc.Record().runCgroup.Store(nil)
			svc.Record().enterCgroup()
			if st := svc.State(); st != StateStarting {
				t.Errorf("state %v, want STARTING", st)
			}
			if timeout {
				svc.armTimer(time.Millisecond, timerStartTimeout)
			}
			set.queueMu.Unlock()
			if !timeout {
				set.StopService(svc)
			}
			waitUntil(t, "the main process to go", func() bool { return svc.PID() <= 0 })
			ok := false
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && !ok; time.Sleep(10 * time.Millisecond) {
				ok = procStateOf(worker) == "" || procStateOf(worker) == "Z"
			}
			if !ok {
				t.Errorf("state %v: what the interrupted start left runs on, unsignalled", svc.State())
			}
			_ = os.WriteFile(filepath.Join(cg, "cgroup.events"), []byte("populated 0\n"), 0o644)
			mustReachState(t, svc, StateStopped)
		})
	}
}
