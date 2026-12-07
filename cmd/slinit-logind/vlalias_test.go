package main

import (
	"os"
	"path/filepath"
	"testing"
)

// systemd-logind-varlink.socket's Symlinks= puts io.systemd.Shutdown
// beside io.systemd.Login (and in /run/varlink/registry, which slinit
// does not manage): a client that connects to the Shutdown path gets the
// daemon, not ENOENT. Removed on close, only if still ours.
func TestVarlinkShutdownAlias(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "systemd")
	sock := filepath.Join(dir, "io.systemd.Login")
	alias := filepath.Join(dir, "io.systemd.Shutdown")
	orig := varlinkSocketPath
	varlinkSocketPath = sock
	t.Cleanup(func() { varlinkSocketPath = orig })

	vl, err := (&manager{}).startVarlink()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(alias); err != nil || got != sock {
		t.Fatalf("alias: %q %v, want a symlink to %s", got, err, sock)
	}
	v := vlDial(t, alias)
	if _, e := v.call("io.systemd.service.Ping", nil); e != "" {
		t.Errorf("Ping through the alias: %s", e)
	}
	v.c.Close()
	vl.close()
	vl.wg.Wait()
	if _, err := os.Lstat(alias); !os.IsNotExist(err) {
		t.Errorf("alias left after close: %v", err)
	}
}

// What is at the alias path and is not our symlink is left alone, at
// start and at close.
func TestVarlinkShutdownAliasLeavesOthers(t *testing.T) {
	for name, make := range map[string]func(p string) error{
		"file":          func(p string) error { return os.WriteFile(p, []byte("x"), 0o644) },
		"other symlink": func(p string) error { return os.Symlink("/etc/passwd", p) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "systemd")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			sock := filepath.Join(dir, "io.systemd.Login")
			alias := filepath.Join(dir, "io.systemd.Shutdown")
			if err := make(alias); err != nil {
				t.Fatal(err)
			}
			before, _ := os.Lstat(alias)
			orig := varlinkSocketPath
			varlinkSocketPath = sock
			t.Cleanup(func() { varlinkSocketPath = orig })
			vl, err := (&manager{}).startVarlink()
			if err != nil {
				t.Fatalf("the socket must still be served: %v", err)
			}
			vl.close()
			vl.wg.Wait()
			after, err := os.Lstat(alias)
			if err != nil || after.Mode() != before.Mode() || !os.SameFile(before, after) {
				t.Errorf("%s at the alias path changed: %v", name, err)
			}
		})
	}
}

// An alias replaced after start (by an administrator) is not removed on
// close: only a symlink still pointing at the socket is.
func TestVarlinkShutdownAliasReplacedKept(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "systemd")
	sock := filepath.Join(dir, "io.systemd.Login")
	alias := filepath.Join(dir, "io.systemd.Shutdown")
	orig := varlinkSocketPath
	varlinkSocketPath = sock
	t.Cleanup(func() { varlinkSocketPath = orig })
	vl, err := (&manager{}).startVarlink()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/elsewhere", alias); err != nil {
		t.Fatal(err)
	}
	vl.close()
	vl.wg.Wait()
	if got, err := os.Readlink(alias); err != nil || got != "/elsewhere" {
		t.Errorf("replaced alias: %q %v", got, err)
	}
}
