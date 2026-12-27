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
		"encrypted":         cond(PredPathIsEncrypted, dead+"/x"),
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
	first := startPathCall("shared", "1", look)
	cancel()
	if v := first.wait(ctx); v != nil {
		t.Errorf("an answer before there was one: %v", v)
	}
	second, third := startPathCall("shared", "1", look), startPathCall("shared", "1", look)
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
	if v := startPathCall("shared", "1", look).wait(context.Background()); v != int32(3) {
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

// A mount that has taken the place of one that does not answer is looked at,
// though the looks at the old one never end. Those stay one for each check.
func TestNewMountInPlaceOfADeadOne(t *testing.T) {
	dead, inside := deadMount(t)
	if !inside {
		return
	}
	swapVar(t, &pathCheckTimeout, 200*time.Millisecond)
	swapVar(t, &wantsMountsCheck, func(p string) (bool, string) { return pathIsMountPoint(p) })
	set, tl := newTestSet()
	logger := &warnLogger{testLogger: tl}
	set.logger = logger
	services := map[string]*ScriptedService{}
	for name, set1 := range map[string]func(*ScriptedService){
		"condition": func(s *ScriptedService) { addPredicate(s, Predicate{Kind: PredPathExists, Param: dead + "/x"}) },
		"glob": func(s *ScriptedService) {
			addPredicate(s, Predicate{Kind: PredPathExistsGlob, Param: filepath.Dir(dead) + "/*/x"})
		},
		"after a command": func(s *ScriptedService) {
			addPredicate(s, Predicate{Kind: PredExecCondition, Param: "true"})
			addPredicate(s, Predicate{Kind: PredPathIsDirectory, Param: dead})
		},
		"a command in it": func(s *ScriptedService) {
			addPredicate(s, Predicate{Kind: PredExecCondition, Param: "true"})
			s.SetWorkingDir(dead)
		},
		"required":    func(s *ScriptedService) { s.SetRequiredPaths([]string{dead + "/x"}, []string{dead}) },
		"working-dir": func(s *ScriptedService) { s.SetWorkingDir(dead) },
		"wants":       func(s *ScriptedService) { s.SetWantsMountsFor([]string{dead}) },
	} {
		s := NewScriptedService(set, name)
		s.SetStartCommand([]string{"/bin/true"})
		set1(s)
		set.AddService(s)
		services[name] = s
	}
	// run starts each once and tells which went ahead.
	run := func() map[string]bool {
		for _, s := range services {
			set.StartService(s)
		}
		went := map[string]bool{}
		for name, s := range services {
			waitUntil(t, name+": the start", func() (over bool) {
				set.WithGraphLock(func() {
					over = s.State() == StateStarted || s.State() == StateStopped && s.DidStartFail()
					went[name] = s.State() == StateStarted && !s.WasStartSkipped()
				})
				return over
			})
			set.StopService(s)
			waitUntil(t, name+": the stop", func() bool { return s.State() == StateStopped })
		}
		return went
	}
	calls := func() int { pathCalls.Lock(); defer pathCalls.Unlock(); return len(pathCalls.m) }
	run()
	before := calls()
	for name, went := range run() {
		if went != (name == "wants") {
			t.Errorf("%s: went ahead %v on the dead mount", name, went)
		}
	}
	if n := calls(); before == 0 || n != before {
		t.Errorf("%d calls wait after a second round, %d after the first", n, before)
	}

	if err := unix.Unmount(dead, unix.MNT_DETACH); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("live", dead, "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dead+"/x", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(mountTablePath)
	if err != nil {
		t.Fatal(err)
	}
	swapVar(t, &mountTablePath, filepath.Join(t.TempDir(), "mountinfo"))
	table := strings.Replace(string(b), " - tmpfs live ", " - nfs4 live ", 1)
	if err := os.WriteFile(mountTablePath, []byte(table), 0o644); err != nil {
		t.Fatal(err)
	}
	if !readMountTable().mayNotAnswerAt(dead) {
		t.Fatal("the table does not call the new mount NFS")
	}
	logger.mu.Lock()
	logger.warns = nil
	logger.mu.Unlock()
	for name, went := range run() {
		if !went {
			t.Errorf("%s: no answer from the new mount", name)
		}
	}
	logger.mu.Lock()
	defer logger.mu.Unlock()
	if len(logger.warns) != 0 {
		t.Errorf("the new mount: %q", logger.warns)
	}
}

// A dead mount whose place another dead one takes, again and again, costs no
// more than pathCallsMax threads; nor does a pattern over a dead mount and one
// that comes and goes.
func TestCallsUnderWayAreBounded(t *testing.T) {
	dead, inside := deadMount(t)
	if !inside {
		return
	}
	swapVar(t, &pathCheckTimeout, 5*time.Millisecond)
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	id := readMountTable().on(dead).id
	swapVar(t, &mountTablePath, filepath.Join(t.TempDir(), "mountinfo"))
	for _, p := range []Predicate{
		{Kind: PredPathExists, Param: dead + "/x"},
		{Kind: PredPathExistsGlob, Param: filepath.Dir(dead) + "/*/x"},
	} {
		set, _ := newTestSet()
		s := NewInternalService(set, "s")
		set.AddService(s)
		addPredicate(s, p)
		for round := range 20 {
			// The table gives the dead mount another id each time.
			table := strings.Replace("\n"+string(b), "\n"+id+" ", fmt.Sprintf("\n%d ", 900000+round), 1)
			if err := os.WriteFile(mountTablePath, []byte(table[1:]), 0o644); err != nil {
				t.Fatal(err)
			}
			set.StartService(s)
			waitUntil(t, "the start", func() bool { return s.State() == StateStarted })
			set.StopService(s)
		}
		n := 0
		pathCalls.Lock()
		for _, c := range pathCalls.m {
			if c.check == p.String() {
				n++
			}
		}
		pathCalls.Unlock()
		if n != 4 {
			t.Errorf("%s: %d calls under way after 20 starts, want 4", p.String(), n)
		}
	}
}

// With no call to spare, who asks about a further mount gets the answer after
// the newest call, and is then the one that mount's askers wait for.
func TestPathCallsOnOtherMounts(t *testing.T) {
	over := map[string]chan struct{}{}
	look := func(on string) func() any {
		over[on] = make(chan struct{})
		ch := over[on]
		return func() any { <-ch; return on }
	}
	calls := map[string]*pathCall{}
	for _, on := range []string{"1", "2", "3", "4", "5"} {
		calls[on] = startPathCall("other mounts", on, look(on))
	}
	if c := startPathCall("another check", "5", func() any { return "free" }); c.wait(context.Background()) != "free" {
		t.Error("the calls of one check hold up another's")
	}
	second := startPathCall("other mounts", "2", func() any { return "after 2" })
	if second == calls["5"] {
		t.Error("an asker of mount 2 waits behind the newest call")
	}
	if startPathCall("other mounts", "6", nil) != calls["5"] {
		t.Error("two calls wait behind the newest")
	}
	close(over["4"])
	if v := calls["4"].wait(context.Background()); v != "4" {
		t.Errorf("the newest: %v", v)
	}
	// With one to spare again, the call under way is mount 6's, whose asker
	// was the last: no other is made for it.
	close(over["1"])
	if v := calls["1"].wait(context.Background()); v != "1" {
		t.Errorf("mount 1's: %v", v)
	}
	after := startPathCall("other mounts", "6", func() any { return "after 6" })
	if after == calls["5"] {
		t.Error("an asker of mount 6 gets an answer that may be older than the question")
	}
	pathCalls.Lock()
	waits := false
	for _, c := range pathCalls.m {
		waits = waits || c.next == after
	}
	pathCalls.Unlock()
	if !waits {
		t.Error("a second call on mount 6")
	}
	close(over["5"])
	if v := calls["5"].wait(context.Background()); v != "5" {
		t.Errorf("after the newest: %v", v)
	}
	if v := after.wait(context.Background()); v != "after 6" {
		t.Errorf("after that: %v", v)
	}
	for _, on := range []string{"2", "3"} {
		close(over[on])
		calls[on].wait(context.Background())
	}
	if v := second.wait(context.Background()); v != "after 2" {
		t.Errorf("after mount 2's: %v", v)
	}
}

// The key of a call names each mount the look may wait for: the first on the
// way, behind a link too, and one mounted below it. Other mounts do not change
// it.
func TestSlowMountsInTheKey(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+"/nfs", dir+"/link"); err != nil {
		t.Fatal(err)
	}
	swapVar(t, &mountTablePath, filepath.Join(dir, "mountinfo"))
	keys := func(outer, inner, other string) (k [6]string) {
		table := "21 1 8:1 / / rw - ext4 /dev/sda1 rw\n" +
			outer + " 21 0:40 / " + dir + "/nfs rw - nfs4 srv:/x rw\n" +
			inner + " " + outer + " 0:41 / " + dir + "/nfs/in rw - nfs4 srv:/y rw\n" +
			other + " 21 0:42 / /elsewhere rw - fuse x rw\n"
		if err := os.WriteFile(mountTablePath, []byte(table), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := readMountTable()
		return [6]string{mt.slowMounts(dir + "/nfs/a"), mt.slowMounts(dir + "/nfs/in/a"),
			mt.slowMounts(dir + "/link/in/a"), mt.slowMounts(dir, dir+"/nfs/in/a"),
			mt.slowMountsOf(dir + "/*/in/a"), mt.slowMountsOf(dir + "/link/i?/a")}
	}
	was := keys("22", "23", "24")
	if now := keys("22", "23", "34"); now != was {
		t.Errorf("another mount: %q, was %q", now, was)
	}
	for what, c := range map[string]struct {
		now  [6]string
		same string // by index: 1 where the key stays
	}{
		"outer": {keys("32", "23", "24"), "000000"},
		"inner": {keys("22", "33", "24"), "100000"},
	} {
		for i := range c.now {
			if same := c.now[i] == was[i]; same != (c.same[i] == '1') || c.now[i] == "" {
				t.Errorf("a new %s mount, key %d: %q, was %q", what, i, c.now[i], was[i])
			}
		}
	}
}
