package autofs

import (
	"bytes"
	"io"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// fakeKernel stands in for mount(2), umount(2) and the ioctls that answer
// a request.
type fakeKernel struct {
	mu       sync.Mutex
	unmounts []string
	flags    []int
	answers  map[uint32][]string // token → "ready"/"fail"
	answered chan uint32

	mount  func(target string) error
	umount func(flags int) error
}

func newFakeKernel(t *testing.T) *fakeKernel {
	k := &fakeKernel{answers: map[uint32][]string{}, answered: make(chan uint32, 64)}
	oldMount, oldUmount, oldIoctl := mountFunc, unmountFunc, tokenIoctl
	t.Cleanup(func() { mountFunc, unmountFunc, tokenIoctl = oldMount, oldUmount, oldIoctl })
	mountFunc = func(source, target, fstype, options string) error {
		if k.mount != nil {
			return k.mount(target)
		}
		return nil
	}
	unmountFunc = func(target string, flags int) error {
		k.mu.Lock()
		k.unmounts = append(k.unmounts, target)
		k.flags = append(k.flags, flags)
		k.mu.Unlock()
		if k.umount != nil {
			return k.umount(flags)
		}
		return nil
	}
	tokenIoctl = func(fd int, cmd uintptr, token uint32) error {
		what := "ready"
		if cmd == AUTOFS_IOC_FAIL {
			what = "fail"
		}
		k.mu.Lock()
		k.answers[token] = append(k.answers[token], what)
		k.mu.Unlock()
		k.answered <- token
		return nil
	}
	return k
}

func (k *fakeKernel) answer(token uint32) []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.answers[token])
}

func testMount(t *testing.T, kind string) *AutofsMount {
	dir := t.TempDir()
	return &AutofsMount{
		mountpoint: dir, pipeRD: -1, pipeWR: -1, ioctlFD: 1 << 20,
		unit:    &MountUnit{Name: kind, What: "src", Where: dir, Type: "tmpfs", AutofsType: kind, DirMode: 0o755},
		mounted: map[string]time.Time{},
	}
}

func packet(kind int32, token uint32, name string) *V5Packet {
	p := &V5Packet{ProtoVersion: 5, Type: kind, WaitQueueToken: token}
	copy(p.Name[:], name)
	return p
}

var quiet = NewMountHandler(log.New(io.Discard, "", 0))

// For a direct mount the kernel's name is a hashed pointer and not a path
// (fs/autofs/waitq.c). It was joined to the mount point, which named
// nothing: a direct mount never expired.
func TestDirectMountExpires(t *testing.T) {
	k := newFakeKernel(t)
	am := testMount(t, TypeDirect)
	const name = "00000000c0ffee00"
	if err := quiet.HandlePacket(am, packet(PktTypeMissingDirect, 1, name)); err != nil {
		t.Fatal(err)
	}
	if err := quiet.HandlePacket(am, packet(PktTypeExpireDirect, 2, name)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(k.unmounts, []string{am.mountpoint}) {
		t.Errorf("unmounted %v, want the mount point %s", k.unmounts, am.mountpoint)
	}
	if got := k.answer(2); !slices.Equal(got, []string{"ready"}) {
		t.Errorf("the expiry was answered %v", got)
	}
	if n := len(am.ActiveMounts()); n != 0 {
		t.Errorf("%d mounts still tracked", n)
	}
}

// Somebody began to use the file system between the kernel's look and the
// unmount. It was then detached under them, and the next access mounted it
// a second time; it stays, and expires another time.
func TestExpiryLeavesABusyMount(t *testing.T) {
	k := newFakeKernel(t)
	am := testMount(t, TypeIndirect)
	k.umount = func(flags int) error {
		if flags&unix.MNT_DETACH == 0 {
			return unix.EBUSY
		}
		return nil
	}
	am.TrackMount("sub")
	if err := quiet.HandlePacket(am, packet(PktTypeExpireIndirect, 7, "sub")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(k.flags, []int{0}) {
		t.Errorf("unmount flags %#x: a mount in use was detached", k.flags)
	}
	if got := k.answer(7); !slices.Equal(got, []string{"fail"}) {
		t.Errorf("the expiry was answered %v, want one failure", got)
	}
	if n := len(am.ActiveMounts()); n != 1 {
		t.Errorf("%d mounts tracked, want the busy one", n)
	}
}

// A mount(2) that does not return (an NFS server that is gone) held up the
// daemon's loop, and every other mount point with it.
func TestHungMountHoldsUpNoOther(t *testing.T) {
	k := newFakeKernel(t)
	hung, good := testMount(t, TypeDirect), testMount(t, TypeDirect)
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	k.mount = func(target string) error {
		if target == hung.mountpoint {
			<-release
			return unix.ETIMEDOUT
		}
		return nil
	}
	dispatched := make(chan struct{})
	go func() {
		quiet.Dispatch(hung, packet(PktTypeMissingDirect, 1, "a"))
		quiet.Dispatch(good, packet(PktTypeMissingDirect, 2, "b"))
		close(dispatched)
	}()
	select {
	case <-dispatched:
	case <-time.After(10 * time.Second):
		t.Fatal("the loop is held up by the mount that hangs")
	}
	if tok := <-k.answered; tok != 2 {
		t.Fatalf("token %d was answered first", tok)
	}
	once.Do(func() { close(release) })
	<-k.answered
	if got := k.answer(1); !slices.Equal(got, []string{"fail"}) {
		t.Errorf("the mount that failed was answered %v", got)
	}
}

// Mounts that hang are threads of the daemon: anyone who may look up names
// under an indirect mount point can ask for any number of them.
func TestMountsAtOnceAreBounded(t *testing.T) {
	k := newFakeKernel(t)
	am := testMount(t, TypeIndirect)
	release := make(chan struct{})
	var mu sync.Mutex
	now, most := 0, 0
	full := make(chan struct{}, 1)
	k.mount = func(string) error {
		mu.Lock()
		now++
		most = max(most, now)
		if now == maxRequests {
			select { // reached again once they are let go
			case full <- struct{}{}:
			default:
			}
		}
		mu.Unlock()
		<-release
		mu.Lock()
		now--
		mu.Unlock()
		return nil
	}
	const n = maxRequests + 5
	for i := range uint32(n) {
		quiet.Dispatch(am, packet(PktTypeMissingIndirect, i, string(rune('a'+i))))
	}
	select {
	case <-full:
	case <-time.After(10 * time.Second):
		t.Fatal("the requests are not handled side by side")
	}
	// One too many would be there in no time: all were dispatched.
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); time.Sleep(time.Millisecond) {
		mu.Lock()
		over := now > maxRequests
		mu.Unlock()
		if over {
			break
		}
	}
	close(release)
	for range n {
		<-k.answered
	}
	if most != maxRequests {
		t.Errorf("%d mounts at once, want at most %d", most, maxRequests)
	}
	for i := range uint32(n) {
		if got := k.answer(i); !slices.Equal(got, []string{"ready"}) {
			t.Errorf("request %d was answered %v", i, got)
		}
	}
}

// A mount that returns after its mount point was torn down by a reload has
// nothing to answer, whether it worked or not: the descriptor is closed,
// and its number may be another file's.
func TestMountFinishedAfterClose(t *testing.T) {
	for name, result := range map[string]error{"mounted": nil, "failed": unix.ETIMEDOUT} {
		t.Run(name, func(t *testing.T) {
			k := newFakeKernel(t)
			am := testMount(t, TypeDirect)
			k.mount = func(string) error {
				am.mu.Lock()
				am.mounted = nil
				am.mu.Unlock()
				am.closeIoctlFD(func(int) error { return nil })
				return result
			}
			if err := quiet.HandlePacket(am, packet(PktTypeMissingDirect, 3, "x")); err != nil {
				t.Fatal(err)
			}
			if got := k.answer(3); len(got) != 0 {
				t.Errorf("answered %v through a closed descriptor", got)
			}
		})
	}
}

// The directory made for a name that then could not be mounted stayed, so
// every name looked up in vain was listed from then on. One that was there
// before is left alone.
func TestFailedMountLeavesNoDirectory(t *testing.T) {
	k := newFakeKernel(t)
	am := testMount(t, TypeIndirect)
	k.mount = func(string) error { return unix.ENOENT }
	if err := os.Mkdir(am.target("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"new", "old"} {
		token := uint32(i + 1)
		if err := quiet.HandlePacket(am, packet(PktTypeMissingIndirect, token, name)); err != nil {
			t.Fatal(err)
		}
		if got := k.answer(token); !slices.Equal(got, []string{"fail"}) {
			t.Errorf("%s was answered %v, want one failure", name, got)
		}
	}
	if _, err := os.Stat(am.target("new")); !os.IsNotExist(err) {
		t.Errorf("the directory of the failed mount is still there (%v)", err)
	}
	if _, err := os.Stat(am.target("old")); err != nil {
		t.Errorf("a directory that was there before went: %v", err)
	}
}

// A unit with a Command has it do the mount: mount(2) is not called, and
// its failure, or its time running out, is the request's.
func TestMountByCommand(t *testing.T) {
	k := newFakeKernel(t)
	k.mount = func(string) error {
		t.Error("mount(2) was called")
		return nil
	}
	for i, tc := range []struct {
		command []string
		limit   time.Duration
		want    string
	}{
		{[]string{"/bin/sh", "-c", "exit 0"}, time.Minute, "ready"},
		{[]string{"/bin/sh", "-c", "exit 0"}, 0, "ready"},
		{[]string{"/bin/sh", "-c", "exit 32"}, 0, "fail"},
		{[]string{"/bin/sh", "-c", "exec sleep 600"}, 50 * time.Millisecond, "fail"},
	} {
		am := testMount(t, TypeDirect)
		am.Unit().Command, am.Unit().CommandTimeout = tc.command, tc.limit
		token := uint32(100 + i)
		quiet.HandleMissing(am, packet(PktTypeMissingDirect, token, "x"))
		if got := k.answer(token); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%q: answered %q, want %q", tc.command, got, tc.want)
		}
	}
}

// A name somebody looked up cannot start a line of its own in the log, nor
// send the terminal showing it a sequence; other names are shown as they are.
func TestNamesInTheLog(t *testing.T) {
	k := newFakeKernel(t)
	am := testMount(t, TypeIndirect)
	k.mount = func(string) error { return unix.ENOENT }
	var out bytes.Buffer
	mh := NewMountHandler(log.New(&out, "slinit-mount: ", 0))
	for i, name := range []string{"a\nslinit-mount: forged\x1b[2J\x9b1m", "caf\u00e9 1"} {
		for _, kind := range []int32{PktTypeMissingIndirect, PktTypeExpireIndirect} {
			if err := mh.HandlePacket(am, packet(kind, uint32(i+1), name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, l := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
		if !strings.HasPrefix(l, "slinit-mount: [indirect] ") || strings.ContainsAny(l, "\x1b\x9b") {
			t.Errorf("line %q", l)
		}
	}
	for _, want := range []string{`mount request: a\x0aslinit-mount: forged\x1b[2J\x9b1m (`, "mount request: caf\u00e9 1 ("} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %q", want, out.String())
		}
	}
}
