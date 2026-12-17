package process

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// liveCgroup makes a cgroup of the test's own below the one it runs in,
// and skips the test where it may not. As an ordinary user:
// systemd-run --user --scope -p Delegate=yes go test ...
func liveCgroup(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Skip(err)
	}
	_, own, ok := strings.Cut(strings.TrimSpace(string(b)), "0::")
	if !ok || strings.Contains(own, "..") {
		t.Skipf("no cgroup v2 to work in: %q", b)
	}
	dir, err := os.MkdirTemp(filepath.Join("/sys/fs/cgroup", own), "slinit-test-")
	if err != nil {
		t.Skipf("no cgroup of our own to work in: %v", err)
	}
	t.Cleanup(func() {
		_ = os.WriteFile(dir+"/cgroup.kill", []byte("1"), 0)
		for end := time.Now().Add(10 * time.Second); RemoveCgroupTree(dir) != nil && time.Now().Before(end); {
			time.Sleep(10 * time.Millisecond)
		}
	})
	if _, err := os.Stat(dir + "/cgroup.freeze"); err != nil {
		t.Skip(err)
	}
	return dir
}

// A command started in a frozen cgroup is refused. It held PID 1: the
// fork returns only once the child has reached its exec, which a frozen
// one never does.
func TestStartInAFrozenCgroupIsRefused(t *testing.T) {
	top := liveCgroup(t)
	for _, sub := range []string{"", "below"} {
		freeze := filepath.Join(top, "cgroup.freeze")
		if err := os.WriteFile(freeze, []byte("1"), 0); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, ch, err := StartProcess(ExecParams{Command: []string{"/bin/true"}, CgroupPath: filepath.Join(top, sub)})
			if err == nil {
				<-ch
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), errCgroupFrozen.Error()) {
				t.Errorf("%q: error %v, want %v", sub, err, errCgroupFrozen)
			}
		case <-time.After(5 * time.Second):
			_ = os.WriteFile(freeze, []byte("0"), 0)
			t.Fatalf("%q: the start is held by the frozen cgroup", sub)
		}
		if err := os.WriteFile(freeze, []byte("0"), 0); err != nil {
			t.Fatal(err)
		}
		_, ch, err := StartProcess(ExecParams{Command: []string{"/bin/true"}, CgroupPath: filepath.Join(top, sub)})
		if err != nil {
			t.Fatalf("%q: thawed: %v", sub, err)
		}
		if ex := <-ch; ex.ExecErr != nil || ex.Status.ExitStatus() != 0 {
			t.Errorf("%q: thawed: exit %+v", sub, ex)
		}
	}
}

// The check itself, on files.
func TestRefuseFrozenCgroup(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	slice := filepath.Join(root, "apps.slice")
	web := filepath.Join(slice, "web")
	if err := os.MkdirAll(web, 0o755); err != nil {
		t.Fatal(err)
	}
	set := func(dir, v string) {
		if err := os.WriteFile(filepath.Join(dir, "cgroup.freeze"), []byte(v+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		slice, web string
		frozen     bool
	}{{"0", "0", false}, {"0", "1", true}, {"1", "0", true}} {
		set(slice, tc.slice)
		set(web, tc.web)
		if err := refuseFrozenCgroup(web); errors.Is(err, errCgroupFrozen) != tc.frozen {
			t.Errorf("slice %s, web %s: %v", tc.slice, tc.web, err)
		}
	}
	// A child of it that does not exist yet, and the root, which has no
	// such file.
	if err := refuseFrozenCgroup(filepath.Join(web, "new")); !errors.Is(err, errCgroupFrozen) {
		t.Errorf("below a frozen slice: %v", err)
	}
	if err := refuseFrozenCgroup(root); err != nil {
		t.Errorf("the root: %v", err)
	}
}

// With no cgroup left to make (cgroup.max.descendants, cgroup.max.depth;
// the kernel says EAGAIN for both) the service starts, and runs outside
// the cgroup it was to have; one that a filter is to confine does not.
func TestStartWithNoCgroupLeft(t *testing.T) {
	top := liveCgroup(t)
	for _, limit := range []string{"cgroup.max.descendants", "cgroup.max.depth"} {
		if err := os.WriteFile(filepath.Join(top, limit), []byte("0"), 0); err != nil {
			t.Fatal(err)
		}
		web := filepath.Join(top, "web")
		if err := os.Mkdir(web, 0o755); !errors.Is(err, syscall.EAGAIN) {
			t.Fatalf("%s: mkdir: %v, want EAGAIN", limit, err)
		}
		_, ch, err := StartProcess(ExecParams{Command: []string{"/bin/true"}, CgroupPath: web})
		if err != nil {
			t.Fatalf("%s: %v", limit, err)
		}
		if ex := <-ch; ex.ExecErr != nil || ex.Status.ExitStatus() != 0 {
			t.Errorf("%s: exit %+v", limit, ex)
		}
		if _, ch, err := StartProcess(ExecParams{Command: []string{"/bin/true"}, CgroupPath: web, DevicePolicy: "closed"}); err == nil {
			<-ch
			t.Errorf("%s: started without its device filter", limit)
		}
		if err := os.WriteFile(filepath.Join(top, limit), []byte("max"), 0); err != nil {
			t.Fatal(err)
		}
	}
}

// StartProcess makes that check, seen without a cgroup of our own.
func TestStartProcessRefusesFrozen(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	web := filepath.Join(root, "web")
	if err := os.Mkdir(web, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(web, "cgroup.freeze"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []ExecParams{{}, {Delegate: true, ControlProcess: true}} {
		p.Command, p.CgroupPath = []string{"/bin/true"}, web
		_, ch, err := StartProcess(p)
		if err == nil {
			<-ch
		}
		if err == nil || !strings.Contains(err.Error(), errCgroupFrozen.Error()) {
			t.Errorf("control process %v: error %v, want %v", p.ControlProcess, err, errCgroupFrozen)
		}
	}
}
