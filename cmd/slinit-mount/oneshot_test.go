package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/nstest"
)

// tools takes the place of mount(8) and the others, and keeps what they
// would have been run with. busybox says whose they are.
func tools(t *testing.T, busybox bool) *[][]string {
	t.Helper()
	var ran [][]string
	run := func(argv []string) error {
		ran = append(ran, slices.Clone(argv))
		return nil
	}
	oldExec, oldRun, oldBox, oldOpt, oldStop := execTool, runTool, fromBusybox, optionSupported, shuttingDown
	oldSwaps, oldUdev, oldPoll := swapsPath, udevRunDir, devicePoll
	t.Cleanup(func() {
		execTool, runTool, fromBusybox, optionSupported, shuttingDown = oldExec, oldRun, oldBox, oldOpt, oldStop
		swapsPath, udevRunDir, devicePoll = oldSwaps, oldUdev, oldPoll
	})
	execTool, runTool = run, run
	fromBusybox = func(string) bool { return busybox }
	optionSupported = func(_, o string) bool { return o == "has" }
	shuttingDown = func() (bool, error) { return false, nil }
	swapsPath, udevRunDir, devicePoll = filepath.Join(t.TempDir(), "swaps"), t.TempDir(), time.Millisecond
	return &ran
}

// stderrOf is what f writes to standard error.
func stderrOf(t *testing.T, f func()) string {
	t.Helper()
	w, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()
	f()
	b, err := os.ReadFile(w.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMountCommand(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	where := filepath.Join(dir, "a/b")
	for _, tc := range []struct {
		name    string
		busybox bool
		args    []string
		want    string
	}{
		{"plain", false, []string{"tmpfs", where}, "mount -- tmpfs " + where},
		{"all", false, []string{"-s", "-w", "-t", "tmpfs", "-o", "ro,nofail,noauto,size=1m", "-m", "1700", "--", "tmpfs", where},
			"mount -s -w -t tmpfs -o ro,size=1m -- tmpfs " + where},
		{"busybox has no -s", true, []string{"-s", "tmpfs", where}, "mount -- tmpfs " + where},
		{"graceful", false, []string{"-t", "tmpfs", "-o", "x-systemd.graceful-option=has,x-systemd.graceful-option=not,rw", "tmpfs", where},
			"mount -t tmpfs -o rw,has -- tmpfs " + where},
		{"remount", false, []string{"--remount", "-o", "ro", "tmpfs", where}, "mount -o remount,ro -- tmpfs " + where},
		{"remount alone", false, []string{"--remount", "tmpfs", where}, "mount -o remount -- tmpfs " + where},
	} {
		ran := tools(t, tc.busybox)
		if err, ok := oneshot(append([]string{"mount"}, tc.args...)); err != nil || !ok {
			t.Errorf("%s: %v, %v", tc.name, err, ok)
		}
		if len(*ran) != 1 || strings.Join((*ran)[0], " ") != tc.want {
			t.Errorf("%s: ran %q, want %q", tc.name, *ran, tc.want)
		}
	}
	// Made by the first, with the parent 0755 and its own -m's mode later.
	if fi, err := os.Stat(where); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("the mount point: %v, %v", fi, err)
	}

	// Mounted there already: nothing to do.
	ran := tools(t, false)
	if err := cmdMount([]string{"x", "/proc"}); err != nil || len(*ran) != 0 {
		t.Errorf("on /proc: %v, ran %q", err, *ran)
	}
	// A link on the way would leave the mount under another path.
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "a"), link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{link, link + "/x"} {
		if err := cmdMount([]string{"tmpfs", p}); err == nil || !strings.Contains(err.Error(), "not canonical") {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, args := range [][]string{{"tmpfs"}, {"tmpfs", "rel"}, {"-m", "9", "a", "/b"}, {"-x", "a", "/b"}, {"a", "/b", "-t"}} {
		if err := cmdMount(args); err == nil {
			t.Errorf("mount %q taken", args)
		}
	}
	if len(*ran) != 0 {
		t.Errorf("ran %q", *ran)
	}
}

// A bind mount has its source made, or a file to be mounted on.
func TestMountPointOfABind(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tools(t, false)
	src, file := filepath.Join(dir, "src"), filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdMount([]string{"-o", "bind", src, filepath.Join(dir, "on-dir")}); err != nil {
		t.Error(err)
	}
	if err := cmdMount([]string{"-t", "none", "-o", "ro,bind", file, filepath.Join(dir, "on-file")}); err != nil {
		t.Error(err)
	}
	for name, isDir := range map[string]bool{"src": true, "on-dir": true, "on-file": false} {
		if fi, err := os.Stat(filepath.Join(dir, name)); err != nil || fi.IsDir() != isDir {
			t.Errorf("%s: %v, %v", name, fi, err)
		}
	}
}

func TestWaitForTheDevice(t *testing.T) {
	ran := tools(t, false)
	where := filepath.Join(t.TempDir(), "m")
	err := cmdMount([]string{"--device-timeout", "0", "/dev/slinit-none", where})
	if err != nil || len(*ran) != 1 {
		t.Errorf("no wait asked for: %v, ran %q", err, *ran)
	}
	if err := waitDevice("/dev/slinit-none", false, 5*time.Millisecond); err == nil || !strings.Contains(err.Error(), "no such device") {
		t.Errorf("a device that never comes: %v", err)
	}
	if err := waitDevice("LABEL=slinit-none", false, 5*time.Millisecond); err == nil {
		t.Error("a label no device has was found")
	}
	for _, what := range []string{"/dev/null", "tmpfs", "server:/x", "//s/x", "/img", "pool/data"} {
		if err := waitDevice(what, false, time.Hour); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	// Nobody makes the links then, and mount(8) finds the label itself.
	udevRunDir = filepath.Join(t.TempDir(), "none")
	if err := waitDevice("LABEL=slinit-none", false, time.Hour); err != nil {
		t.Errorf("without udev: %v", err)
	}
}

func TestSwapCommands(t *testing.T) {
	file := filepath.Join(t.TempDir(), "swap file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		busybox bool
		want    string
	}{{false, "swapon --fixpgsz -o discard=once,pri=5 -- "}, {true, "swapon -donce -p 5 -- "}} {
		ran := tools(t, tc.busybox)
		if err := cmdSwapon([]string{"-o", "discard=once,pri=5", file}); err != nil {
			t.Error(err)
		}
		if len(*ran) != 1 || strings.Join((*ran)[0], " ") != tc.want+file {
			t.Errorf("busybox %v: ran %q, want %q", tc.busybox, *ran, tc.want+file)
		}
	}
	// Not in use: nothing to give back. In use: nothing to start.
	ran := tools(t, false)
	if err := cmdSwapoff([]string{file}); err != nil || len(*ran) != 0 {
		t.Errorf("%v, ran %q", err, *ran)
	}
	on := "Filename\t\t\t\tType\t\tSize\t\tUsed\t\tPriority\n" + strings.ReplaceAll(file, " ", `\040`) + " file 4 0 5\n"
	if err := os.WriteFile(swapsPath, []byte(on), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdSwapon([]string{file}); err != nil || len(*ran) != 0 {
		t.Errorf("%v, ran %q", err, *ran)
	}
	shuttingDown = func() (bool, error) { return true, nil }
	said := stderrOf(t, func() {
		if err := cmdSwapoff([]string{file}); err != nil || len(*ran) != 0 {
			t.Errorf("at shutdown: %v, ran %q", err, *ran)
		}
	})
	if !strings.Contains(said, file+" is left in use as swap: slinit's boot service is not up") {
		t.Errorf("at shutdown: said %q", said)
	}
	shuttingDown = func() (bool, error) { return false, errors.New("no answer") }
	if err := cmdSwapoff([]string{file}); err == nil || len(*ran) != 0 {
		t.Errorf("without an answer: %v, ran %q", err, *ran)
	}
	shuttingDown = func() (bool, error) { return false, nil }
	if err := cmdSwapoff([]string{file}); err != nil || len(*ran) != 1 {
		t.Errorf("%v, ran %q", err, *ran)
	}
}

// The mounts are real, in a namespace of the test's own.
func TestUmountCommand(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("only in a mount namespace of the test's own")
	}
	where, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ran := tools(t, false)
	if err := cmdUmount([]string{where}); err != nil || len(*ran) != 0 {
		t.Errorf("nothing mounted: %v, ran %q", err, *ran)
	}
	for range 2 {
		if err := unix.Mount("tmpfs", where, "tmpfs", 0, "size=64k"); err != nil {
			t.Skipf("no tmpfs mount here: %v", err)
		}
	}
	shuttingDown = func() (bool, error) { return true, nil }
	said := stderrOf(t, func() {
		if err := cmdUmount([]string{where}); err != nil || len(*ran) != 0 {
			t.Errorf("at shutdown: %v, ran %q", err, *ran)
		}
	})
	if !strings.Contains(said, where+" is left mounted: slinit's boot service is not up") {
		t.Errorf("at shutdown: said %q", said)
	}
	shuttingDown = func() (bool, error) { return false, errors.New("no answer") }
	if err := cmdUmount([]string{where}); err == nil || !strings.Contains(err.Error(), where+" is left mounted: no answer") || len(*ran) != 0 {
		t.Errorf("without an answer: %v, ran %q", err, *ran)
	}
	shuttingDown = func() (bool, error) { return false, nil }
	failed := errors.New("busy")
	runTool = func([]string) error { return failed }
	if err := cmdUmount([]string{where}); !errors.Is(err, failed) {
		t.Errorf("umount(8) failed: %v", err)
	}
	n := 0
	runTool = func(argv []string) error {
		n++
		if got := strings.Join(argv, " "); got != "umount -c -l -f -- "+where {
			t.Errorf("ran %q", got)
		}
		return unix.Unmount(where, 0)
	}
	if err := cmdUmount([]string{"-f", "-l", where}); err != nil || n != 2 {
		t.Errorf("%v after %d unmounts, want 2", err, n)
	}
	if on, err := mountedOn(where); on != nil || err != nil {
		t.Errorf("left: %v, %v", on, err)
	}
}

func TestAutomountArguments(t *testing.T) {
	o, err := parseAutomount(strings.Fields("-t ext4 -o ro -s -w -m 0700 --mount-mode 0750 --idle 90 --mount-timeout 30 --device-timeout 9 --ready-fd 3 -- LABEL=x /srv/x/"))
	if err != nil {
		t.Fatal(err)
	}
	u := o.unit
	if u.Where != "/srv/x" || u.What != "LABEL=x" || u.Timeout != 90*time.Second || u.DirMode != 0o700 || u.CommandTimeout != 30*time.Second ||
		o.expire != 30 || o.readyFD != 3 {
		t.Errorf("%+v, %+v", o, u)
	}
	if got, want := strings.Join(u.Command, " "), "/proc/self/exe mount -s -w -t ext4 -o ro -m 0750 --device-timeout 9 -- LABEL=x /srv/x"; got != want {
		t.Errorf("command %q, want %q", got, want)
	}
	if o, err = parseAutomount([]string{"tmpfs", "/srv/x"}); err != nil || o.expire != 1 || o.readyFD != -1 || o.unit.Timeout != 0 || o.unit.CommandTimeout != 0 {
		t.Errorf("%+v, %v", o, err)
	}
	for _, args := range []string{"tmpfs", "tmpfs /", "tmpfs rel", "--idle x tmpfs /a", "-m 8 tmpfs /a", "--idle"} {
		if _, err := parseAutomount(strings.Fields(args)); err == nil {
			t.Errorf("automount %s taken", args)
		}
	}
	// /proc is a mount point here.
	if err := (&automountOptions{unit: u}).claimMountPoint(); err != nil {
		t.Errorf("a free mount point: %v", err)
	}
	u.Where = "/proc"
	if err := (&automountOptions{unit: u}).claimMountPoint(); err == nil {
		t.Error("/proc taken for a free mount point")
	}
}

func TestAutomountSaysReady(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	fd, err := unix.Dup(int(w.Fd()))
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := (&automountOptions{readyFD: fd}).ready(); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 2)
	if n, err := r.Read(b); err != nil || string(b[:n]) != "\n" {
		t.Errorf("read %q, %v", b[:n], err)
	}
}
