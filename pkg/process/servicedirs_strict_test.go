package process

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// buildRunner builds slinit-runner into a temporary directory.
func buildRunner(t *testing.T) string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not in PATH")
	}
	runner := filepath.Join(t.TempDir(), "slinit-runner")
	build := exec.Command(gobin, "build", "-o", runner, "../../cmd/slinit-runner")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build runner: %v\n%s", err, out)
	}
	return runner
}

// runStrict runs script through the runner under protect-system with
// dirs, in a mount namespace of its own, and returns its exit status.
func runStrict(t *testing.T, runner, level string, dirs []ServiceDir, script string, extra func(*ExecParams)) int {
	t.Helper()
	p := ExecParams{
		RunnerPath:    runner,
		ProtectSystem: level,
		ServiceDirs:   dirs,
		Cloneflags:    syscall.CLONE_NEWNS,
		Command:       []string{"/bin/sh", "-c", script},
	}
	if extra != nil {
		extra(&p)
	}
	_, ch, err := StartProcess(p)
	if err != nil {
		t.Fatalf("StartProcess: %v", err)
	}
	ex := <-ch
	if ex.ExecErr != nil {
		t.Fatalf("exec: %v", ex.ExecErr)
	}
	return ex.Status.ExitStatus()
}

// tmpfsOver mounts a fresh tmpfs on each of paths (in the test's own
// mount namespace), so the service directories below them are made
// there and not on the host.
func tmpfsOver(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := unix.Mount("tmpfs", p, "tmpfs", 0, "mode=0755"); err != nil {
			t.Skipf("mount tmpfs on %s: %v", p, err)
		}
	}
}

// protect-system = strict leaves the service its own runtime-, state-,
// cache- and logs-directory writable, as systemd does (ProtectSystem=
// in systemd.exec(5): the *Directory= settings "exclude the specific
// directories from the effect of ProtectSystem="), and the rest of the
// file system read-only.
func TestProtectSystemStrictKeepsServiceDirsWritable(t *testing.T) {
	if !reexecAsRootWithMounts(t) {
		return
	}
	tmpfsOver(t, "/var/lib", "/var/cache", "/var/log")
	runner := buildRunner(t)
	dirs := []ServiceDir{
		{Path: "/run/foo", Mode: 0o755, Volatile: true, Kind: "runtime"},
		{Path: "/var/lib/foo", Mode: 0o755, Kind: "state"},
		{Path: "/var/cache/foo", Mode: 0o755, Kind: "cache"},
		{Path: "/var/log/foo", Mode: 0o755, Kind: "logs"},
	}
	script := `for d in /run/foo /var/lib/foo /var/cache/foo /var/log/foo; do
	echo x > "$d/f" || exit 10
done
echo x > /var/lib/other 2>/dev/null && exit 11
echo x > /run/other 2>/dev/null && exit 12
exit 0`
	// The runner gets each one as --service-dir with the number of
	// components below the base; config.resolveServiceDirs sets Base.
	for i := range dirs {
		dirs[i].Base = filepath.Dir(dirs[i].Path)
	}
	for _, level := range []string{"strict", "full", "yes"} {
		got := runStrict(t, runner, level, dirs, script, nil)
		if level == "strict" && got != 0 {
			t.Errorf("protect-system = %s: exit %d (10: own directory read-only, 11/12: other path writable)", level, got)
		}
		if level != "strict" && got != 11 && got != 12 && got != 0 {
			t.Errorf("protect-system = %s: exit %d", level, got)
		}
	}
}

// A symlink below the base of a service directory: a root service owns
// /var/lib/foo (root's, 0755, so ensureServiceDirs follows a symlink in
// it as one only root could have made) and leaves foo/sub pointing at a
// directory protect-system = strict makes read-only. With
// state-directory = foo/sub/x the next start bound the symlink's target
// writable, and the service wrote outside its own directory. The runner
// now opens every component below the base without following a symlink
// and refuses the start.
func TestProtectSystemStrictServiceDirSymlinkBelowBase(t *testing.T) {
	if !reexecAsRootWithMounts(t) {
		return
	}
	tmpfsOver(t, "/var/lib", "/var/cache")
	runner := buildRunner(t)
	if err := os.MkdirAll("/var/cache/victim", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("/var/lib/foo", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/var/cache/victim", "/var/lib/foo/sub"); err != nil {
		t.Fatal(err)
	}
	dirs := []ServiceDir{{Path: "/var/lib/foo/sub/x", Base: "/var/lib", Mode: 0o755, Kind: "state"}}
	// PID 1 refuses it first now (ensureServiceDirs); the runner's own
	// refusal is the second line, for a link swapped in after that
	// check (cmd/slinit-runner's TestServiceDirBoundByDescriptor).
	_, ch, err := StartProcess(ExecParams{
		RunnerPath: runner, ProtectSystem: "strict", ServiceDirs: dirs, Cloneflags: syscall.CLONE_NEWNS,
		Command: []string{"/bin/sh", "-c", `echo x > /var/cache/victim/x/f`},
	})
	if err == nil {
		<-ch
	}
	if _, serr := os.Stat("/var/cache/victim/x/f"); serr == nil {
		t.Fatal("the service wrote through the symlink below its base, outside its own directory")
	}
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("err = %v; want the start refused for the symbolic link", err)
	}
	if _, serr := os.Stat("/var/cache/victim/x"); serr == nil {
		t.Error("PID 1 created a directory at the link's target")
	}
}
