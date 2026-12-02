package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A user instance with a writable cgroup makes its slices there, after
// moving into init.scope; without one, slices are off.
func TestUserSliceRoot(t *testing.T) {
	root := t.TempDir()
	own := "/user.slice/user-1000.slice/user-manager@1000.service"
	if err := os.MkdirAll(filepath.Join(root, own), 0o755); err != nil {
		t.Fatal(err)
	}
	cg := filepath.Join(t.TempDir(), "cgroup")
	os.WriteFile(cg, []byte("0::"+own+"\n"), 0o644)
	// A fake cgroupfs has no cgroup.procs until one is made: the
	// kernel makes it; here the test does, as a stand-in.
	scope := filepath.Join(root, own, "init.scope")
	os.MkdirAll(scope, 0o755)
	os.WriteFile(filepath.Join(scope, "cgroup.procs"), nil, 0o644)

	got, err := userSliceRoot(cg, root, 4242)
	if err != nil || got != filepath.Join(root, own) {
		t.Fatalf("got %q %v, want the instance's cgroup", got, err)
	}
	if b, _ := os.ReadFile(filepath.Join(scope, "cgroup.procs")); string(b) != "4242" {
		t.Errorf("the instance was not moved into init.scope: %q", b)
	}

	// Already in init.scope (a re-exec): its parent.
	os.WriteFile(cg, []byte("0::"+own+"/init.scope\n"), 0o644)
	if got, err := userSliceRoot(cg, root, 4242); err != nil || got != filepath.Join(root, own) {
		t.Errorf("from init.scope: %q %v", got, err)
	}

	// Not writable (a session scope owned by root): off, and nothing left.
	os.WriteFile(cg, []byte("0::/user.slice/user-1000.slice/session-1.scope\n"), 0o644)
	if got, err := userSliceRoot(cg, root, 4242); err == nil || got != "" {
		t.Errorf("unwritable cgroup: %q %v, want off", got, err)
	}
	if got, err := userSliceRoot(filepath.Join(t.TempDir(), "none"), root, 1); err == nil || got != "" {
		t.Errorf("no cgroup file: %q %v", got, err)
	}
}
