package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// fakeDelegated makes a fake cgroup owned by the test's uid (a delegated
// one, as delegate = ... chowns it), with the files the kernel would have.
func fakeDelegated(t *testing.T, root, own, controllers string) string {
	t.Helper()
	dir := filepath.Join(root, own)
	scope := filepath.Join(dir, "init.scope")
	if err := os.MkdirAll(scope, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"cgroup.procs", "cgroup.subtree_control"} {
		os.WriteFile(filepath.Join(dir, f), nil, 0o644)
	}
	os.WriteFile(filepath.Join(dir, "cgroup.controllers"), []byte(controllers), 0o644)
	os.WriteFile(filepath.Join(scope, "cgroup.procs"), nil, 0o644)
	return dir
}

func cgroupFile(t *testing.T, own string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cgroup")
	os.WriteFile(p, []byte("0::"+own+"\n"), 0o644)
	return p
}

// A delegated cgroup (owned by the instance's uid): slices go there,
// after the instance moved into init.scope and handed its controllers
// down.
func TestUserSliceRootDelegated(t *testing.T) {
	uid := os.Getuid()
	if uid == 0 {
		t.Skip("needs a non-root uid: root's instance takes no cgroup as delegated")
	}
	root := t.TempDir()
	own := "/user.slice/user-manager@1000"
	dir := fakeDelegated(t, root, own, "cpu memory pids\n")
	got, err := userSliceRoot(cgroupFile(t, own), root, 4242, uid)
	if err != nil || got != dir {
		t.Fatalf("got %q %v, want %s", got, err, dir)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "init.scope", "cgroup.procs")); string(b) != "4242" {
		t.Errorf("not moved into init.scope: %q", b)
	}
	// A regular file stands in for subtree_control: each write lands at
	// offset 0 over the last, so the last controller leads what is left.
	if b, _ := os.ReadFile(filepath.Join(dir, "cgroup.subtree_control")); !strings.HasPrefix(string(b), "+pids") {
		t.Errorf("controllers not handed down: %q", b)
	}
}

// Writable is not delegated: root, another manager's init.scope, and a
// cgroup owned by someone else get no slices.
func TestUserSliceRootRefuses(t *testing.T) {
	root := t.TempDir()
	own := "/system.slice/user-manager@1000"
	fakeDelegated(t, root, own, "")
	for name, c := range map[string]struct {
		own string
		uid int
	}{
		"root's instance":            {own, 0},
		"another manager's scope":    {own + "/init.scope", os.Getuid()}, // holds no 4242 alone
		"a cgroup owned by another":  {own, os.Getuid() + 1},
		"not in a cgroup of its own": {"/", os.Getuid()},
	} {
		got, err := userSliceRoot(cgroupFile(t, c.own), root, 4242, c.uid)
		if err == nil || got != "" {
			t.Errorf("%s: %q %v, want slices off", name, got, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(root, own, "init.scope", "cgroup.procs")); strings.TrimSpace(string(b)) != "" {
		t.Errorf("a refused instance moved itself: %q", b)
	}
}

// Started into a delegated cgroup's init.scope (delegate-subgroup =
// init.scope) and alone there: the parent is the instance's.
func TestUserSliceRootDelegateSubgroup(t *testing.T) {
	uid := os.Getuid()
	if uid == 0 {
		t.Skip("needs a non-root uid")
	}
	root := t.TempDir()
	own := "/user.slice/user-manager@1000"
	dir := fakeDelegated(t, root, own, "pids\n")
	os.WriteFile(filepath.Join(dir, "init.scope", "cgroup.procs"), []byte("4242\n"), 0o644)
	got, err := userSliceRoot(cgroupFile(t, own+"/init.scope"), root, 4242, uid)
	if err != nil || got != dir {
		t.Fatalf("got %q %v, want the delegated parent %s", got, err, dir)
	}
	// Not alone: another manager's init.scope.
	os.WriteFile(filepath.Join(dir, "init.scope", "cgroup.procs"), []byte("4242\n999\n"), 0o644)
	if got, err := userSliceRoot(cgroupFile(t, own+"/init.scope"), root, 4242, uid); err == nil || got != "" {
		t.Errorf("shared init.scope: %q %v, want slices off", got, err)
	}
}

// The highest cgroup whose controllers an instance may hand down.
func TestSetCgroupRoots(t *testing.T) {
	const own = "/sys/fs/cgroup/user.slice/u"
	for name, c := range map[string]struct {
		sys            sysCgroup
		user           func() (string, error)
		top, sliceRoot string
	}{
		"PID 1":               {sysCgroup{root: cgroupMount, top: cgroupMount}, nil, "/sys/fs/cgroup", "/sys/fs/cgroup"},
		"container":           {sysCgroup{root: own, top: own}, nil, own, own},
		"container, no slice": {sysCgroup{err: errors.New("no")}, nil, "", ""},
		"system, not PID 1":   {sysCgroup{root: cgroupMount}, nil, "", "/sys/fs/cgroup"},
		"user, delegated":     {sysCgroup{}, func() (string, error) { return own, nil }, own, own},
		"user, not delegated": {sysCgroup{}, func() (string, error) { return "", errors.New("no") }, "", ""},
	} {
		set := service.NewServiceSet(nil)
		root, err := setCgroupRoots(set, c.sys, c.user)
		if c.user != nil && (root != c.sliceRoot || (err != nil) != (c.sliceRoot == "")) {
			t.Errorf("%s: returned %q, %v", name, root, err)
		}
		slices, _ := set.SliceRoot()
		svc := service.NewProcessService(set, "x")
		var p process.ExecParams
		svc.Record().ApplyProcessAttrs(&p)
		if p.CgroupTop != c.top || slices != c.sliceRoot {
			t.Errorf("%s: top %q, slices under %q, want %q, %q", name, p.CgroupTop, slices, c.top, c.sliceRoot)
		}
	}
}
