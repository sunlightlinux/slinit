package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The kernel ends a PID namespace whose init calls reboot(2) as if the
// init had been killed by SIGINT (poweroff, halt) or SIGHUP (reboot). A
// container that powered off was reported as a failure, 130.
func TestExitStatusOfAPoweroff(t *testing.T) {
	for sig, want := range map[string]int{"INT": 0, "HUP": 129, "TERM": 143} {
		err := exec.Command("sh", "-c", "kill -"+sig+" $$").Run()
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("SIG%s: %v", sig, err)
		}
		if got := exitCode(ee); got != want {
			t.Errorf("SIG%s: %d, want %d", sig, got, want)
		}
	}
}

// The init starts with umask 022, whatever the launcher's was.
func TestContainerUmask(t *testing.T) {
	dir := t.TempDir()
	out, code := runInUserns(t, dir, `mkdir -p "$DIR/machines"
umask 077
exec "$NSPAWN" --name um --boot "$ROOTFS" --machine-dir "$DIR/machines" --init /bin/sh -- -c 'umask'
`)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if !strings.HasSuffix(out, "0022") {
		t.Errorf("umask in the container: %s, want 0022", out)
	}
}

// The init keeps none of the launcher's groups, unless the user namespace
// refuses to change them: the launch would fail there.
func TestRootCredential(t *testing.T) {
	p := filepath.Join(t.TempDir(), "setgroups")
	for content, keep := range map[string]bool{"allow\n": false, "deny\n": true} {
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		c := rootCredential(p)
		if c.Uid != 0 || c.Gid != 0 || len(c.Groups) != 0 || c.NoSetGroups != keep {
			t.Errorf("%q: %+v", content, *c)
		}
	}
	if rootCredential(p + ".gone").NoSetGroups {
		t.Error("groups kept without a user namespace")
	}
}

// The same, seen from a container's init, where the subordinate ids of the
// caller allow setgroups(2).
func TestContainerGroups(t *testing.T) {
	if _, err := exec.LookPath("setpriv"); err != nil {
		t.Skip("setpriv not available")
	}
	dir := t.TempDir()
	out, code := runInUsernsWith(t, "-Urm --map-auto", dir, `mkdir -p "$DIR/machines"
exec setpriv --regid 5 --groups 6,7 "$NSPAWN" --name gr --boot "$ROOTFS" --machine-dir "$DIR/machines" --init /bin/sh -- -c 'grep -E "^(Uid|Gid|Groups)" /proc/self/status | tr -s "\\t " " "'
`)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, want := range []string{"Uid: 0 0 0 0\n", "Gid: 0 0 0 0\n", "Groups:"} {
		if !strings.Contains(out+"\n", want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "6 7") {
		t.Errorf("the launcher's groups are in the container:\n%s", out)
	}
}
