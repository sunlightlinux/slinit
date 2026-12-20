package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/nstest"
)

// deadMount mounts a FUSE file system nobody serves, in the test's own
// namespaces: a look at it does not return, as with a server that is gone.
// The test goes on only in the re-run inside them.
func deadMount(t *testing.T) (dir string, inside bool) {
	t.Helper()
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return "", false
	}
	if !nstest.Inside() {
		t.Skip("mounts only in a user namespace of its own")
	}
	dir = filepath.Join(t.TempDir(), "dead")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dev, err := unix.Open("/dev/fuse", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("no FUSE here: %v", err)
	}
	if err := unix.Mount("gone", dir, "fuse", 0, fmt.Sprintf("fd=%d,rootmode=40000,user_id=0,group_id=0", dev)); err != nil {
		t.Skipf("cannot mount FUSE here: %v", err)
	}
	t.Cleanup(func() {
		unix.Close(dev) // ends the connection, and whatever waits on it
		if t.Failed() {
			// But not while a child has a copy: one that hangs between
			// fork and exec, in a launch that should not have come.
			lists, _ := filepath.Glob("/proc/self/task/*/children")
			for _, l := range lists {
				b, _ := os.ReadFile(l)
				for _, f := range strings.Fields(string(b)) {
					if pid, err := strconv.Atoi(f); err == nil && pid > 1 {
						unix.Kill(pid, unix.SIGKILL)
					}
				}
			}
		}
		unix.Unmount(dir, unix.MNT_DETACH)
	})
	return dir, true
}

// othersGoOn fails the test unless another service of set starts and
// stops while s is busy.
func othersGoOn(t *testing.T, set *ServiceSet, other Service) {
	t.Helper()
	free := make(chan struct{})
	go func() {
		set.StartService(other)
		set.StopService(other)
		close(free)
	}()
	select {
	case <-free:
	case <-time.After(15 * time.Second):
		t.Fatal("nothing else starts or stops meanwhile")
	}
}

// A path on a file system that does not answer holds up the start that looks
// at it, and nobody else; a stop ends the wait. Such a path may lie behind a
// symbolic link.
func TestStartWithAPathThatDoesNotAnswer(t *testing.T) {
	dead, inside := deadMount(t)
	if !inside {
		return
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dead, link); err != nil {
		t.Fatal(err)
	}
	cond := func(k PredicateKind, param string) func(Service) {
		return func(s Service) { addPredicate(s, Predicate{Kind: k, Param: param}) }
	}
	for name, set1 := range map[string]func(Service){
		"path-exists":       cond(PredPathExists, dead+"/x"),
		"behind a link":     cond(PredPathExists, link+"/x"),
		"path-exists-glob":  cond(PredPathExistsGlob, filepath.Dir(dead)+"/*/x"),
		"path-is-directory": cond(PredPathIsDirectory, dead),
		"mount point in it": cond(PredPathIsMountPoint, dead+"/x"),
		"file-not-empty":    cond(PredFileNotEmpty, dead+"/x"),
		"directory":         cond(PredDirectoryNotEmpty, dead),
		"symbolic link":     cond(PredPathIsSymbolicLink, dead+"/x"),
		"read-write":        cond(PredPathIsReadWrite, dead),
		"executable":        cond(PredFileIsExecutable, dead+"/x"),
		"socket":            cond(PredPathIsSocket, dead+"/x"),
		"file-value":        cond(PredFileValue, dead+"/x:1"),
		"needs-update":      cond(PredNeedsUpdate, dead),
		"and a command": func(s Service) {
			addPredicate(s, Predicate{Kind: PredExecCondition, Param: "true"})
			addPredicate(s, Predicate{Kind: PredPathExists, Param: dead + "/x"})
		},
		"a command in it": func(s Service) {
			addPredicate(s, Predicate{Kind: PredExecCondition, Param: "true"})
			s.(interface{ SetWorkingDir(string) }).SetWorkingDir(dead)
		},
		"a command with its env-file": func(s Service) {
			addPredicate(s, Predicate{Kind: PredExecCondition, Param: "true"})
			s.(interface{ SetEnvFile(...string) }).SetEnvFile(dead + "/env")
		},
		"required-files": func(s Service) { s.Record().SetRequiredPaths([]string{dead + "/x"}, nil) },
		"required-dirs":  func(s Service) { s.Record().SetRequiredPaths(nil, []string{dead}) },
		"working-dir":    func(s Service) { s.(interface{ SetWorkingDir(string) }).SetWorkingDir(dead) },
		"env-file":       func(s Service) { s.(interface{ SetEnvFile(...string) }).SetEnvFile("-" + dead + "/env") },
		"logfile": func(s Service) {
			s.(interface{ SetLogType(LogType) }).SetLogType(LogToFile)
			s.(interface {
				SetLogFileDetails(string, int, int, int)
			}).SetLogFileDetails(dead+"/log", 0o600, 0, 0)
		},
	} {
		for _, typ := range []string{"process", "scripted", "bgprocess", "internal", "triggered"} {
			if (typ == "internal" || typ == "triggered") &&
				(strings.HasPrefix(name, "required") || strings.HasPrefix(name, "a command") || name == "working-dir" || name == "env-file" || name == "logfile") {
				continue
			}
			if !t.Run(name+"/"+typ, func(t *testing.T) {
				ran := filepath.Join(t.TempDir(), "ran")
				set, _ := newTestSet()
				s := nameServices(t, set, ran)[typ]
				set1(s)
				other := NewInternalService(set, "other")
				set.AddService(other)
				go set.StartService(s)
				looking := func() bool {
					t.Helper()
					h := make(chan string, 1)
					go set.WithGraphLock(func() { h <- s.(interface{ RunningStateHook() string }).RunningStateHook() })
					select {
					case h := <-h:
						return h == hookPaths.String() || name == "and a command" && h == hookExecCondition.String()
					case <-time.After(15 * time.Second):
						t.Fatal("the start looks at the path with the lock held")
						return false
					}
				}
				waitUntil(t, "the look at the path", looking)
				othersGoOn(t, set, other)
				if !looking() || s.State() != StateStarting {
					t.Errorf("%v, looking %v, want STARTING and looking", s.State(), looking())
				}
				set.StopService(s)
				waitUntil(t, "the stop", func() bool { return s.State() == StateStopped })
				if _, err := os.Stat(ran); err == nil {
					t.Error("something was launched")
				}
			}) {
				return // the others would take as long
			}
		}
	}
}

// What gets no answer in time holds neither way: a condition skips the start,
// negated or not, and an assertion fails it. So does a path the launch needs.
// A second start ends the same way.
func TestNoAnswerInTime(t *testing.T) {
	dead, inside := deadMount(t)
	if !inside {
		return
	}
	swapVar(t, &pathCheckTimeout, 100*time.Millisecond)
	path := dead + "/x"
	for name, c := range map[string]struct {
		set1          func(*ProcessService)
		skipped, fail bool
	}{
		"condition": {func(s *ProcessService) { addPredicate(s, Predicate{Kind: PredPathExists, Param: path}) }, true, false},
		"negated": {func(s *ProcessService) {
			addPredicate(s, Predicate{Kind: PredPathExists, Param: path, Negate: true})
		}, true, false},
		"assertion": {func(s *ProcessService) {
			addPredicate(s, Predicate{Kind: PredPathExists, Param: path, IsAssert: true})
		}, false, true},
		"a trigger that holds": {func(s *ProcessService) {
			addPredicate(s, Predicate{Kind: PredPathExists, Param: path, Trigger: true})
			addPredicate(s, Predicate{Kind: PredPathExists, Param: "/", Trigger: true})
		}, false, false},
		"required":    {func(s *ProcessService) { s.SetRequiredPaths([]string{path}, nil) }, false, true},
		"working-dir": {func(s *ProcessService) { s.SetWorkingDir(dead) }, false, true},
		"working-dir and a false condition": {func(s *ProcessService) {
			s.SetWorkingDir(dead)
			addPredicate(s, Predicate{Kind: PredPathExists, Param: "/", Negate: true})
		}, true, false},
		"wants-mounts-for": {func(s *ProcessService) { s.SetWantsMountsFor([]string{path}) }, false, false},
	} {
		if !t.Run(name, func(t *testing.T) {
			if name == "wants-mounts-for" {
				swapVar(t, &wantsMountsCheck, func(p string) (bool, string) { return pathIsMountPoint(p) })
			}
			set, _ := newTestSet()
			s := NewProcessService(set, "p")
			s.SetCommand([]string{"/bin/sh", "-c", "exec sleep 60"})
			c.set1(s)
			set.AddService(s)
			for range 2 {
				started := make(chan struct{})
				go func() { set.StartService(s); close(started) }()
				select {
				case <-started:
				case <-time.After(15 * time.Second):
					t.Fatal("the start looks at the path with the lock held")
				}
				want := StateStarted
				if c.fail {
					want = StateStopped
				}
				waitUntil(t, "the start", func() bool { return s.State() == want && (!c.fail || s.DidStartFail()) })
				if s.WasStartSkipped() != c.skipped || (s.PID() > 0) != (!c.skipped && !c.fail) {
					t.Errorf("skipped %v, pid %d", s.WasStartSkipped(), s.PID())
				}
				if why := s.StartSkipReason(); c.skipped && !strings.HasSuffix(name, "condition") && !strings.Contains(why, "no answer") {
					t.Errorf("skipped with %q", why)
				}
				set.StopService(s)
				waitUntil(t, "the stop", func() bool { return s.State() == StateStopped })
			}
		}) {
			return // a call that hangs may hold up the others
		}
	}
}

func TestMayNotAnswerAt(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	swapVar(t, &mountTablePath, filepath.Join(dir, "mountinfo"))
	table := "21 1 8:1 / / rw - ext4 /dev/sda1 rw\n" +
		"22 21 0:40 / " + dir + "/nfs rw - nfs4 srv:/x rw\n" +
		"23 22 8:2 / " + dir + "/nfs/disk rw - ext4 /dev/sdb1 rw\n" +
		"24 21 0:41 / " + dir + "/auto rw - autofs slinit-mount rw\n" +
		"25 21 8:3 / " + dir + "/disk rw - ext4 /dev/sdc1 rw\n"
	if err := os.WriteFile(mountTablePath, []byte(table), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir+"/disk", 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"abs": dir + "/nfs", "rel": "disk/../nfs/a", "two": "abs", "loop": "loop", "fine": "disk",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	mt := readMountTable()
	for path, want := range map[string]bool{
		"nfs": true, "nfs/a": true, "nfs/disk/a": true, // through the server's
		"auto/x": true, "disk/a": false, "nfsx": false, "gone/nfs": false, "disk/../nfs": true,
		"abs/x": true, "rel": true, "two/x": true, "loop/x": false, "fine/x": false, "": false,
	} {
		if got := mt.mayNotAnswerAt(dir + "/" + path); got != want {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
	if mt.mayNotAnswerAt("nfs") {
		t.Error("a relative path")
	}
}

// Calls that nothing can end are not made twice at a time: a service started
// again and again would take one more thread each time. Who asks while one is
// under way gets the answer of the next, not one that may be older.
func TestPathCallsAreShared(t *testing.T) {
	over := make(chan struct{})
	var calls atomic.Int32
	look := func() any { n := calls.Add(1); <-over; return n }
	ctx, cancel := context.WithCancel(context.Background())
	first := startPathCall("shared", look)
	cancel()
	if v := first.wait(ctx); v != nil {
		t.Errorf("an answer before there was one: %v", v)
	}
	second, third := startPathCall("shared", look), startPathCall("shared", look)
	waitUntil(t, "the first call", func() bool { return calls.Load() > 0 })
	if second != third || calls.Load() != 1 {
		t.Errorf("%d calls at a time", calls.Load())
	}
	close(over)
	if v := second.wait(context.Background()); v != int32(2) {
		t.Errorf("answer of call %v, want 2", v)
	}
	// The time is over, but the answer is there.
	for range 100 {
		if v := first.wait(ctx); v != int32(1) {
			t.Fatalf("an answer that came is lost: %v", v)
		}
	}
	// None is under way: the next one looks anew.
	if v := startPathCall("shared", look).wait(context.Background()); v != int32(3) {
		t.Errorf("answer of call %v, want 3", v)
	}
}

// callItNFS has the mount table say that dir is on NFS. It answers at once.
func callItNFS(t *testing.T, dir string) {
	t.Helper()
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	on := readMountTable().on(dir).id
	table := filepath.Join(t.TempDir(), "mountinfo")
	if err := os.WriteFile(table, fmt.Appendf(b, "99999 %s 0:99 / %s rw - nfs4 srv:/x rw\n", on, dir), 0o644); err != nil {
		t.Fatal(err)
	}
	swapVar(t, &mountTablePath, table)
	if !readMountTable().mayNotAnswerAt(dir) {
		t.Fatal("the table does not say so")
	}
}

// A path that uses up the time does not cost the others their answers.
func TestAnswerBesideOneThatDoesNotCome(t *testing.T) {
	dead, inside := deadMount(t)
	if !inside {
		return
	}
	live := t.TempDir()
	callItNFS(t, live)
	swapVar(t, &pathCheckTimeout, 50*time.Millisecond)
	for range 20 {
		set, _ := newTestSet()
		s := NewInternalService(set, "s")
		set.AddService(s)
		addPredicate(s, Predicate{Kind: PredPathExists, Param: dead + "/x", Trigger: true})
		addPredicate(s, Predicate{Kind: PredPathExists, Param: live, Trigger: true})
		set.StartService(s)
		waitUntil(t, "the start", func() bool { return s.State() == StateStarted })
		if s.WasStartSkipped() {
			t.Fatalf("skipped, though a condition holds: %s", s.StartSkipReason())
		}
		set.StopService(s)
	}
}

// What an exec-condition makes, the conditions after it and the required
// paths find; a condition before it does not.
func TestExecConditionMakesThePath(t *testing.T) {
	for _, typ := range []string{"process", "scripted", "bgprocess"} {
		for what, skipped := range map[string]bool{
			"required-dirs": false, "condition after it": false, "condition before it": true,
		} {
			t.Run(typ+"/"+what, func(t *testing.T) {
				nfs := t.TempDir()
				callItNFS(t, nfs)
				set, _ := newTestSet()
				s := nameServices(t, set, filepath.Join(t.TempDir(), "ran"))[typ]
				made := nfs + "/made"
				isDir := Predicate{Kind: PredPathIsDirectory, Param: made}
				if what == "condition before it" {
					addPredicate(s, isDir)
				}
				addPredicate(s, Predicate{Kind: PredExecCondition, Param: "mkdir -p " + made})
				switch what {
				case "condition after it":
					addPredicate(s, isDir)
				case "required-dirs":
					s.Record().SetRequiredPaths(nil, []string{made})
				}
				set.StartService(s)
				waitUntil(t, "the start", func() bool { return s.State() == StateStarted || s.Record().DidStartFail() })
				if s.State() != StateStarted || s.Record().WasStartSkipped() != skipped {
					t.Errorf("%v, skipped %v (%s), want %v", s.State(), s.Record().WasStartSkipped(),
						s.Record().StartSkipReason(), skipped)
				}
				set.StopService(s)
				waitUntil(t, "the stop", func() bool { return s.State() == StateStopped })
			})
		}
	}
}

// A start waits for no path it does not need: one its condition skips, or
// required paths on a service that has none.
func TestNoWaitForPathsNotNeeded(t *testing.T) {
	dead, inside := deadMount(t)
	if !inside {
		return
	}
	for _, typ := range []string{"internal", "triggered", "scripted"} {
		set, _ := newTestSet()
		s := nameServices(t, set, filepath.Join(t.TempDir(), "ran"))[typ]
		s.Record().SetRequiredPaths([]string{dead + "/x"}, []string{dead})
		if typ == "scripted" {
			s.(*ScriptedService).SetLogType(LogToFile)
			s.(*ScriptedService).SetLogFileDetails(dead+"/log", 0o600, 0, 0)
			addPredicate(s, Predicate{Kind: PredExecCondition, Param: "false"})
		}
		set.StartService(s)
		waitUntil(t, typ+": the start", func() bool { return s.State() == StateStarted })
		set.StopService(s)
	}
}
