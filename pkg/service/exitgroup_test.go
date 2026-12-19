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
			set.queueMu.Lock()
			svc.Record().SetCgroupPath(cg)
			set.queueMu.Unlock()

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
