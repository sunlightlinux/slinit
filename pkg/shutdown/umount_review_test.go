package shutdown

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"golang.org/x/sys/unix"
)

// umountRig replaces the mount table and both syscalls, recording the
// calls as "umount:<target>:<flag>" and "ro:<target>".
type umountRig struct {
	mu    sync.Mutex
	calls []string
}

func (r *umountRig) add(s string) {
	r.mu.Lock()
	r.calls = append(r.calls, s)
	r.mu.Unlock()
}

func (r *umountRig) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func newUmountRig(t *testing.T, table string, busy map[string]bool) *umountRig {
	t.Helper()
	r := &umountRig{}
	origProc, origUmount, origMount, origCont := unmountProcPath, unmountFunc, mountFunc, inContainerFunc
	origSwaps, origSwapoff := swapsProcPath, swapoffFunc
	t.Cleanup(func() {
		unmountProcPath, unmountFunc, mountFunc, inContainerFunc = origProc, origUmount, origMount, origCont
		swapsProcPath, swapoffFunc = origSwaps, origSwapoff
	})
	unmountProcPath = filepath.Join(t.TempDir(), "mounts")
	if err := os.WriteFile(unmountProcPath, []byte(table), 0o644); err != nil {
		t.Fatal(err)
	}
	unmountFunc = func(target string, flags int) error {
		r.add("umount:" + target + ":" + flagName(flags))
		if busy[target] && flags != unix.MNT_DETACH {
			return syscall.EBUSY
		}
		return nil
	}
	mountFunc = func(source, target, fstype string, flags uintptr, data string) error {
		if flags == unix.MS_REMOUNT|unix.MS_RDONLY {
			r.add("ro:" + target)
		} else {
			r.add("mount:" + target)
		}
		return nil
	}
	return r
}

// A read that fails part-way keeps the entries before it, and drops the
// line it broke off in: cut inside the type, nfs4 read as a local "nf".
type failingReader struct {
	data string
	done bool
}

func (f *failingReader) Read(p []byte) (int, error) {
	if f.done {
		return 0, errors.New("read failed")
	}
	f.done = true
	return copy(p, f.data), nil
}

func TestParseMountsKeepsWhatItReadBeforeAnError(t *testing.T) {
	entries, err := parseMounts(&failingReader{data: "/dev/sda1 / ext4 rw 0 0\n/dev/sda2 /home ext4 rw 0 0\nsrv:/x /mnt/nfs nf"})
	if err == nil {
		t.Fatal("no error from a reader that failed")
	}
	var targets []string
	for _, e := range entries {
		targets = append(targets, e.target+":"+e.fstype)
	}
	if want := []string{"/:ext4", "/home:ext4"}; !reflect.DeepEqual(targets, want) {
		t.Errorf("entries %v, want %v", targets, want)
	}
}

func TestParseMountsDropsALineWithoutItsNewline(t *testing.T) {
	entries, err := parseMounts(strings.NewReader("/dev/sda2 /home ext4 rw 0 0\nsrv:/x /mnt/nfs nf"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].target != "/home" {
		t.Errorf("entries %+v, want /home only", entries)
	}
}

// A /usr, or a /, on a network file system is not remounted: there is
// nothing to keep clean and the call can wait on the server.
func TestUnmountAllDoesNotRemountNetworkUsrOrRoot(t *testing.T) {
	r := newUmountRig(t, "/dev/sda1 / ext4 rw 0 0\nsrv:/usr /usr nfs4 rw 0 0\n", nil)
	unmountAll(logging.New(logging.LevelError))
	if got, want := r.got(), []string{"ro:/"}; !reflect.DeepEqual(got, want) {
		t.Errorf("local /, NFS /usr: calls %v, want %v", got, want)
	}

	r = newUmountRig(t, "srv:/root / nfs4 rw 0 0\n/dev/sda3 /usr ext4 rw 0 0\n", nil)
	unmountAll(logging.New(logging.LevelError))
	if got, want := r.got(), []string{"ro:/usr"}; !reflect.DeepEqual(got, want) {
		t.Errorf("NFS /, local /usr: calls %v, want %v", got, want)
	}

	// What is on top decides: an NFS root mounted over the initramfs's.
	r = newUmountRig(t, "rootfs / rootfs rw 0 0\nsrv:/root / nfs rw 0 0\n", nil)
	unmountAll(logging.New(logging.LevelError))
	if got := r.got(); len(got) != 0 {
		t.Errorf("NFS over rootfs at /: calls %v, want none", got)
	}
}

// Two mounts on one path: umount(path) acts on the later one, so it is
// the later entry that must be taken first. Taken bottom-first, the NFS
// on top was unmounted without MNT_FORCE and, busy, remounted read-only.
func TestStackedMountsAreTakenTopFirst(t *testing.T) {
	calls := 0
	r := newUmountRig(t, "/dev/sda1 / ext4 rw 0 0\n/dev/sdb1 /mnt ext4 rw 0 0\nsrv:/x /mnt nfs4 rw 0 0\n", nil)
	inner := unmountFunc
	unmountFunc = func(target string, flags int) error {
		calls++
		if calls == 1 && flags != unix.MNT_DETACH {
			inner(target, flags)
			return syscall.EBUSY // the NFS on top is in use
		}
		return inner(target, flags)
	}
	unmountAll(logging.New(logging.LevelError))
	want := []string{"umount:/mnt:force", "umount:/mnt:detach", "ro:/mnt", "umount:/mnt:none", "ro:/"}
	if got := r.got(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}
}

// In a container nothing is taken down: a read-only remount acts on the
// superblock, which a bind mount shares with the host, an unmount
// propagates out of a volume mounted shared, and the swap is the host's.
func TestContainerLeavesMountsAndSwapAlone(t *testing.T) {
	r := newUmountRig(t, "/dev/sda1 / ext4 rw 0 0\n/dev/sda3 /usr ext4 rw 0 0\n/dev/sda2 /data ext4 rw 0 0\n",
		map[string]bool{"/data": true})
	inContainerFunc = func() bool { return true }
	swapsProcPath = filepath.Join(t.TempDir(), "swaps")
	if err := os.WriteFile(swapsProcPath, []byte("Filename Type Size Used Priority\n/dev/sda4 partition 8 8 -2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	swapoffFunc = func(dev string) error { r.add("swapoff:" + dev); return nil }
	unmountAll(logging.New(logging.LevelError))
	if got := r.got(); len(got) != 0 {
		t.Errorf("calls %v, want none", got)
	}
}

// A busy file system whose read-only remount is refused (a file open for
// writing) goes down writable. That is said at a level that is read.
func TestRefusedReadOnlyRemountIsWarnedAbout(t *testing.T) {
	newUmountRig(t, "", map[string]bool{"/data": true})
	mountFunc = func(string, string, string, uintptr, string) error { return syscall.EBUSY }
	var out bytes.Buffer
	logger := logging.New(logging.LevelWarn)
	logger.SetOutput(&out)
	unmountOne(mountEntry{target: "/data", fstype: "ext4"}, logger)
	if !strings.Contains(out.String(), "WARN") || !strings.Contains(out.String(), "/data") ||
		!strings.Contains(out.String(), "read-write") {
		t.Errorf("no warning naming /data: %q", out.String())
	}
}

// The final remounts wait no longer than a per-mount unmount does: a
// root on a device the network carried must not hold PID 1 in mount(2)
// for good, one step before the reboot.
func TestFinalRemountsAreBounded(t *testing.T) {
	r := newUmountRig(t, "/dev/sda1 / ext4 rw 0 0\n/dev/sda3 /usr ext4 rw 0 0\n", nil)
	origTimeout := umountTimeout
	release := make(chan struct{})
	t.Cleanup(func() { close(release); umountTimeout = origTimeout })
	umountTimeout = 50 * time.Millisecond
	mountFunc = func(source, target, fstype string, flags uintptr, data string) error {
		r.add("ro:" + target)
		<-release // the device is gone
		return nil
	}
	var out bytes.Buffer
	logger := logging.New(logging.LevelError)
	logger.SetOutput(&out)
	done := make(chan struct{})
	go func() { unmountAll(logger); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("unmountAll is still in a remount (calls %v)", r.got())
	}
	if got, want := r.got(), []string{"ro:/usr", "ro:/"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}
	if n := strings.Count(out.String(), "timed out"); n != 2 {
		t.Errorf("%d timeouts logged, want 2: %q", n, out.String())
	}
}
