package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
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

// A stop that comes while the container is being set up, or before its init
// has its handlers, stops it. The kernel drops a signal the PID 1 of a
// namespace does not catch, and the container came up and stayed.
func TestStopRightAfterStart(t *testing.T) {
	dir := t.TempDir()
	out, code := runInUserns(t, dir, `mkdir -p "$DIR/machines"
for i in 1 2 3 4 5 6 7 8 9 10 11 12; do
	"$NSPAWN" --name "s$i" --boot "$ROOTFS" --machine-dir "$DIR/machines" --init /bin/sh -- -c 'trap "exit 7" TERM; sleep 3 & wait; exit 9' </dev/null &
	P=$!
	until [ -e "$DIR/machines/s$i" ]; do kill -0 $P || break; done
	kill -TERM $P; wait $P; echo "EXIT $?"
done
ls "$DIR/machines" | sed 's/^/LEFT /'
`)
	t.Logf("exit=%d output:\n%s", code, out)
	if n := strings.Count(out, "EXIT 143") + strings.Count(out, "EXIT 7"); n != 12 {
		t.Errorf("%d of 12 containers were stopped", n)
	}
	if strings.Contains(out, "LEFT") {
		t.Error("a registry entry was left")
	}
}

func TestStatusTakes(t *testing.T) {
	const none = "SigPnd:\t0000000000004000\nShdPnd:\t0000000000004000\nSigBlk:\t0000000000000000\nSigIgn:\t0000000000000000\nSigCgt:\t0000000000000000\n"
	for status, want := range map[string]bool{
		none: false,
		"":   true, // cannot be told
		strings.Replace(none, "SigCgt:\t0000000000000000", "SigCgt:\t0000000000004000", 1): true,
		strings.Replace(none, "SigCgt:\t0000000000000000", "SigCgt:\t0000000000000002", 1): false,
		strings.Replace(none, "SigBlk:\t0000000000000000", "SigBlk:\t0000000000004000", 1): true,
		strings.Replace(none, "SigIgn:\t0000000000000000", "SigIgn:\t0000000000004000", 1): true,
	} {
		if got := statusTakes(status, syscall.SIGTERM); got != want {
			t.Errorf("%v for\n%s", got, status)
		}
	}
}

// The entries of /proc are covered whatever the image does to /dev: with
// /tmp or /run a link to it, the tmpfs mounted there hid /dev/null, which
// was then taken for a /proc entry the kernel does not have.
func TestProcMaskedWithLinkedDev(t *testing.T) {
	for _, d := range []string{"tmp", "run"} {
		out, code := runInUserns(t, t.TempDir(), `mkdir -p "$DIR/machines" "$ROOTFS/proc"
ln -s /dev "$ROOTFS/`+d+`"
exec "$NSPAWN" --name lk --boot "$ROOTFS" --machine-dir "$DIR/machines" --init /bin/sh -- -c '
for f in kcore keys kallsyms sysrq-trigger timer_list; do [ -e /proc/$f ] && echo SEEN; [ -c /proc/$f ] || echo "UNMASKED $f"; done' </dev/null
`)
		t.Logf("exit=%d output:\n%s", code, out)
		if !strings.Contains(out, "SEEN") {
			t.Errorf("/%s: the container did not run, or has no /proc", d)
		}
		if strings.Contains(out, "UNMASKED") {
			t.Errorf("/%s linked to /dev: a /proc entry is not covered", d)
		}
	}
}

// /tmp and /run keep every access time, as systemd-nspawn's: with relatime
// an age rule on them takes a file in use for one nobody reads.
func TestContainerTmpfsFlags(t *testing.T) {
	out, code := runInUserns(t, t.TempDir(), `mkdir -p "$DIR/machines"
exec "$NSPAWN" --name fl --boot "$ROOTFS" --machine-dir "$DIR/machines" --init /bin/sh -- -c '
while read -r _ _ _ _ mp opts _; do echo "MNT $mp $opts"; done </proc/self/mountinfo' </dev/null
`)
	t.Logf("exit=%d output:\n%s", code, out)
	for _, mp := range []string{"/tmp", "/run", "/dev/shm"} {
		if !strings.Contains(out, "MNT "+mp+" rw,nosuid,nodev\n") {
			t.Errorf("%s is not mounted rw,nosuid,nodev,strictatime", mp)
		}
	}
}

// The pipe says that the init runs also before anybody has read it.
func TestHungUp(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if hungUp(r) {
		t.Error("hung up with the other end open")
	}
	w.Close()
	if !hungUp(r) {
		t.Error("not hung up with the other end closed")
	}
}

// A signal the init does not catch yet waits for its handler, and one that
// waits does not hold up another the init does catch.
func TestStopWaitsForHandler(t *testing.T) {
	out, code := runInUserns(t, t.TempDir(), `mkdir -p "$DIR/machines"
run() { # NAME INIT SIGNALS
	"$NSPAWN" --name "$1" --boot "$ROOTFS" --machine-dir "$DIR/machines" --init /bin/sh -- -c "$2" </dev/null &
	P=$!
	until [ -e "$ROOTFS/$1" ]; do kill -0 $P || break; sleep 0.01; done
	for s in $3; do kill -$s $P; sleep 0.1; done
	wait $P; echo "$1 $?"
}
run late ': >/late; sleep 0.5; trap "exit 7" TERM; sleep 3 & wait; exit 9' TERM
run behind 'trap "exit 5" INT; : >/behind; sleep 3 & wait; exit 9' "TERM INT"
`)
	t.Logf("exit=%d output:\n%s", code, out)
	for _, want := range []string{"late 7", "behind 5"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q", want)
		}
	}
}
