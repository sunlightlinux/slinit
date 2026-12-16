package process

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestSetPrivateUsersMaps(t *testing.T) {
	m := func(ids ...int) (maps []syscall.SysProcIDMap) {
		for _, id := range ids {
			maps = append(maps, syscall.SysProcIDMap{ContainerID: id, HostID: id, Size: 1})
		}
		return maps
	}
	all := []syscall.SysProcIDMap{{Size: 65536}}
	for _, c := range []struct {
		name      string
		p         ExecParams
		uid, gid  int
		uids      []syscall.SysProcIDMap
		gids      []syscall.SysProcIDMap
		setgroups bool
	}{
		{"root service", ExecParams{PrivateUsers: "self"}, 0, 0, m(0), m(0), true},
		{"run-as", ExecParams{PrivateUsers: "self", RunAsUID: 81, RunAsGID: 82, SupplementaryGIDs: []uint32{10, 82, 0, 10}},
			0, 0, m(0, 81), m(0, 82, 10), true},
		{"identity", ExecParams{PrivateUsers: "identity", RunAsUID: 81, RunAsGID: 82}, 0, 0, all, all, true},
		{"user instance", ExecParams{PrivateUsers: "self"}, 1000, 1001, m(1000), m(1001), false},
	} {
		attr := &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS}
		if err := setPrivateUsers(attr, &c.p, c.uid, c.gid); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if attr.Cloneflags != syscall.CLONE_NEWNS|syscall.CLONE_NEWUSER {
			t.Errorf("%s: clone flags %#x", c.name, attr.Cloneflags)
		}
		if !reflect.DeepEqual(attr.UidMappings, c.uids) || !reflect.DeepEqual(attr.GidMappings, c.gids) ||
			attr.GidMappingsEnableSetgroups != c.setgroups {
			t.Errorf("%s: uids %v gids %v setgroups %v; want %v %v %v", c.name,
				attr.UidMappings, attr.GidMappings, attr.GidMappingsEnableSetgroups, c.uids, c.gids, c.setgroups)
		}
	}
	if err := setPrivateUsers(&syscall.SysProcAttr{}, &ExecParams{PrivateUsers: "full"}, 0, 0); err == nil {
		t.Error("an unknown mode was accepted")
	}
}

// runPrivate runs script with p and returns what it wrote to "$OUT".
func runPrivate(t *testing.T, p ExecParams, script string) string {
	t.Helper()
	out, err := os.CreateTemp("/tmp", "slinit-pu-")
	if err != nil {
		t.Fatal(err)
	}
	out.Close()
	defer os.Remove(out.Name())
	if err := os.Chmod(out.Name(), 0o666); err != nil {
		t.Fatal(err)
	}
	p.Command = []string{"/bin/sh", "-c", script}
	p.Env = []string{"OUT=" + out.Name(), "PATH=" + os.Getenv("PATH")}
	_, ch, err := StartProcess(p)
	if err != nil {
		t.Fatalf("StartProcess: %v", err)
	}
	if ex := <-ch; ex.ExecErr != nil {
		t.Fatalf("exec: %v", ex.ExecErr)
	}
	b, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

// private-users = self as root's slinit runs it: root and the service's
// user and groups are themselves, everybody else is nobody, and root's
// capabilities end at the namespace, so a root service cannot read
// another user's file. Directly and through the runner with a sandbox,
// whose mounts and credential drop happen inside the namespace.
func TestPrivateUsersConfines(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("open\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for d := filepath.Dir(secret); strings.HasPrefix(d, os.TempDir()+"/"); d = filepath.Dir(d) {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chown(secret, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	runner := buildRunner(t)
	script := `{ id -u; id -g; stat -c %u ` + secret + `; stat -c %u ` + filepath.Dir(secret) + `; cat ` + secret + ` 2>/dev/null || echo refused; } > "$OUT"`
	sandbox := func(p ExecParams) ExecParams {
		p.RunnerPath, p.Cloneflags = runner, syscall.CLONE_NEWNS|syscall.CLONE_NEWNET
		p.ReadOnlyPaths, p.PrivateDevices, p.NoNewPrivs = []string{"/usr"}, true, true
		p.PrivatePIDs, p.RestrictNamespaces, p.BoundingCapsNone = true, true, p.RunAsUID != 0
		return p
	}
	user := ExecParams{RunAsUID: 81, RunAsGID: 82, SupplementaryGIDs: []uint32{10}}
	for _, c := range []struct {
		name string
		p    ExecParams
		mode string
		want string
	}{
		{"root without it", ExecParams{}, "", "0 0 1000 0 open"},
		{"root", ExecParams{}, "self", "0 0 65534 0 refused"},
		{"root, sandbox", sandbox(ExecParams{}), "self", "0 0 65534 0 refused"},
		{"user", user, "self", "81 82 65534 0 refused"},
		{"user, sandbox", sandbox(user), "self", "81 82 65534 0 refused"},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.p.PrivateUsers = c.mode
			if got := runPrivate(t, c.p, script); got != c.want {
				t.Errorf("uid, gid, owner of a 1000's file, of root's, its content = %q; want %q", got, c.want)
			}
		})
	}
	// The groups the service has, with its supplementary one.
	user.PrivateUsers = "self"
	if got := runPrivate(t, user, `id -G > "$OUT"`); got != "82 10" {
		t.Errorf("groups = %q; want 82 10", got)
	}
	// A control command (stop-command, ...) is confined as the service.
	ctl := ExecParams{PrivateUsers: "self", ControlProcess: true}
	if got := runPrivate(t, ctl, script); got != "0 0 65534 0 refused" {
		t.Errorf("control command: %q", got)
	}
}

// in65536IDs re-runs the calling test as root of a user namespace that
// has the IDs 0 to 65535 in one range, the caller's subordinate ones:
// the kernel maps a range only out of one, and inUserNS has two. env is
// passed on. The test binary is copied out of go test's directory,
// which that root may not enter.
func in65536IDs(t *testing.T, dir string, env ...string) (inside bool) {
	t.Helper()
	if os.Getenv("PROCESS_IN_65536") != "" {
		return true
	}
	if os.Getuid() == 0 {
		var in, out, size int
		b, _ := os.ReadFile("/proc/self/uid_map")
		if _, err := fmt.Sscan(string(b), &in, &out, &size); err != nil || in != 0 || size < 65536 {
			t.Skipf("no range of 65536 ids here: %q", b)
		}
		for _, e := range env {
			k, v, _ := strings.Cut(e, "=")
			t.Setenv(k, v)
		}
		return true
	}
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	maps := []string{}
	for _, f := range []string{"uid", "gid"} {
		b, _ := os.ReadFile("/etc/sub" + f)
		start := ""
		for _, l := range strings.Fields(string(b)) {
			if p := strings.Split(l, ":"); len(p) == 3 && (p[0] == me.Username || p[0] == me.Uid) {
				if n, _ := strconv.Atoi(p[2]); n >= 65536 {
					start = p[1]
				}
			}
		}
		if start == "" {
			t.Skipf("no range of 65536 ids for %s in /etc/sub%s", me.Username, f)
		}
		maps = append(maps, map[string]string{"uid": "--map-users=0:", "gid": "--map-groups=0:"}[f]+start+":65536")
	}
	args := append(append([]string{"--user"}, maps...), "--setuid", "0", "--setgid", "0", "--mount", "--uts")
	if out, err := exec.Command("unshare", append(args, "true")...).CombinedOutput(); err != nil {
		t.Skipf("unshare %v: %v %s", args, err, out)
	}
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "self.test")
	if err := os.WriteFile(bin, self, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("unshare", append(args, bin, "-test.run=^"+t.Name()+"$", "-test.v", "-test.count=1")...)
	cmd.Dir = "/"
	cmd.Env = append(append(os.Environ(), "PROCESS_IN_65536=1", "TMPDIR=/tmp"), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("in the namespace: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "--- SKIP") {
		t.Skipf("in the namespace:\n%s", out)
	}
	return false
}

// private-users = identity: every ID below 65536 is there, root's power
// over their files with it; what goes is the power over the host, here
// to set the host name (to what it is).
func TestPrivateUsersIdentity(t *testing.T) {
	var env []string
	dir := ""
	if os.Getenv("PROCESS_IN_65536") == "" {
		var err error
		if dir, err = os.MkdirTemp("/tmp", "slinit-pui-"); err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(buildRunner(t))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/slinit-runner", b, 0o755); err != nil {
			t.Fatal(err)
		}
		env = []string{"PROCESS_TEST_RUNNER=" + dir + "/slinit-runner"}
	}
	if !in65536IDs(t, dir, env...) {
		return
	}
	if _, err := exec.LookPath("hostname"); err != nil {
		t.Skip("no hostname(1)")
	}
	runner := os.Getenv("PROCESS_TEST_RUNNER")
	f, err := os.CreateTemp("/tmp", "slinit-pui-file-")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	defer os.Remove(f.Name())
	if err := os.Chown(f.Name(), 1000, 1000); err != nil {
		t.Fatal(err)
	}
	script := `{ id -u; id -g; stat -c %u ` + f.Name() + `; head -c0 ` + f.Name() + ` 2>/dev/null && echo open || echo refused
hostname "$(hostname)" 2>/dev/null && echo POWER || echo none; cat /proc/self/uid_map; } > "$OUT"`
	if got := runPrivate(t, ExecParams{}, script); !strings.HasPrefix(got, "0 0 1000 open POWER") {
		t.Fatalf("without private-users: %q", got)
	}
	for _, c := range []struct {
		name string
		p    ExecParams
		want string
	}{
		{"root", ExecParams{}, "0 0 1000 open none 0 0 65536"},
		{"user, sandbox", ExecParams{RunAsUID: 81, RunAsGID: 82, RunnerPath: runner, Cloneflags: syscall.CLONE_NEWNS,
			ReadOnlyPaths: []string{"/usr"}, PrivateDevices: true, PrivatePIDs: true}, "81 82 1000 refused none 0 0 65536"},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.p.PrivateUsers = PrivateUsersIdentity
			if got := runPrivate(t, c.p, script); got != c.want {
				t.Errorf("uid, gid, owner of a 1000's file, its content, hostname(1), uid_map = %q; want %q", got, c.want)
			}
		})
	}
}

// Where the namespace cannot be made the service must not run without
// it: here the limit on user namespaces is zero.
func TestPrivateUsersFailsClosed(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	if err := os.WriteFile("/proc/sys/user/max_user_namespaces", []byte("0"), 0); err != nil {
		t.Skipf("cannot set the limit here: %v", err)
	}
	if exec.Command("unshare", "--user", "true").Run() == nil {
		t.Skip("the limit does not hold here")
	}
	ran := filepath.Join(t.TempDir(), "ran")
	p := ExecParams{Command: []string{"/bin/sh", "-c", "echo > " + ran}, PrivateUsers: "self"}
	_, ch, err := StartProcess(p)
	if err == nil {
		<-ch
		t.Error("the service started without its user namespace")
	} else if !strings.Contains(err.Error(), "max_user_namespaces") {
		t.Errorf("the error does not name the limit: %v", err)
	}
	if _, serr := os.Stat(ran); serr == nil {
		t.Error("the service ran without its user namespace")
	}
}

// A user's own slinit has the right to map its user and no other; the
// service keeps that user, as under systemd --user.
func TestPrivateUsersInUserInstance(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("needs an unprivileged user")
	}
	if exec.Command("unshare", "--user", "true").Run() != nil {
		t.Skip("user namespaces are not permitted here")
	}
	got := runPrivate(t, ExecParams{PrivateUsers: "self"}, `{ id -u; id -g; cat /proc/self/uid_map; } > "$OUT"`)
	want := fmt.Sprintf("%d %d %d %d 1", os.Getuid(), os.Getgid(), os.Getuid(), os.Getuid())
	if got != want {
		t.Errorf("uid, gid, uid_map = %q; want %q", got, want)
	}
}
