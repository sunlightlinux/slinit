package process

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nstest"
)

// nsMap is namespace-user with inside:outside:1000 for users and groups.
func nsMap(inside, outside int) ExecParams {
	m := []syscall.SysProcIDMap{{ContainerID: inside, HostID: outside, Size: 1000}}
	return ExecParams{Cloneflags: syscall.CLONE_NEWUSER, UidMappings: m, GidMappings: m}
}

// openDirs lets every user reach path, below the test's own directories.
func openDirs(t *testing.T, path string) {
	t.Helper()
	for d := path; strings.HasPrefix(d, os.TempDir()+"/"); d = filepath.Dir(d) {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// A service with namespace-user whose map leaves slinit's root out is the
// user the map gives it, never the host's root: directly and through the
// runner, whose mounts need it to be the namespace's root.
func TestUserNamespaceLeavesHostRoot(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	dir := t.TempDir()
	openDirs(t, dir)
	secret := filepath.Join(dir, "secret")
	if err := os.WriteFile(secret, []byte("open\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := buildRunner(t)
	openDirs(t, filepath.Dir(runner))
	// The owner of a file the service makes is who it is on the host.
	drop := filepath.Join(dir, "drop")
	if err := os.Mkdir(drop, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(drop, 0o777); err != nil {
		t.Fatal(err)
	}
	made := filepath.Join(drop, "made")
	script := `{ id -u; id -G; cat ` + secret + ` 2>/dev/null || echo refused; : > ` + made + `; } > "$OUT"`
	runAs := func(p ExecParams) ExecParams { p.RunAsUID, p.RunAsGID = 5, 6; return p }
	sandbox := func(p ExecParams) ExecParams {
		p.RunnerPath, p.NoNewPrivs = runner, true
		p.Cloneflags |= syscall.CLONE_NEWNS
		p.ReadOnlyPaths = []string{"/usr"}
		return p
	}
	for _, c := range []struct {
		name     string
		p        ExecParams
		want     string
		uid, gid uint32
	}{
		{"root", nsMap(0, 1000), "0 0 refused", 1000, 1000},
		{"root, sandbox", sandbox(nsMap(0, 1000)), "0 0 refused", 1000, 1000},
		{"run-as", runAs(nsMap(0, 1000)), "5 6 refused", 1005, 1006},
		{"run-as, sandbox", sandbox(runAs(nsMap(0, 1000))), "5 6 refused", 1005, 1006},
		{"root mapped to itself", nsMap(0, 0), "", 0, 0},
	} {
		if c.uid == 0 { // one ID: the test's namespace may have root's alone
			c.p.UidMappings[0].Size = 1
		}
		t.Run(c.name, func(t *testing.T) {
			os.Remove(made)
			want := c.want
			if want == "" { // slinit's own user, with the groups slinit has
				want = runPrivate(t, ExecParams{}, script)
			}
			if got := runPrivate(t, c.p, script); got != want {
				t.Errorf("uid, groups, content of root's 0600 file = %q; want %q", got, want)
			}
			if uid, gid, _ := ownerOf(t, made); uid != c.uid || gid != c.gid {
				t.Errorf("on the host it is %d:%d; want %d:%d", uid, gid, c.uid, c.gid)
			}
		})
	}

	// A map with neither slinit's root nor a root of its own, and no
	// run-as, names no user the service could be.
	p := nsMap(5, 1000)
	ran := filepath.Join(drop, "ran")
	p.Command = []string{"/bin/sh", "-c", ": > " + ran}
	_, ch, err := StartProcess(p)
	if err == nil {
		<-ch
		t.Error("started with no user of its own")
	} else if !strings.Contains(err.Error(), "namespace-uid-map") {
		t.Errorf("the error does not name the map: %v", err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the service ran")
	}
}

// What slinit makes for a namespace-user service belongs to the user the
// service is on the host, not to the host's user of the same number.
func TestUserNamespaceOwnsItsFiles(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	if nstest.Inside() {
		if err := syscall.Mount("tmpfs", "/run", "tmpfs", 0, ""); err != nil {
			t.Skipf("mount tmpfs on /run: %v", err)
		}
	}
	for _, c := range []struct {
		name     string
		uid, gid uint32
		hostUID  uint32
		hostGID  uint32
	}{
		{"run-as", 5, 6, 1005, 1006},
		{"root", 0, 0, 1000, 1000},
	} {
		t.Run(c.name, func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "state")
			openDirs(t, filepath.Dir(state))
			p := nsMap(0, 1000)
			p.ServiceName = "slinit-test-userns-ids"
			p.RunAsUID, p.RunAsGID = c.uid, c.gid
			p.Credentials = []CredentialSource{{Name: "key", Value: "secret"}}
			p.ServiceDirs = []ServiceDir{{Kind: "state", Path: state, Mode: 0o700}}
			t.Cleanup(func() { _ = CleanupCredentials(p.ServiceName) })
			got := runPrivate(t, p, `{ cat "$CREDENTIALS_DIRECTORY/key"; echo; : > `+state+`/f && echo wrote; } > "$OUT" 2>&1`)
			if got != "secret wrote" {
				t.Errorf("reading its credential and writing its state directory: %q; want %q", got, "secret wrote")
			}
			for _, f := range []string{CredentialsDir(p.ServiceName), filepath.Join(CredentialsDir(p.ServiceName), "key"), state} {
				if uid, gid, _ := ownerOf(t, f); uid != c.hostUID || gid != c.hostGID {
					t.Errorf("%s is %d:%d's; want %d:%d", f, uid, gid, c.hostUID, c.hostGID)
				}
			}
		})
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
