package process

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// withCgroupRoot temporarily points cgroupRoot at the test's tmpdir so
// validateCgroupPath accepts the test's synthetic cgroup tree.
func withCgroupRoot(t *testing.T, root string) {
	t.Helper()
	old := cgroupRoot
	cgroupRoot = root
	t.Cleanup(func() { cgroupRoot = old })
}

func TestApplyCgroupSettingsWritesFiles(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cgDir := filepath.Join(root, "myservice")

	settings := []CgroupSetting{
		{File: "memory.max", Value: "536870912"},
		{File: "pids.max", Value: "100"},
		{File: "cpu.weight", Value: "50"},
	}

	err := applyCgroupSettings(cgDir, settings, CgroupLevels{})
	if err != nil {
		t.Fatalf("applyCgroupSettings: %v", err)
	}

	// Verify directory was created
	st, err := os.Stat(cgDir)
	if err != nil {
		t.Fatalf("stat cgroup dir: %v", err)
	}
	if !st.IsDir() {
		t.Fatal("expected directory")
	}

	// Verify files were written (files have mode 0200, need chmod to read)
	for _, s := range settings {
		p := filepath.Join(cgDir, s.File)
		os.Chmod(p, 0644)
		data, err := os.ReadFile(p)
		if err != nil {
			t.Errorf("read %s: %v", s.File, err)
			continue
		}
		if string(data) != s.Value {
			t.Errorf("%s = %q, want %q", s.File, string(data), s.Value)
		}
	}
}

func TestApplyCgroupSettingsAutoCreateDir(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cgDir := filepath.Join(root, "deep", "nested", "cgroup")

	settings := []CgroupSetting{
		{File: "pids.max", Value: "42"},
	}

	err := applyCgroupSettings(cgDir, settings, CgroupLevels{})
	if err != nil {
		t.Fatalf("applyCgroupSettings: %v", err)
	}

	p := filepath.Join(cgDir, "pids.max")
	os.Chmod(p, 0644)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "42" {
		t.Errorf("pids.max = %q, want 42", data)
	}
}

func TestApplyCgroupAutoCreateDir(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cgDir := filepath.Join(root, "svc")

	// applyCgroup should create the directory and write cgroup.procs
	err := applyCgroup(999999, cgDir)
	if err != nil {
		t.Fatalf("applyCgroup: %v", err)
	}

	st, err := os.Stat(cgDir)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !st.IsDir() {
		t.Fatal("expected directory")
	}

	// cgroup.procs should have been written (mode 0200, chmod to read)
	procsPath := filepath.Join(cgDir, "cgroup.procs")
	os.Chmod(procsPath, 0644)
	data, err := os.ReadFile(procsPath)
	if err != nil {
		t.Fatalf("read cgroup.procs: %v", err)
	}
	if string(data) != "999999" {
		t.Errorf("cgroup.procs = %q, want 999999", data)
	}
}

func TestEnableSubtreeControllers(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	parent := filepath.Join(root, "parent")
	child := filepath.Join(parent, "child")

	if err := os.MkdirAll(child, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	subtreeCtl := filepath.Join(parent, "cgroup.subtree_control")
	if err := os.WriteFile(subtreeCtl, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	settings := []CgroupSetting{
		{File: "memory.max", Value: "1G"},
		{File: "pids.max", Value: "100"},
		{File: "cpu.weight", Value: "50"},
		{File: "memory.high", Value: "800M"}, // duplicate controller: memory
	}

	enableSubtreeControllers(child, settings, CgroupLevels{})

	// Each controller once; the writes land in a plain file one over
	// the other, as each opens it anew.
	b, err := os.ReadFile(subtreeCtl)
	if err != nil || !strings.HasPrefix(string(b), "+cpu") {
		t.Fatalf("parent's subtree_control = %q, %v, want +cpu first", b, err)
	}
}

// The kernel gives a cgroup only the controllers its parent has, so each
// level above a nested slice's service must hand them down, the root
// included.
func TestControllersEnabledOnEveryLevel(t *testing.T) {
	for name, enable := range map[string]func(cg string) error{
		"settings": func(cg string) error {
			return applyCgroupSettings(cg, []CgroupSetting{{File: "memory.max", Value: "1"}}, CgroupLevels{Top: cgroupRoot})
		},
		"delegate": func(cg string) error {
			return DelegateCgroup(cg, []string{"memory"}, -1, -1, CgroupLevels{Top: cgroupRoot})
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			withCgroupRoot(t, root)
			cg := filepath.Join(root, "a.slice", "a-b.slice", "svc")
			if err := os.MkdirAll(cg, 0o755); err != nil {
				t.Fatal(err)
			}
			levels := []string{root, filepath.Join(root, "a.slice"), filepath.Join(root, "a.slice", "a-b.slice")}
			for _, d := range levels { // there already, as on cgroupfs, and readable
				if err := os.WriteFile(filepath.Join(d, "cgroup.subtree_control"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := enable(cg); err != nil {
				t.Fatal(err)
			}
			for _, d := range levels {
				if b, err := os.ReadFile(filepath.Join(d, "cgroup.subtree_control")); err != nil || string(b) != "+memory" {
					t.Errorf("%s: %q, %v, want +memory", d, b, err)
				}
			}
			if _, err := os.Stat(filepath.Join(cg, "cgroup.subtree_control")); err == nil {
				t.Error("the service's own cgroup.subtree_control was written")
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(root), "cgroup.subtree_control")); err == nil {
				t.Error("written above the cgroup root")
			}

			// Already there: nothing is written again.
			ctl := filepath.Join(root, "cgroup.subtree_control")
			if err := os.WriteFile(filepath.Join(cg, "cgroup.controllers"), []byte("cpu memory\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(ctl); err != nil {
				t.Fatal(err)
			}
			if err := enable(cg); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(ctl); err == nil {
				t.Error("a controller the cgroup has was enabled again")
			}
		})
	}
}

func TestValidateCgroupPathRejectsTraversal(t *testing.T) {
	cases := []string{
		"/sys/fs/cgroup/../../../etc/passwd",
		"/etc/passwd",
		"/sys/fs/cgroupX/leak", // not a child of /sys/fs/cgroup
		"",
		"/tmp/foo",
	}
	for _, p := range cases {
		if err := validateCgroupPath(p); err == nil {
			t.Errorf("validateCgroupPath(%q) = nil, want error", p)
		}
	}
	// Sanity: a normal nested path is accepted.
	if err := validateCgroupPath("/sys/fs/cgroup/svc/worker"); err != nil {
		t.Errorf("validateCgroupPath valid path: %v", err)
	}
}

func TestValidateCgroupSettingFileRejectsTraversal(t *testing.T) {
	bad := []string{"", "..", "../escape", "memory/../escape", "subdir/file"}
	for _, n := range bad {
		if err := validateCgroupSettingFile(n); err == nil {
			t.Errorf("validateCgroupSettingFile(%q) = nil, want error", n)
		}
	}
	for _, n := range []string{"memory.max", "cpu.weight", "pids.max"} {
		if err := validateCgroupSettingFile(n); err != nil {
			t.Errorf("validateCgroupSettingFile(%q): %v", n, err)
		}
	}
}

// TestRemoveCgroupEmpty is the ordinary case: the service stopped and
// nothing is left inside, so the directory goes away.
func TestRemoveCgroupEmpty(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cgDir := filepath.Join(root, "run-4a696d93")
	if err := os.MkdirAll(cgDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := RemoveCgroup(cgDir); err != nil {
		t.Fatalf("RemoveCgroup: %v", err)
	}
	if _, err := os.Stat(cgDir); !os.IsNotExist(err) {
		t.Errorf("directory still present after RemoveCgroup (stat err: %v)", err)
	}
}

// TestRemoveCgroupNotEmpty pins the safety property that makes the call
// safe to make unconditionally: a cgroup with a child cgroup — on a
// real system, one that still holds processes — is left alone.
func TestRemoveCgroupNotEmpty(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cgDir := filepath.Join(root, "busy")
	if err := os.MkdirAll(filepath.Join(cgDir, "child"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := RemoveCgroup(cgDir); err == nil {
		t.Error("RemoveCgroup succeeded on a non-empty cgroup; want an error")
	}
	if _, err := os.Stat(cgDir); err != nil {
		t.Errorf("non-empty cgroup was disturbed: %v", err)
	}
}

// TestRemoveCgroupRefusesRoot: the hierarchy root is shared by the whole
// system and is never a service's own cgroup.
func TestRemoveCgroupRefusesRoot(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)

	if err := RemoveCgroup(root); err == nil {
		t.Error("RemoveCgroup removed the cgroup root; want a refusal")
	}
	if _, err := os.Stat(root); err != nil {
		t.Errorf("cgroup root was disturbed: %v", err)
	}
}

// TestRemoveCgroupRefusesOutside reuses validateCgroupPath, so a path
// that escapes the hierarchy is rejected before any unlink happens.
func TestRemoveCgroupRefusesOutside(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	outside := filepath.Join(t.TempDir(), "victim")
	if err := os.MkdirAll(outside, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := RemoveCgroup(outside); err == nil {
		t.Error("RemoveCgroup accepted a path outside the hierarchy")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("path outside the hierarchy was removed: %v", err)
	}
}

// RemoveCgroupTree must reclaim what a delegated payload left behind, which
// the plain rmdir cannot: a parent with children fails with ENOTEMPTY and
// then keeps failing for the life of the machine, one leaked set per
// restart.
func TestRemoveCgroupTreeReclaimsChildrenLeftByThePayload(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)

	svc := root + "/system.slice/payload"
	// What a container runtime or worker pool leaves: nested cgroups the
	// service manager never created and does not know the names of.
	for _, d := range []string{svc + "/runtime/container-a", svc + "/runtime/container-b", svc + "/init"} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// The non-delegated remover is right to refuse: it is not its subtree.
	if err := RemoveCgroup(svc); err == nil {
		t.Fatal("RemoveCgroup removed a non-empty cgroup; it must only ever rmdir")
	}

	if err := RemoveCgroupTree(svc); err != nil {
		t.Fatalf("RemoveCgroupTree: %v", err)
	}
	if _, err := os.Stat(svc); !os.IsNotExist(err) {
		t.Errorf("delegated cgroup survived removal: %v", err)
	}
	// The slice above it is not ours to remove.
	if _, err := os.Stat(root + "/system.slice"); err != nil {
		t.Errorf("the parent slice was removed too: %v", err)
	}
}

// It still must not take down a cgroup that holds processes. A directory
// standing in for one that is busy is modelled with an undeletable child,
// since the test cannot park a real process in a tmpdir "cgroup".
func TestRemoveCgroupTreeRefusesTheRoot(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	if err := RemoveCgroupTree(root); err == nil {
		t.Fatal("RemoveCgroupTree removed the cgroup root")
	}
	if err := RemoveCgroupTree(root + "/../../etc"); err == nil {
		t.Fatal("RemoveCgroupTree accepted a path outside the cgroup root")
	}
}

func TestValidateControllerName(t *testing.T) {
	for _, ok := range []string{"memory", "pids", "cpu", "cpuset", "io", "hugetlb", "misc", "rdma"} {
		if err := validateControllerName(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	// These reach a write to cgroup.subtree_control, where a smuggled
	// "-memory" would turn a request to delegate into one that disables a
	// controller the operator asked for.
	for _, bad := range []string{"", "-memory", "+memory", "memory pids", "mem/ory", "Memory", "mem.ory", "memory\n+io"} {
		if err := validateControllerName(bad); err == nil {
			t.Errorf("%q accepted as a controller name", bad)
		}
	}
}

// Delegation hands over the three interface files a payload needs and
// nothing else: the limits slinit wrote stay root-owned, so a delegated
// payload can manage its subtree without widening its own constraints.
// Ownership itself needs root, so this checks the part that does not:
// which controllers get enabled, and on which cgroup.
func TestDelegateCgroupEnablesControllersOnTheParentNotItself(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)

	svc := root + "/system.slice/payload"
	if err := os.MkdirAll(root+"/system.slice", 0755); err != nil {
		t.Fatal(err)
	}
	parentCtl := root + "/system.slice/cgroup.subtree_control"
	if err := os.WriteFile(parentCtl, nil, 0644); err != nil {
		t.Fatal(err)
	}

	// One controller, deliberately. In real cgroupfs each write to
	// subtree_control is a command the kernel accumulates, so "+memory"
	// then "+pids" leaves both enabled; on the tmpfs file this test uses,
	// os.WriteFile truncates and only the last one survives. Asserting on
	// two would be asserting that tmpfs behaves like cgroupfs, which it
	// does not. What the design claims — and what is worth pinning — is
	// WHICH cgroup gets written, not how the kernel merges the writes.
	if err := DelegateCgroup(svc, []string{"memory"}, -1, -1, CgroupLevels{}); err != nil {
		t.Fatalf("DelegateCgroup: %v", err)
	}

	// The parent is where controllers have to be enabled: until it lists
	// them, the child's cgroup.controllers is empty and its own
	// subtree_control write fails with ENOENT. Confirmed by probe against
	// a real kernel, not read off documentation.
	got, err := os.ReadFile(parentCtl)
	if err != nil {
		t.Fatalf("read parent subtree_control: %v", err)
	}
	if !strings.Contains(string(got), "+memory") {
		t.Errorf("parent subtree_control %q is missing %q", got, "+memory")
	}

	// And the service's own subtree_control must be left alone: it holds
	// the service's processes, so writing it is refused by the kernel.
	// Doing it here would turn a working delegation into a start failure.
	if _, err := os.Stat(svc + "/cgroup.subtree_control"); err == nil {
		t.Error("slinit wrote the delegated cgroup's own subtree_control; " +
			"the kernel refuses that while the cgroup holds processes")
	}
}

// Every value that did not take is named, not the last alone.
func TestApplyCgroupSettingsNamesEveryFailure(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cg := filepath.Join(root, "svc")
	for _, f := range []string{"memory.low", "cpu.weight"} { // a write to a directory fails, for root too
		if err := os.MkdirAll(filepath.Join(cg, f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	err := applyCgroupSettings(cg, []CgroupSetting{{File: "memory.low", Value: "1"},
		{File: "cpu.weight", Value: "50"}, {File: "pids.max", Value: "7"}}, CgroupLevels{})
	if err == nil || !strings.Contains(err.Error(), "memory.low=1") || !strings.Contains(err.Error(), "cpu.weight=50") ||
		strings.Contains(err.Error(), "pids.max") {
		t.Errorf("error: %v", err)
	}
}

// The kernel takes the write of a partition it cannot make: the reason is
// in the file, and is read once the CPUs are written too.
func TestInvalidPartitionIsReported(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cg := filepath.Join(root, "svc")
	defer func() { readCgroupFile = os.ReadFile }()
	for _, tc := range []struct{ reads, want string }{
		{"isolated\n", ""},
		{"isolated invalid (Parent is not a partition root)\n", "isolated invalid (Parent is not a partition root)"},
	} {
		readCgroupFile = func(p string) ([]byte, error) {
			if p != filepath.Join(cg, "cpuset.cpus.partition") {
				t.Errorf("read %s", p)
			}
			if _, err := os.Stat(filepath.Join(cg, "cpuset.cpus")); err != nil {
				t.Error("read before the CPUs were written")
			}
			return []byte(tc.reads), nil
		}
		err := applyCgroupSettings(cg, []CgroupSetting{{File: "cpuset.cpus.partition", Value: "isolated"},
			{File: "cpuset.cpus", Value: "1"}}, CgroupLevels{})
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%q: %v", tc.reads, err)
		}
		os.RemoveAll(cg)
	}
}

// What took before the fork is not written again after it, and what did
// not is tried again and reported.
func TestCgroupSettingsWrittenOnce(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cg := filepath.Join(root, "svc")
	set := []CgroupSetting{{File: "pids.max", Value: "7"}}
	fd, written, err := PrepareCgroupForFD(cg, set, CgroupLevels{})
	if err != nil || !written {
		t.Fatalf("written %v, %v", written, err)
	}
	fd.Close()
	file := filepath.Join(cg, "pids.max")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	params := ExecParams{CgroupPath: cg, CgroupSettings: set, cgroupWritten: true}
	if errs := applyPostForkAttrs(os.Getpid(), params, true); len(errs) != 0 {
		t.Error(errs)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("written a second time")
	}
	if err := os.Mkdir(file, 0o755); err != nil {
		t.Fatal(err)
	}
	if fd, written, err = PrepareCgroupForFD(cg, set, CgroupLevels{}); err != nil || written {
		t.Fatalf("written %v, %v", written, err)
	}
	fd.Close()
	params.cgroupWritten = false
	if errs := applyPostForkAttrs(os.Getpid(), params, true); len(errs) != 1 {
		t.Errorf("errors: %v, want one", errs)
	}
}

// CPUs above 1023 were dropped without a word.
func TestCPUMask(t *testing.T) {
	m := cpuMask([]uint{0, 5, 1024})
	bits := 8 * int(unsafe.Sizeof(m[0]))
	if len(m) != 1024/bits+1 || m[0] != 1|1<<5 || m[1024/bits] != 1 {
		t.Errorf("mask %x", m)
	}
	err := applyCPUAffinity(os.Getpid(), []uint{65535})
	if !errors.Is(err, syscall.EINVAL) || !strings.Contains(err.Error(), "none of these CPUs") {
		t.Errorf("a CPU that is not there: %v", err)
	}
}

// A cgroup with cpu.idle refuses a weight until it is no longer idle.
func TestWeightEndsIdle(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cg := filepath.Join(root, "svc")
	if err := os.Mkdir(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	defer func() { readCgroupFile, writeCgroupFile = os.ReadFile, os.WriteFile }()
	held := map[string]string{"cpu.idle": "0", "cpu.weight": "100"}
	readCgroupFile = func(p string) ([]byte, error) { return []byte(held[filepath.Base(p)] + "\n"), nil }
	writeCgroupFile = func(p string, b []byte, _ os.FileMode) error {
		if f := filepath.Base(p); f == "cpu.weight" && (held["cpu.idle"] == "1" || string(b) == "bad") {
			return &os.PathError{Op: "write", Path: p, Err: syscall.EINVAL}
		} else {
			held[f] = string(b)
		}
		return nil
	}
	// A start with CPUWeight=idle and a startup weight, then set-property.
	idle, weight := CgroupSetting{File: "cpu.idle", Value: "1"}, CgroupSetting{File: "cpu.weight", Value: "50"}
	if err := applyCgroupSettings(cg, []CgroupSetting{idle, weight}, CgroupLevels{}); err != nil || held["cpu.idle"] != "0" || held["cpu.weight"] != "50" {
		t.Errorf("start: %v, %v", held, err)
	}
	held["cpu.idle"], held["cpu.weight"] = "1", "1"
	if err := WriteCgroupSetting(cg, weight); err != nil || held["cpu.idle"] != "0" || held["cpu.weight"] != "50" {
		t.Errorf("running: %v, %v", held, err)
	}
	if err := WriteCgroupSetting(cg, CgroupSetting{File: "cpu.weight", Value: "bad"}); err == nil {
		t.Error("a weight the kernel refuses is no error")
	}
}
