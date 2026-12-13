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
	t.Cleanup(func() {
		unmountProcPath, unmountFunc, mountFunc, inContainerFunc = origProc, origUmount, origMount, origCont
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

// A / on a network file system is not remounted: there is nothing to
// keep clean and the call can wait on the server.
func TestUnmountAllDoesNotRemountANetworkRoot(t *testing.T) {
	r := newUmountRig(t, "/dev/sda1 / ext4 rw 0 0\n", nil)
	unmountAll(logging.New(logging.LevelError))
	if got, want := r.got(), []string{"ro:/"}; !reflect.DeepEqual(got, want) {
		t.Errorf("local /: calls %v, want %v", got, want)
	}

	r = newUmountRig(t, "srv:/root / nfs4 rw 0 0\n", nil)
	unmountAll(logging.New(logging.LevelError))
	if got := r.got(); len(got) != 0 {
		t.Errorf("NFS /: calls %v, want none", got)
	}

	// What is on top decides: an NFS root mounted over the initramfs's.
	r = newUmountRig(t, "rootfs / rootfs rw 0 0\nsrv:/root / nfs rw 0 0\n", nil)
	unmountAll(logging.New(logging.LevelError))
	if got := r.got(); len(got) != 0 {
		t.Errorf("NFS over rootfs at /: calls %v, want none", got)
	}
}

// The same for a /usr that is kept: each of the two is judged by its own
// type.
func TestUnmountAllDoesNotRemountANetworkUsr(t *testing.T) {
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
	want := []string{"umount:/mnt:force", "umount:/mnt:detach", "umount:/mnt:none", "ro:/"}
	if got := r.got(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}
}

// In a container the remounts are left out, the final one and the one
// for a mount that could not even be detached: they act on the
// superblock, which a bind mount shares with the host.
func TestNoReadOnlyRemountInAContainer(t *testing.T) {
	r := newUmountRig(t, "/dev/sda1 / ext4 rw 0 0\n/dev/sda2 /data ext4 rw 0 0\n",
		map[string]bool{"/data": true})
	inContainerFunc = func() bool { return true }
	unmountAll(logging.New(logging.LevelError))
	want := []string{"umount:/data:none", "umount:/data:detach"}
	if got := r.got(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}

	// The detach fails as well: still no remount.
	r = newUmountRig(t, "/dev/sda1 / ext4 rw 0 0\n/dev/sda2 /data ext4 rw 0 0\n", nil)
	inContainerFunc = func() bool { return true }
	inner := unmountFunc
	unmountFunc = func(target string, flags int) error {
		inner(target, flags)
		return syscall.EBUSY
	}
	unmountAll(logging.New(logging.LevelError))
	if got := r.got(); !reflect.DeepEqual(got, want) {
		t.Errorf("detach refused: calls %v, want %v", got, want)
	}
}

// The final remount waits no longer than a per-mount unmount does: a
// root on a device the network carried must not hold PID 1 in mount(2)
// for good, one step before the reboot.
func TestFinalRemountIsBounded(t *testing.T) {
	r := newUmountRig(t, "/dev/sda1 / ext4 rw 0 0\n", nil)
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
	if got, want := r.got(), []string{"ro:/"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls %v, want %v", got, want)
	}
	if n := strings.Count(out.String(), "timed out"); n != 1 {
		t.Errorf("%d timeouts logged, want 1: %q", n, out.String())
	}
}
