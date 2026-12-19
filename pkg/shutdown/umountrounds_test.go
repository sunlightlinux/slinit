package shutdown

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
	"golang.org/x/sys/unix"
)

// fakeMachine is a mount table that changes as the pass works on it, with
// the kernel's rules: a mount is busy while another one is below it, a
// loop device has its image on it or a swap file is on it, and a path
// reaches only the last mount made there.
type fakeMachine struct {
	t      *testing.T
	mounts []mountEntry
	loops  map[string]fakeLoop // "loop0" -> its image
	swaps  []string
	calls  []string
}

type fakeLoop struct {
	on        string // the mount the image is on
	autoclear bool
}

func newFakeMachine(t *testing.T, mounts ...mountEntry) *fakeMachine {
	t.Helper()
	m := &fakeMachine{t: t, mounts: mounts, loops: map[string]fakeLoop{}}
	origProc, origUmount, origMount := unmountProcPath, unmountFunc, mountFunc
	origSwaps, origSwapoff := swapsProcPath, swapoffFunc
	origBlock, origLoop := sysBlockPath, loopDetachFunc
	t.Cleanup(func() {
		unmountProcPath, unmountFunc, mountFunc = origProc, origUmount, origMount
		swapsProcPath, swapoffFunc = origSwaps, origSwapoff
		sysBlockPath, loopDetachFunc = origBlock, origLoop
	})
	dir := t.TempDir()
	unmountProcPath = filepath.Join(dir, "mounts")
	swapsProcPath = filepath.Join(dir, "swaps")
	sysBlockPath = filepath.Join(dir, "block")
	unmountFunc, mountFunc = m.umount, m.mount
	swapoffFunc, loopDetachFunc = m.swapoff, m.loopDetach
	return m
}

// write puts the state where the pass reads it.
func (m *fakeMachine) write() {
	var b strings.Builder
	for _, e := range m.mounts {
		fmt.Fprintf(&b, "%s %s %s rw 0 0\n", e.source, e.target, e.fstype)
	}
	sw := "Filename Type Size Used Priority\n"
	for _, s := range m.swaps {
		sw += s + " file 8 8 -2\n"
	}
	if err := os.WriteFile(unmountProcPath, []byte(b.String()), 0o644); err != nil {
		m.t.Error(err)
	}
	if err := os.WriteFile(swapsProcPath, []byte(sw), 0o644); err != nil {
		m.t.Error(err)
	}
	_ = os.RemoveAll(sysBlockPath)
	for name, l := range m.loops {
		dir := filepath.Join(sysBlockPath, name, "loop")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			m.t.Error(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "backing_file"), []byte(l.on+"/image\n"), 0o644); err != nil {
			m.t.Error(err)
		}
	}
}

// top is the index of the mount a path reaches, -1 when there is none or
// a later mount above the path hides it.
func (m *fakeMachine) top(target string) int {
	for i := len(m.mounts) - 1; i >= 0; i-- {
		e := m.mounts[i]
		if e.target == target {
			return i
		}
		if strings.HasPrefix(target, e.target+"/") {
			return -1
		}
	}
	return -1
}

func (m *fakeMachine) inUse(i int) bool {
	e := m.mounts[i]
	for _, o := range m.mounts[i+1:] {
		if strings.HasPrefix(o.target, e.target+"/") {
			return true
		}
	}
	return m.openForWriting(e.target)
}

func (m *fakeMachine) openForWriting(target string) bool {
	for _, l := range m.loops {
		if l.on == target {
			return true
		}
	}
	return slices.ContainsFunc(m.swaps, func(s string) bool { return filepath.Dir(s) == target })
}

func (m *fakeMachine) umount(target string, flags int) error {
	i := m.top(target)
	if i < 0 {
		return syscall.EINVAL
	}
	if flags&unix.MNT_DETACH != 0 {
		m.calls = append(m.calls, "detach "+target)
	} else if m.inUse(i) {
		return syscall.EBUSY
	} else {
		m.calls = append(m.calls, "umount "+target)
	}
	if name, ok := strings.CutPrefix(m.mounts[i].source, "/dev/"); ok && m.loops[name].autoclear {
		delete(m.loops, name)
	}
	m.mounts = slices.Delete(slices.Clone(m.mounts), i, i+1)
	m.write()
	return nil
}

func (m *fakeMachine) mount(_, target, _ string, _ uintptr, _ string) error {
	if m.openForWriting(target) {
		return syscall.EBUSY
	}
	m.calls = append(m.calls, "ro "+target)
	return nil
}

func (m *fakeMachine) swapoff(dev string) error {
	m.calls = append(m.calls, "swapoff "+dev)
	m.swaps = slices.DeleteFunc(slices.Clone(m.swaps), func(s string) bool { return s == dev })
	m.write()
	return nil
}

func (m *fakeMachine) loopDetach(dev string) error {
	name := strings.TrimPrefix(dev, "/dev/")
	l, ok := m.loops[name]
	if !ok {
		return syscall.ENXIO
	}
	if slices.ContainsFunc(m.mounts, func(e mountEntry) bool { return e.source == dev }) {
		l.autoclear = true
		m.loops[name] = l
		return nil
	}
	m.calls = append(m.calls, "losetup -d "+name)
	delete(m.loops, name)
	m.write()
	return nil
}

func (m *fakeMachine) run() string {
	m.write()
	var out strings.Builder
	l := logging.New(logging.LevelWarn)
	l.SetOutput(&out)
	unmountAll(l)
	return out.String()
}

func (m *fakeMachine) wantCalls(want ...string) {
	m.t.Helper()
	if !reflect.DeepEqual(m.calls, want) {
		m.t.Errorf("calls\n %q, want\n %q", m.calls, want)
	}
}

func ext4(dev, target string) mountEntry {
	return mountEntry{source: dev, target: target, fstype: "ext4"}
}

// The image of a mounted loop device is on /data: that one is met first,
// the path being longer, and was detached writable as busy, though it
// unmounts cleanly once the loop mount is gone.
func TestUnmountAllComesBackForTheFilesystemUnderALoopMount(t *testing.T) {
	for _, autoclear := range []bool{true, false} {
		m := newFakeMachine(t, ext4("/dev/sda1", "/"), ext4("/dev/sda2", "/data"), ext4("/dev/loop0", "/mnt"))
		m.loops["loop0"] = fakeLoop{on: "/data", autoclear: autoclear}
		if out := m.run(); out != "" {
			t.Errorf("autoclear %v: warned: %s", autoclear, out)
		}
		want := []string{"umount /mnt", "umount /data", "ro /"}
		if !autoclear {
			want = slices.Insert(want, 1, "losetup -d loop0")
		}
		m.wantCalls(want...)
	}
}

// A loop device nobody mounted, with its image on /, kept / writable.
func TestUnmountAllDetachesALoopDeviceOnRoot(t *testing.T) {
	m := newFakeMachine(t, ext4("/dev/sda1", "/"))
	m.loops["loop3"] = fakeLoop{on: "/"}
	if out := m.run(); out != "" {
		t.Errorf("warned: %s", out)
	}
	m.wantCalls("losetup -d loop3", "ro /")
}

// A mount hidden by a later one on its parent was taken for one already
// gone (EINVAL), and stayed mounted writable when the later one came off.
func TestUnmountAllReachesAHiddenMount(t *testing.T) {
	m := newFakeMachine(t, ext4("/dev/sda1", "/"), ext4("/dev/sda2", "/mnt/a"), ext4("/dev/sda3", "/mnt"))
	m.run()
	m.wantCalls("umount /mnt", "umount /mnt/a", "ro /")
}

// Swap goes off after the tmpfs mounts are gone, not before: what they
// have in swap had to fit in memory, and where it did not the kernel,
// with nothing left to kill, panicked in the middle of the shutdown. The
// mount a swap file is on comes off after it.
func TestUnmountAllDisablesSwapOnceTheTmpfsIsGone(t *testing.T) {
	m := newFakeMachine(t, ext4("/dev/sda1", "/"), ext4("/dev/sda2", "/data"),
		mountEntry{source: "tmpfs", target: "/tmp", fstype: "tmpfs"})
	m.swaps = []string{"/data/swapfile"}
	m.run()
	m.wantCalls("umount /tmp", "swapoff /data/swapfile", "umount /data", "ro /")
}

// The same through Execute, which had the swapoff before the unmount
// pass: every seam on the way is a fake, and the hook leaves the
// unmounting to slinit.
func TestExecuteDisablesSwapAfterTheUnmountRound(t *testing.T) {
	origGetpid, origKill, origSync, origReboot := getpidFunc, killFunc, syncFunc, rebootFunc
	origHook, origLogout, origLogShut, origGrace := runHookFunc, logoutAllUsersFunc, logShutdownFunc, killGracePeriod
	t.Cleanup(func() {
		getpidFunc, killFunc, syncFunc, rebootFunc = origGetpid, origKill, origSync, origReboot
		runHookFunc, logoutAllUsersFunc, logShutdownFunc, killGracePeriod = origHook, origLogout, origLogShut, origGrace
	})
	m := newFakeMachine(t, ext4("/dev/sda1", "/"),
		mountEntry{source: "tmpfs", target: "/tmp", fstype: "tmpfs"})
	m.swaps = []string{"/dev/sda9"}
	m.write()

	getpidFunc = func() int { return 1 }
	killFunc = func(int, syscall.Signal) error { return syscall.ESRCH }
	syncFunc = func() {}
	runHookFunc = func(service.ShutdownType, *logging.Logger) bool { return false }
	logoutAllUsersFunc = func() int { return 0 }
	logShutdownFunc = func() bool { return true }
	killGracePeriod = 0
	rebooted := make(chan []string, 1)
	rebootFunc = func(int) error {
		rebooted <- slices.Clone(m.calls)
		select {} // keep Execute from reaching InfiniteHold
	}
	go Execute(service.ShutdownReboot, logging.New(logging.LevelError))

	select {
	case calls := <-rebooted:
		if want := []string{"umount /tmp", "swapoff /dev/sda9", "ro /"}; !reflect.DeepEqual(calls, want) {
			t.Errorf("calls %q, want %q", calls, want)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Execute never reached the reboot syscall")
	}
}

// In a PID namespace of its own, or in a container, /sys shows the
// host's loop devices: they are left alone.
func TestUnmountAllLeavesTheHostsLoops(t *testing.T) {
	origOwns, origCont := ownsMachineFunc, inContainerFunc
	t.Cleanup(func() { ownsMachineFunc, inContainerFunc = origOwns, origCont })
	for _, c := range []struct{ owns, container bool }{{false, false}, {true, true}} {
		ownsMachineFunc = func() bool { return c.owns }
		inContainerFunc = func() bool { return c.container }
		m := newFakeMachine(t, ext4("/dev/sda2", "/data"))
		m.loops["loop0"] = fakeLoop{on: "/elsewhere"}
		m.run()
		want := []string{"umount /data", "ro /"}
		if c.container {
			want = want[:1] // nor is / remounted there
		}
		m.wantCalls(want...)
	}
}

func TestIsInitialPIDNS(t *testing.T) {
	dir := t.TempDir()
	for name, want := range map[string]bool{"pid:[4026531836]": true, "pid:[4026532999]": false} {
		link := filepath.Join(dir, name)
		if err := os.Symlink(name, link); err != nil {
			t.Fatal(err)
		}
		if got := isInitialPIDNS(link); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	if !isInitialPIDNS(filepath.Join(dir, "none")) {
		t.Error("a kernel without PID namespaces is not taken for the machine's")
	}
}

// A mount really in use ends the rounds: it is detached, and the mount
// above it then comes off cleanly.
func TestUnmountAllParentOfABusyMount(t *testing.T) {
	m := newFakeMachine(t, ext4("/dev/sda2", "/srv"), ext4("/dev/sda3", "/srv/db"))
	m.swaps = []string{"/srv/db/swapfile"}
	swapoffFunc = func(string) error { return syscall.ENOMEM }
	m.run()
	m.wantCalls("detach /srv/db", "umount /srv", "ro /")
}

// A loop device whose image is on a dead server holds only itself up.
func TestDetachLoopsIsBounded(t *testing.T) {
	m := newFakeMachine(t)
	m.loops["loop0"] = fakeLoop{on: "/nfs"}
	m.loops["loop1"] = fakeLoop{on: "/"}
	m.write()
	release := make(chan struct{})
	origTimeout := umountTimeout
	t.Cleanup(func() { close(release); umountTimeout = origTimeout })
	umountTimeout = 50 * time.Millisecond
	inner := loopDetachFunc
	loopDetachFunc = func(dev string) error {
		if dev == "/dev/loop0" {
			<-release
			return nil
		}
		return inner(dev)
	}
	done := make(chan bool, 1)
	go func() { done <- detachLoops(logging.New(logging.LevelError + 1)) }()
	select {
	case freed := <-done:
		if !freed {
			t.Error("loop1 was not reported detached")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a stuck loop device holds the shutdown")
	}
}

// A table that cannot be read in a later round does not make the pass
// forget what the round before found in use.
func TestUnmountAllKeepsTheBusyListWhenTheTableGoesAway(t *testing.T) {
	m := newFakeMachine(t, ext4("/dev/sda1", "/"), ext4("/dev/sda2", "/a"), ext4("/dev/sda3", "/bb"))
	m.swaps = []string{"/bb/swapfile"}
	swapoffFunc = func(string) error { return syscall.ENOMEM }
	inner := unmountFunc
	unmountFunc = func(target string, flags int) error {
		err := inner(target, flags)
		if target == "/a" && err == nil {
			os.Remove(unmountProcPath)
		}
		return err
	}
	m.run()
	m.wantCalls("umount /a", "detach /bb", "ro /")
}
