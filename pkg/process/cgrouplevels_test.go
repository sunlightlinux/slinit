package process

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Which levels above a service's cgroup are told to hand controllers
// down: never one that holds a service's processes, or may.
func TestCgroupLevelsAbove(t *testing.T) {
	const root = "/sys/fs/cgroup"
	held := func(dirs ...string) func(string) string {
		return func(d string) string {
			if slices.Contains(dirs, strings.TrimPrefix(d, root+"/")) {
				return "service 'x'"
			}
			return ""
		}
	}
	for name, c := range map[string]struct {
		l    CgroupLevels
		cg   string
		want []string
	}{
		"nested slice":               {CgroupLevels{Top: root}, "a.slice/a-b.slice/svc", []string{"", "a.slice", "a.slice/a-b.slice"}},
		"below another service":      {CgroupLevels{Top: root, Held: held("a.slice/A")}, "a.slice/A/svc", nil},
		"two below another service":  {CgroupLevels{Top: root, Held: held("X/A")}, "X/A/mid/svc", []string{"X/A/mid"}},
		"maybe a service's":          {CgroupLevels{Top: root}, "a.slice/A/svc", []string{"a.slice/A"}},
		"shared, nothing in it":      {CgroupLevels{Top: root, Shared: root + "/X"}, "X/svc", []string{"X"}},
		"shared slice as parent":     {CgroupLevels{Top: root, Shared: root + "/s.slice"}, "s.slice/svc", []string{"s.slice"}},
		"shared slice further up":    {CgroupLevels{Top: root, Shared: root + "/s.slice"}, "s.slice/s-b.slice/svc", []string{"s.slice/s-b.slice"}},
		"the shared cgroup a slice":  {CgroupLevels{Top: root, Held: held("s.slice")}, "s.slice/s-b.slice/svc", []string{"s.slice/s-b.slice"}},
		"slice setting, plain names": {CgroupLevels{Top: root, InSlice: true}, "apps/web/svc", []string{"", "apps", "apps/web"}},
		"not PID 1":                  {CgroupLevels{}, "a.slice/a-b.slice/svc", []string{"a.slice/a-b.slice"}},
		"user instance":              {CgroupLevels{Top: root + "/user.slice/u", InSlice: true}, "user.slice/u/app.slice/svc", []string{"user.slice/u", "user.slice/u/app.slice"}},
		"outside a user instance's":  {CgroupLevels{Top: root + "/user.slice/u"}, "user.slice/u2.slice/svc", []string{"user.slice/u2.slice"}},
		"directly under the root":    {CgroupLevels{Top: root}, "svc", []string{""}},
		"the root itself":            {CgroupLevels{Top: root}, "", nil},
	} {
		var want []string
		for _, w := range c.want {
			want = append(want, filepath.Join(root, w))
		}
		if got := c.l.above(filepath.Join(root, c.cg)); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

// delegate = yes in a nested slice: the parent has no controllers until
// they are enabled above it.
func TestCgroupLevelsOffered(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cg := filepath.Join(root, "a.slice", "a-b.slice", "svc")
	if err := os.MkdirAll(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	for d, c := range map[string]string{root: "memory pids", filepath.Dir(cg): "pids"} {
		if err := os.WriteFile(filepath.Join(d, "cgroup.controllers"), []byte(c+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := (CgroupLevels{Top: root}).offered(cg); !slices.Equal(got, []string{"memory", "pids"}) {
		t.Errorf("PID 1 offers %v, want what the root has", got)
	}
	if got := (CgroupLevels{}).offered(cg); !slices.Equal(got, []string{"pids"}) {
		t.Errorf("not PID 1: %v, want what the parent has", got)
	}
}

// On a v1 or hybrid hierarchy there is no cgroup.subtree_control, and
// none is made.
func TestSubtreeControlNotCreated(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	_ = applyCgroupSettings(filepath.Join(root, "a.slice", "svc"), []CgroupSetting{{File: "memory.max", Value: "1"}}, CgroupLevels{Top: root})
	for _, d := range []string{root, filepath.Join(root, "a.slice")} {
		if _, err := os.Lstat(filepath.Join(d, "cgroup.subtree_control")); err == nil {
			t.Errorf("%s/cgroup.subtree_control was created", d)
		}
	}
}

// Controllers are taken out only where they keep a process out, and only
// when nothing runs below.
func TestReleaseControllers(t *testing.T) {
	for _, c := range []struct {
		events, ctrls string
		released      bool
	}{
		{"populated 0\nfrozen 0\n", "cpu memory\n", true},
		{"populated 1\nfrozen 0\n", "cpu memory\n", false},
		{"populated 0\nfrozen 0\n", "cpu pids\n", false},
		{"", "memory\n", false},
	} {
		root := t.TempDir()
		withCgroupRoot(t, root)
		for _, d := range []string{root, filepath.Join(root, "A")} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
			for f, v := range map[string]string{"cgroup.events": c.events, "cgroup.subtree_control": c.ctrls} {
				if err := os.WriteFile(filepath.Join(d, f), []byte(v), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		var warned []string
		if err := releaseControllers(filepath.Join(root, "A"), func(m string) { warned = append(warned, m) }); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
		if want := filepath.Join(root, "A") + " (cpu memory)"; c.released != (len(warned) == 1 && strings.Contains(warned[0], want)) {
			t.Errorf("%+v: warned %q", c, warned)
		}
		b, _ := os.ReadFile(filepath.Join(root, "A", "cgroup.subtree_control"))
		if got := strings.HasPrefix(string(b), "-"); got != c.released {
			t.Errorf("%+v: subtree_control is %q", c, b)
		}
		if err := releaseControllers(root, nil); err != nil {
			t.Error(err)
		}
		if b, _ := os.ReadFile(filepath.Join(root, "cgroup.subtree_control")); string(b) != c.ctrls {
			t.Errorf("the root's controllers were taken out: %q", b)
		}
	}
}

func heldBy(cg string) func(string) string {
	return func(d string) string {
		if d == cg {
			return "service 'upper'"
		}
		return ""
	}
}

// A limit that cannot be written below another service's cgroup says
// whose; one that fails for another reason does not blame anybody.
func TestCgroupLevelsWhyNot(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	a := filepath.Join(root, "X", "A")
	l := CgroupLevels{Top: root, Held: heldBy(a)}
	cg := filepath.Join(a, "mid", "svc")
	// A directory in the setting's place: the write fails for root too.
	if err := os.MkdirAll(filepath.Join(cg, "memory.max"), 0o755); err != nil {
		t.Fatal(err)
	}
	limit := []CgroupSetting{{File: "memory.max", Value: "1"}}
	want := " (" + a + " itself is the cgroup of service 'upper', so it cannot give the memory controller to a cgroup below it)"
	if err := applyCgroupSettings(cg, limit, l); err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Errorf("below a held cgroup: %v, want ...%s", err, want)
	}
	if err := os.WriteFile(filepath.Join(cg, "cgroup.controllers"), []byte("memory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := applyCgroupSettings(cg, limit, l); err == nil || strings.Contains(err.Error(), "upper") {
		t.Errorf("with the controller there: %v", err)
	}
	if got := l.whyNot(filepath.Join(root, "X", "other"), "memory.max", nil); got != "" {
		t.Errorf("beside the held cgroup: %q", got)
	}
}

// delegatedCgroup makes an empty cgroup to test in on the real kernel.
// Only when asked (it moves the test process into a child cgroup of its
// own), in a delegated cgroup:
//
//	go test -c ./pkg/process && systemd-run --user --scope -p Delegate=yes \
//	    -E SLINIT_TEST_CGROUP=1 ./process.test -test.run RealCgroup -test.v
func delegatedCgroup(t *testing.T) string {
	if os.Getenv("SLINIT_TEST_CGROUP") == "" {
		t.Skip("SLINIT_TEST_CGROUP not set")
	}
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Fatal(err)
	}
	own, _ := strings.CutPrefix(strings.TrimSpace(string(b)), "0::")
	top := filepath.Join(cgroupRoot, strings.TrimSuffix(own, "/test-self"))
	self := filepath.Join(top, "test-self")
	if err := os.MkdirAll(self, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(self, "cgroup.procs"), []byte(strconv.Itoa(os.Getpid())), 0o200); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(AvailableControllers(top), "memory") {
		t.Fatalf("%s has no memory controller", top)
	}
	_ = writeSubtreeControl(top, "-memory")
	t.Cleanup(func() {
		ents, _ := os.ReadDir(top)
		for _, e := range ents {
			if e.IsDir() && e.Name() != "test-self" {
				if err := RemoveCgroupTree(filepath.Join(top, e.Name())); err != nil {
					t.Errorf("cleanup: %v", err)
				}
			}
		}
	})
	return top
}

func startIn(t *testing.T, cg string, limit bool, l CgroupLevels) (stop func(), err error) {
	t.Helper()
	p := ExecParams{Command: []string{"/bin/sleep", "60"}, CgroupPath: cg, CgroupTop: l.Top, CgroupHeld: l.Held}
	if limit {
		p.CgroupSettings = []CgroupSetting{{File: "memory.max", Value: "67108864"}}
	}
	pid, exit, err := StartProcess(p)
	if err != nil {
		return nil, err
	}
	done := false
	stop = func() {
		if done {
			return
		}
		done = true
		_ = syscall.Kill(pid, syscall.SIGKILL)
		<-exit
		for i := 0; i < 100; i++ {
			if b, _ := os.ReadFile(filepath.Join(cg, "cgroup.procs")); len(b) == 0 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	t.Cleanup(stop)
	return stop, nil
}

func memoryMax(cg string) string {
	b, err := os.ReadFile(filepath.Join(cg, "memory.max"))
	if err != nil {
		return "none"
	}
	return strings.TrimSpace(string(b))
}

// A service (or the ones in the shared default cgroup) and one in a cgroup
// below it, in either order: both start. Another service has already had
// the memory controller enabled down to their slice.
func TestRealCgroupParentAndChild(t *testing.T) {
	for _, c := range [][2]string{
		{"X.slice/A", "X.slice/A/svc"},
		{"X.slice/A", "X.slice/A/mid/svc"},
		{"X.slice/shared.slice", "X.slice/shared.slice/svc"},
		{"X.slice/shared.slice", "X.slice/shared.slice/mid.slice/svc"},
	} {
		for _, childFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s childFirst=%v", c[1], childFirst), func(t *testing.T) {
				top := delegatedCgroup(t)
				a, b := filepath.Join(top, c[0]), filepath.Join(top, c[1])
				l := CgroupLevels{Top: top, Held: heldBy(a)}
				other := filepath.Join(top, "X.slice/other")
				if _, err := startIn(t, other, true, l); err != nil || memoryMax(other) != "67108864" {
					t.Fatalf("the limited service beside them: %v, memory.max = %s", err, memoryMax(other))
				}
				for _, child := range []bool{childFirst, !childFirst} {
					cg := a
					if child {
						cg = b
					}
					if _, err := startIn(t, cg, true, l); err != nil {
						t.Errorf("start in %s: %v", cg, err)
					}
				}
				if got := memoryMax(a); got != "67108864" {
					t.Errorf("the upper service's memory.max = %s", got)
				}
				if got := memoryMax(b); got != "none" {
					t.Errorf("the lower service's memory.max = %s, and the upper one runs", got)
				}
			})
		}
	}
}

// Limits apply in nested slices, and delegate = yes gives the controllers.
func TestRealCgroupNestedSlice(t *testing.T) {
	top := delegatedCgroup(t)
	l := CgroupLevels{Top: top}
	limited := filepath.Join(top, "a.slice/a-b.slice/limited")
	if _, err := startIn(t, limited, true, l); err != nil {
		t.Fatal(err)
	}
	if got := memoryMax(limited); got != "67108864" {
		t.Errorf("memory.max = %s", got)
	}
	del := filepath.Join(top, "c.slice/c-d.slice/del")
	pid, exit, err := StartProcess(ExecParams{Command: []string{"/bin/sleep", "60"}, CgroupPath: del, CgroupTop: l.Top, Delegate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL); <-exit; time.Sleep(100 * time.Millisecond) }()
	if got := AvailableControllers(del); !slices.Contains(got, "memory") {
		t.Errorf("delegate = yes gave %v", got)
	}
	parent := filepath.Dir(top)
	if b, a := handsDown(parent), AvailableControllers(top); !slices.Equal(b, a) {
		t.Errorf("above the top: %v, the top has %v", b, a)
	}
}

// A cgroup left handing controllers down takes a process again once
// nothing runs below; until then the start says why it cannot.
func TestRealCgroupLeftControllers(t *testing.T) {
	top := delegatedCgroup(t)
	a, b := filepath.Join(top, "X.slice/A"), filepath.Join(top, "X.slice/A/mid/svc")
	if err := os.MkdirAll(b, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{top, filepath.Join(top, "X.slice"), a, filepath.Dir(b)} {
		if err := writeSubtreeControl(d, "+memory"); err != nil {
			t.Fatal(err)
		}
	}
	stop, err := startIn(t, b, true, CgroupLevels{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := startIn(t, a, false, CgroupLevels{}); err == nil || !strings.Contains(err.Error(), "cannot hold a process itself") {
		t.Errorf("start above a running service: %v", err)
	}
	if got := memoryMax(b); got != "67108864" {
		t.Errorf("the running service's memory.max = %s", got)
	}
	stop()
	if _, err := startIn(t, a, false, CgroupLevels{}); err != nil {
		t.Errorf("start after it stopped: %v", err)
	}
}

// With a cgroup namespace the main process is born in the delegated
// cgroup, not yet in its subgroup: that one must take a process too. An
// earlier run of the payload left it handing controllers down.
func TestRealCgroupLeftControllersNamespace(t *testing.T) {
	top := delegatedCgroup(t)
	d := filepath.Join(top, "D")
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{top, d} {
		if err := writeSubtreeControl(c, "+memory"); err != nil {
			t.Fatal(err)
		}
	}
	var warned []string
	pid, exit, err := StartProcess(ExecParams{
		Command: []string{"/bin/sleep", "60"}, CgroupPath: d, Delegate: true, DelegateControllers: []string{"memory"}, DelegateSubgroup: "main",
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWCGROUP,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		Warn:        func(m string) { warned = append(warned, m) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL); <-exit; time.Sleep(100 * time.Millisecond) }()
	if b, _ := os.ReadFile(filepath.Join(d, "main", "cgroup.procs")); strings.TrimSpace(string(b)) != strconv.Itoa(pid) {
		t.Errorf("the subgroup holds %q, want %d", b, pid)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], d+" (memory)") {
		t.Errorf("warned %q", warned)
	}
}
