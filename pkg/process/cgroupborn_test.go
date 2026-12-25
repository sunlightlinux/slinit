package process

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func setBeforeFork(t *testing.T, fn func()) {
	beforeFork = fn
	t.Cleanup(func() { beforeFork = nil })
}

func writeText(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Error(err)
	}
}

// startBounded is StartProcess that fails the test, after release, when it
// does not return.
func startBounded(t *testing.T, p ExecParams, release func()) (int, <-chan ChildExit, error) {
	t.Helper()
	type result struct {
		pid int
		ch  <-chan ChildExit
		err error
	}
	done := make(chan result, 1)
	go func() {
		pid, ch, err := StartProcess(p)
		done <- result{pid, ch, err}
	}()
	select {
	case r := <-done:
		return r.pid, r.ch, r.err
	case <-time.After(10 * time.Second):
		release()
		t.Fatal("StartProcess is held by the frozen cgroup")
	}
	panic("not reached")
}

// The user of a delegated service owns its cgroup: he can remove .control
// or the delegate-subgroup, make it again as his own and freeze it, after
// any look slinit takes at it and before its fork. The child was born in
// it, never reached its exec, and held PID 1. It is held alone now.
func TestFrozenDelegatedCgroupHoldsOnlyTheChild(t *testing.T) {
	// One below, so that the delegation enables controllers in a cgroup
	// without processes.
	top := filepath.Join(liveCgroup(t), "svc")
	runner := buildRunner(t)
	for _, tc := range []struct {
		name string
		p    ExecParams
	}{
		{".control", ExecParams{ControlProcess: true}},
		{"payload", ExecParams{DelegateSubgroup: "payload"}},
		// An explicit cgroup inside one that belongs to somebody else.
		{"inner", ExecParams{CgroupPath: filepath.Join(top, "inner")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sub := filepath.Join(top, tc.name)
			freeze := filepath.Join(sub, "cgroup.freeze")
			thaw := func() { writeText(t, freeze, "0") }
			out := filepath.Join(t.TempDir(), "cgroup")
			p := tc.p
			p.RunnerPath = runner
			if p.CgroupPath == "" {
				p.CgroupPath, p.Delegate = top, true
			} else if err := os.Chmod(top, 0o777); err != nil {
				t.Fatal(err)
			}
			p.Command = []string{"/bin/sh", "-c", "exec cat /proc/self/cgroup > " + out}

			// Where it runs when nobody interferes: there from the start.
			_, ch, err := startBounded(t, p, func() {})
			if err != nil {
				t.Fatal(err)
			}
			if ex := <-ch; ex.ExecErr != nil || ex.Status.ExitStatus() != 0 {
				t.Fatalf("exit %+v", ex)
			}
			if b, _ := os.ReadFile(out); !strings.HasSuffix(strings.TrimSpace(string(b)), strings.TrimPrefix(sub, "/sys/fs/cgroup")) {
				t.Errorf("ran in %q, want %s", b, sub)
			}
			os.Remove(out)

			// He made the cgroup, so its cgroup.freeze is his.
			setBeforeFork(t, func() { writeText(t, freeze, "1") })
			pid, ch, err := startBounded(t, p, thaw)
			if err != nil {
				t.Fatal(err)
			}
			procs, _ := os.ReadFile(filepath.Join(sub, "cgroup.procs"))
			if want := []string{strconv.Itoa(pid)}; !slices.Equal(strings.Fields(string(procs)), want) {
				t.Errorf("in the cgroup: %q, want %q", procs, want)
			}
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			select {
			case ex := <-ch:
				if ex.Status.Signal() != syscall.SIGKILL {
					t.Errorf("exit %+v, want SIGKILL", ex)
				}
			case <-time.After(20 * time.Second):
				thaw()
				t.Fatal("SIGKILL did not end the frozen child")
			}
			if _, err := os.Stat(out); err == nil {
				t.Error("the command ran in a frozen cgroup")
			}
			thaw()
		})
	}
}

// A child that cannot be moved into its cgroup does not run outside it.
func TestChildNotMovedIntoItsCgroupIsKilled(t *testing.T) {
	// One below, so that the delegation enables controllers in a cgroup
	// without processes.
	top := filepath.Join(liveCgroup(t), "svc")
	ran := filepath.Join(t.TempDir(), "ran")
	var warned []string
	p := ExecParams{
		CgroupPath: top, Delegate: true, DelegateSubgroup: "payload", RunnerPath: buildRunner(t),
		Command: []string{"/bin/sh", "-c", ": > " + ran},
		Warn:    func(m string) { warned = append(warned, m) },
	}
	setBeforeFork(t, func() {
		if err := syscall.Rmdir(filepath.Join(top, "payload")); err != nil {
			t.Error(err)
		}
		writeText(t, filepath.Join(top, "cgroup.max.descendants"), "0")
	})
	_, ch, err := StartProcess(p)
	if err != nil {
		t.Fatal(err)
	}
	if ex := <-ch; ex.Status.Signal() != syscall.SIGKILL {
		t.Errorf("exit %+v, want SIGKILL", ex)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the command ran outside its cgroup")
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "could not be moved") {
		t.Errorf("warnings %q", warned)
	}
}

// Which cgroups a child may be born in.
func TestCgroupNotOurs(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	web := filepath.Join(root, "apps.slice", "web")
	inner := filepath.Join(web, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Dir(web), web, inner} {
		writeText(t, filepath.Join(d, "cgroup.freeze"), "0")
	}
	check := func(what, path string, want bool) {
		t.Helper()
		if got := cgroupNotOurs(ExecParams{CgroupPath: path}); got != want {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}
	check("all ours", inner, false)
	check("not made yet", filepath.Join(web, "new"), false)
	check("the root", root, false)

	// Others may write web's directory, as the user it is delegated to
	// may: web itself is still ours, what is in it is not.
	if err := os.Chmod(web, 0o777); err != nil {
		t.Fatal(err)
	}
	check("delegated", web, false)
	check("inside a delegated one", inner, true)
	check("new inside a delegated one", filepath.Join(web, "new"), true)
	if err := os.Chmod(web, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(filepath.Dir(web), "cgroup.freeze"), 0o666); err != nil {
		t.Fatal(err)
	}
	check("below one others can freeze", web, true)

	// By owner, not only by mode. Root's own are always trusted.
	if uid := uint32(os.Geteuid()); uid != 0 {
		old := pathSelf
		t.Cleanup(func() { pathSelf = old })
		pathSelf = func() uint32 { return uid + 1 }
		if err := os.Chmod(filepath.Join(filepath.Dir(web), "cgroup.freeze"), 0o644); err != nil {
			t.Fatal(err)
		}
		check("somebody else's", web, true)
	}

	for _, tc := range []struct {
		name string
		p    ExecParams
		want bool
	}{
		{"plain", ExecParams{CgroupPath: web}, false},
		{"delegated, no subgroup", ExecParams{CgroupPath: web, Delegate: true}, false},
		{"subgroup", ExecParams{CgroupPath: web, Delegate: true, DelegateSubgroup: "s"}, true},
		{"control process", ExecParams{CgroupPath: web, Delegate: true, ControlProcess: true}, true},
		{"cgroup namespace", ExecParams{CgroupPath: web, Delegate: true, DelegateSubgroup: "s", Cloneflags: syscall.CLONE_NEWCGROUP}, false},
	} {
		if got := bornOutside(tc.p); got != tc.want {
			t.Errorf("%s: born outside %v, want %v", tc.name, got, tc.want)
		}
	}
}

// What cannot be done from outside the cgroup is refused, not left out.
func TestStartInAForeignCgroupRefused(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	theirs := filepath.Join(root, "theirs")
	if err := os.Mkdir(theirs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(theirs, 0o777); err != nil {
		t.Fatal(err)
	}
	for want, p := range map[string]ExecParams{
		"no cgroup namespace":  {CgroupPath: filepath.Join(theirs, "x"), Cloneflags: syscall.CLONE_NEWCGROUP},
		"needs slinit-runner,": {CgroupPath: filepath.Join(theirs, "x"), DevicePolicy: "closed"},
	} {
		p.Command = []string{"/bin/true"}
		_, ch, err := StartProcess(p)
		if err == nil {
			<-ch
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v, want one with %q", err, want)
		}
	}
}

// Without clone3, as under Docker's seccomp filter, nothing can be born in a
// cgroup and the start failed. The child is moved while it waits at the gate;
// where the cgroup cannot be made it starts without, as with clone3.
func TestCgroupWithoutClone3(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	old := clone3Refused
	clone3Refused = func() bool { return true }
	defer func() { clone3Refused = old }()
	cg := filepath.Join(root, "apps.slice", "web")
	if err := os.MkdirAll(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	procs := filepath.Join(cg, "cgroup.procs")
	writeText(t, procs, "")
	seen := filepath.Join(t.TempDir(), "seen")
	pid, ch, err := StartProcess(ExecParams{CgroupPath: cg, RunnerPath: buildRunner(t),
		Command: []string{"/bin/sh", "-c", "cat " + procs + " > " + seen}})
	if err != nil {
		t.Fatal(err)
	}
	if ex := <-ch; ex.ExecErr != nil || ex.Status.ExitStatus() != 0 {
		t.Fatalf("exit %+v", ex)
	}
	if b, _ := os.ReadFile(seen); strings.TrimSpace(string(b)) != strconv.Itoa(pid) {
		t.Errorf("in the cgroup when the command ran: %q, want %d", b, pid)
	}

	// A file where the cgroup would be made: it cannot be.
	writeText(t, filepath.Join(root, "file"), "")
	_, ch, err = StartProcess(ExecParams{CgroupPath: filepath.Join(root, "file", "web"), RunnerPath: buildRunner(t),
		Warn: func(string) {}, Command: []string{"/bin/true"}})
	if err != nil {
		t.Fatal(err)
	}
	if ex := <-ch; ex.ExecErr != nil || ex.Status.ExitStatus() != 0 {
		t.Errorf("no cgroup: exit %+v, want a start without it", ex)
	}
}

// Under a cgroup-pids-max that leaves the runner's threads no room, a start
// without clone3 failed now and then ("failed to create new OS thread"). The
// runner then enters the cgroup itself, right before its exec, or not at all.
func TestCgroupWithoutClone3NoRoom(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	old := clone3Refused
	clone3Refused = func() bool { return true }
	defer func() { clone3Refused = old }()
	cg := filepath.Join(root, "apps.slice", "web")
	if err := os.MkdirAll(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	procs := filepath.Join(cg, "cgroup.procs")
	writeText(t, procs, "")
	writeText(t, filepath.Join(cg, "pids.max"), "4\n")
	runner := buildRunner(t)
	seen := filepath.Join(t.TempDir(), "seen")
	start := func(p ExecParams) int {
		t.Helper()
		p.CgroupPath, p.RunnerPath = cg, runner
		p.Command = []string{"/bin/sh", "-c", "cat " + procs + " > " + seen + "; env >> " + seen + "; ls -l /proc/self/fd >> " + seen}
		_, ch, err := StartProcess(p)
		if err != nil {
			t.Fatal(err)
		}
		ex := <-ch
		if ex.ExecErr != nil {
			t.Fatal(ex.ExecErr)
		}
		return ex.Status.ExitStatus()
	}
	nice := 1
	for name, p := range map[string]ExecParams{
		"alone":     {},
		"with nice": {Nice: &nice},
		"rlimit":    {Rlimits: []Rlimit{{Resource: syscall.RLIMIT_STACK, Soft: 8 << 20, Hard: 8 << 20}}},
	} {
		writeText(t, procs, "")
		if st := start(p); st != 0 {
			t.Errorf("%s: exit %d", name, st)
		}
		b, _ := os.ReadFile(seen)
		// "0" is the writer itself; slinit writes a pid.
		if !strings.HasPrefix(string(b), "0") {
			t.Errorf("%s: cgroup.procs %.20q when the command ran, want 0", name, b)
		}
		if strings.Contains(string(b), CgroupProcsEnv) || strings.Contains(string(b), "cgroup.procs") {
			t.Errorf("%s: the service sees the descriptor:\n%s", name, b)
		}
	}

	// Refused by the cgroup, the command does not run outside it.
	if err := os.Remove(procs); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/full", procs); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(seen); err != nil {
		t.Fatal(err)
	}
	if st := start(ExecParams{}); st != 2 {
		t.Errorf("refused: exit %d, want 2", st)
	}
	if _, err := os.Stat(seen); err == nil {
		t.Error("refused: the command ran")
	}
}

// A cgroup namespace's root is the cgroup the process is born in, so without
// clone3 there can be none; "function not implemented" did not say so.
func TestCgroupNamespaceWithoutClone3(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	old := clone3Refused
	clone3Refused = func() bool { return true }
	defer func() { clone3Refused = old }()
	_, ch, err := StartProcess(ExecParams{CgroupPath: filepath.Join(root, "apps.slice", "web"),
		Cloneflags: syscall.CLONE_NEWCGROUP, Command: []string{"/bin/true"}})
	if err == nil {
		<-ch
	}
	if err == nil || !strings.Contains(err.Error(), "namespace-cgroup") || !strings.Contains(err.Error(), "clone3(2) is refused") {
		t.Errorf("error %v, want the reason", err)
	}
}
