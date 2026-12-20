package shutdown

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"golang.org/x/sys/unix"
)

func TestUnescapeMount(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"/mnt/plain", "/mnt/plain"},
		{`/mnt/with\040space`, "/mnt/with space"},
		{`/mnt/tab\011here`, "/mnt/tab\there"},
		{`/mnt/double\\slash`, `/mnt/double\\slash`}, // not a valid octal escape → leave as-is
		{`/mnt/short\04`, `/mnt/short\04`},           // incomplete escape at end
	}
	for _, tc := range cases {
		if got := unescapeMount(tc.in); got != tc.want {
			t.Errorf("unescapeMount(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseMounts(t *testing.T) {
	sample := `rootfs / rootfs rw 0 0
/dev/sda1 / ext4 rw,relatime 0 0
proc /proc proc rw 0 0
tmpfs /run/user/1000\040data tmpfs rw 0 0
`
	entries, err := parseMounts(strings.NewReader(sample))
	if err != nil {
		t.Fatalf("parseMounts: %v", err)
	}
	if len(entries) != 4 {
		t.Fatalf("expected 4 entries, got %d", len(entries))
	}

	want := []mountEntry{
		{source: "rootfs", target: "/", fstype: "rootfs", opts: "rw"},
		{source: "/dev/sda1", target: "/", fstype: "ext4", opts: "rw,relatime"},
		{source: "proc", target: "/proc", fstype: "proc", opts: "rw"},
		{source: "tmpfs", target: "/run/user/1000 data", fstype: "tmpfs", opts: "rw"},
	}
	if !reflect.DeepEqual(entries, want) {
		t.Errorf("parseMounts mismatch:\n got: %+v\nwant: %+v", entries, want)
	}
}

func TestReadMounts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mounts")
	if err := os.WriteFile(path, []byte("/dev/sda1 / ext4 rw 0 0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	entries, err := readMounts(path)
	if err != nil {
		t.Fatalf("readMounts: %v", err)
	}
	if len(entries) != 1 || entries[0].target != "/" {
		t.Errorf("unexpected entries: %+v", entries)
	}
}

func TestSortMountsReverse(t *testing.T) {
	entries := []mountEntry{
		{target: "/"},
		{target: "/home"},
		{target: "/home/user"},
		{target: "/mnt"},
		{target: "/home/user/data"},
	}
	sortMountsReverse(entries)

	// Deepest first.
	if entries[0].target != "/home/user/data" {
		t.Errorf("first = %q, want /home/user/data", entries[0].target)
	}
	// Root last.
	if entries[len(entries)-1].target != "/" {
		t.Errorf("last = %q, want /", entries[len(entries)-1].target)
	}

	// Sanity: every element that comes before another must be at least as deep.
	for i := 0; i < len(entries)-1; i++ {
		if len(entries[i].target) < len(entries[i+1].target) {
			t.Errorf("sort order violation: %q before %q",
				entries[i].target, entries[i+1].target)
		}
	}
}

func TestShouldSkipUnmount(t *testing.T) {
	for _, p := range []string{"/", "/usr", "/proc", "/sys", "/dev", "/run",
		"/dev/pts", "/dev/shm", "/sys/fs/cgroup", "/proc/sys/fs/binfmt_misc"} {
		if !shouldSkipUnmount(mountEntry{target: p}) {
			t.Errorf("%s should be skipped", p)
		}
	}
	for _, p := range []string{"/home/user", "/run/user/1000", "/run/media/u/stick",
		"/usr/local", "/device", "/system", "/processes"} {
		if shouldSkipUnmount(mountEntry{target: p}) {
			t.Errorf("%s should not be skipped", p)
		}
	}
}

// The unmount pass took /proc, /sys, /dev, /run and a separate /usr away
// with everything else. What runs after it still needs them: the
// system-shutdown scripts (mdadm's reads /proc/mdstat and opens devices,
// and all of them are started from /usr), and the final sync, which
// tells a slow sync from a hung one by /proc/meminfo.
func TestUnmountAllKeepsAPIFilesystemsAndUsr(t *testing.T) {
	mountsPath := filepath.Join(t.TempDir(), "mounts")
	content := `/dev/sda1 / ext4 rw 0 0
proc /proc proc rw 0 0
sysfs /sys sysfs rw 0 0
devtmpfs /dev devtmpfs rw 0 0
devpts /dev/pts devpts rw 0 0
tmpfs /dev/shm tmpfs rw 0 0
tmpfs /run tmpfs rw 0 0
cgroup2 /sys/fs/cgroup cgroup2 rw 0 0
tmpfs /run/user/1000 tmpfs rw 0 0
/dev/sda3 /usr ext4 rw 0 0
/dev/sda2 /home ext4 rw 0 0
`
	if err := os.WriteFile(mountsPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	origProc, origUmount, origMount := unmountProcPath, unmountFunc, mountFunc
	t.Cleanup(func() { unmountProcPath, unmountFunc, mountFunc = origProc, origUmount, origMount })
	unmountProcPath = mountsPath

	var unmounted, readOnly []string
	unmountFunc = func(target string, flags int) error {
		unmounted = append(unmounted, target)
		return nil
	}
	mountFunc = func(source, target, fstype string, flags uintptr, data string) error {
		if flags&unix.MS_REMOUNT != 0 && flags&unix.MS_RDONLY != 0 {
			readOnly = append(readOnly, target)
		}
		return nil
	}

	unmountAll(logging.New(logging.LevelError))

	if want := []string{"/run/user/1000", "/home"}; !reflect.DeepEqual(unmounted, want) {
		t.Errorf("unmounted %v, want %v", unmounted, want)
	}
	if want := []string{"/home", "/usr", "/"}; !reflect.DeepEqual(readOnly, want) {
		t.Errorf("remounted read-only %v, want %v", readOnly, want)
	}
}

func TestParseSwaps(t *testing.T) {
	sample := `Filename                                Type            Size            Used            Priority
/dev/sda2                               partition       8388604         0               -2
/swapfile\040backup                     file            524288          0               -3
`
	devs, err := parseSwaps(strings.NewReader(sample))
	if err != nil {
		t.Fatalf("parseSwaps: %v", err)
	}
	want := []string{"/dev/sda2", "/swapfile backup"}
	if !reflect.DeepEqual(devs, want) {
		t.Errorf("parseSwaps = %v, want %v", devs, want)
	}
}

func TestParseSwapsEmpty(t *testing.T) {
	// Header only → no active swap.
	sample := "Filename  Type  Size  Used  Priority\n"
	devs, err := parseSwaps(strings.NewReader(sample))
	if err != nil {
		t.Fatalf("parseSwaps: %v", err)
	}
	if len(devs) != 0 {
		t.Errorf("expected no devices, got %v", devs)
	}
}

func TestUnmountAllCallsSyscalls(t *testing.T) {
	// Build a fake /proc/mounts with several mount points.
	dir := t.TempDir()
	mountsPath := filepath.Join(dir, "mounts")
	content := `/dev/sda1 / ext4 rw 0 0
tmpfs /run tmpfs rw 0 0
/dev/sda2 /home ext4 rw 0 0
/dev/sda3 /home/user/data ext4 rw 0 0
`
	if err := os.WriteFile(mountsPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	origProc := unmountProcPath
	origUmount := unmountFunc
	origMount := mountFunc
	t.Cleanup(func() {
		unmountProcPath = origProc
		unmountFunc = origUmount
		mountFunc = origMount
	})
	unmountProcPath = mountsPath

	var unmountCalls []string
	unmountFunc = func(target string, flags int) error {
		unmountCalls = append(unmountCalls, target)
		return nil
	}
	var mountCalls []string
	mountFunc = func(source, target, fstype string, flags uintptr, data string) error {
		mountCalls = append(mountCalls, target)
		return nil
	}

	unmountAll(logging.New(logging.LevelDebug))

	// / must NOT appear in unmount calls.
	for _, t := range unmountCalls {
		if t == "/" {
			// fail
		}
	}
	for i, target := range unmountCalls {
		if target == "/" {
			t.Errorf("unmount call %d attempted /", i)
		}
	}

	// Deepest target (/home/user/data) must come before /home.
	idxData, idxHome := -1, -1
	for i, target := range unmountCalls {
		if target == "/home/user/data" {
			idxData = i
		}
		if target == "/home" {
			idxHome = i
		}
	}
	if idxData < 0 || idxHome < 0 {
		t.Fatalf("missing mounts: calls=%v", unmountCalls)
	}
	if idxData > idxHome {
		t.Errorf("/home/user/data must unmount before /home (calls=%v)", unmountCalls)
	}

	// Final mount call should be / remount ro.
	if len(mountCalls) == 0 || mountCalls[len(mountCalls)-1] != "/" {
		t.Errorf("expected final mount call to be /, got %v", mountCalls)
	}
}

// unmountOne is one mount's way through the pass when it is the only one:
// unmount it, and detach it if it is in use.
func unmountOne(e mountEntry, logger *logging.Logger) {
	if res := tryUnmount(e, logger); res.state == unmountBusy {
		e.readOnly = res.readOnly
		detachBusy(e, logger)
	}
}

func TestUnmountOneRemountsABusyMountReadOnlyThenDetaches(t *testing.T) {
	origUmount := unmountFunc
	origMount := mountFunc
	t.Cleanup(func() {
		unmountFunc = origUmount
		mountFunc = origMount
	})

	var calls []string
	unmountFunc = func(target string, flags int) error {
		calls = append(calls, "umount:"+flagName(flags))
		if flags != unix.MNT_DETACH {
			return syscall.EBUSY
		}
		return nil
	}
	mountFunc = func(source, target, fstype string, flags uintptr, data string) error {
		if target != "/home" || flags != unix.MS_REMOUNT|unix.MS_RDONLY {
			t.Errorf("mount(%q, %#x), want a read-only remount of /home", target, flags)
		}
		calls = append(calls, "remount-ro")
		return nil
	}

	unmountOne(mountEntry{target: "/home", fstype: "ext4"}, logging.New(logging.LevelDebug))
	if want := []string{"umount:none", "remount-ro", "umount:detach"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls %v, want %v", calls, want)
	}
}

// A busy network file system is detached without the remount, which
// could wait on its server.
func TestUnmountOneDoesNotRemountANetworkFS(t *testing.T) {
	origUmount := unmountFunc
	origMount := mountFunc
	t.Cleanup(func() {
		unmountFunc = origUmount
		mountFunc = origMount
	})

	var calls []string
	unmountFunc = func(target string, flags int) error {
		calls = append(calls, "umount:"+flagName(flags))
		if flags != unix.MNT_DETACH {
			return syscall.EBUSY
		}
		return nil
	}
	mountFunc = func(source, target, fstype string, flags uintptr, data string) error {
		calls = append(calls, "remount-ro")
		return nil
	}

	unmountOne(mountEntry{target: "/mnt/nfs", fstype: "nfs4"}, logging.New(logging.LevelDebug))
	if want := []string{"umount:force", "umount:detach"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls %v, want %v", calls, want)
	}
}

func TestSwapOffCallsEachDevice(t *testing.T) {
	dir := t.TempDir()
	swapsPath := filepath.Join(dir, "swaps")
	content := `Filename  Type  Size  Used  Priority
/dev/sda2  partition  8388604  0  -2
/swapfile  file  524288  0  -3
`
	if err := os.WriteFile(swapsPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	origPath := swapsProcPath
	origFn := swapoffFunc
	t.Cleanup(func() {
		swapsProcPath = origPath
		swapoffFunc = origFn
	})
	swapsProcPath = swapsPath

	var called []string
	swapoffFunc = func(path string) error {
		called = append(called, path)
		return nil
	}

	swapOff(logging.New(logging.LevelDebug))

	want := []string{"/dev/sda2", "/swapfile"}
	if !reflect.DeepEqual(called, want) {
		t.Errorf("swapoff calls = %v, want %v", called, want)
	}
}

// A swap area on a device that no longer answers held swapOff, and so the
// shutdown, for ever. Past the limit it is left and the next one is done.
func TestSwapOffGoesOnPastAStuckDevice(t *testing.T) {
	swapsPath := filepath.Join(t.TempDir(), "swaps")
	content := "Filename Type Size Used Priority\n/dev/nbd0 partition 8 8 -2\n/swapfile file 8 0 -3\n"
	if err := os.WriteFile(swapsPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	origPath, origFn, origTimeout := swapsProcPath, swapoffFunc, swapoffTimeout
	release := make(chan struct{})
	t.Cleanup(func() {
		close(release)
		swapsProcPath, swapoffFunc, swapoffTimeout = origPath, origFn, origTimeout
	})
	swapsProcPath = swapsPath
	swapoffTimeout = 50 * time.Millisecond

	next := make(chan struct{})
	swapoffFunc = func(path string) error {
		if path == "/dev/nbd0" {
			<-release
			return nil
		}
		close(next)
		return nil
	}

	var out strings.Builder
	logger := logging.New(logging.LevelDebug)
	logger.SetOutput(&out)
	returned := make(chan struct{})
	go func() { swapOff(logger); close(returned) }()
	select {
	case <-returned:
	case <-time.After(20 * time.Second):
		t.Fatal("swapOff did not return: a stuck swapoff holds the shutdown")
	}
	select {
	case <-next:
	default:
		t.Error("the swap area after the stuck one was not disabled")
	}
	if !strings.Contains(out.String(), "/dev/nbd0 timed out") {
		t.Errorf("the stuck device is not named in the log: %q", out.String())
	}
}

// One line of /proc/mounts past bufio.Scanner's 64 KiB limit (an overlay
// with many lower layers) made the whole table unreadable: nothing was
// unmounted and / was left read-write for the reboot.
func TestUnmountAllSurvivesALongMountLine(t *testing.T) {
	mountsPath := filepath.Join(t.TempDir(), "mounts")
	long := "overlay /var/lib/c/merged overlay rw,lowerdir=" + strings.Repeat("/var/lib/c/overlay/l/ABCDEFGHIJKLMNOPQRSTUVWXYZ:", 2000) + "/x 0 0\n"
	if len(long) <= 64*1024 {
		t.Fatalf("test line is only %d bytes", len(long))
	}
	content := "/dev/sda1 / ext4 rw 0 0\n" + long + "/dev/sda2 /home ext4 rw 0 0\n"
	if err := os.WriteFile(mountsPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	origProc, origUmount, origMount := unmountProcPath, unmountFunc, mountFunc
	t.Cleanup(func() { unmountProcPath, unmountFunc, mountFunc = origProc, origUmount, origMount })
	unmountProcPath = mountsPath

	unmounted := map[string]bool{}
	unmountFunc = func(target string, flags int) error {
		unmounted[target] = true
		return nil
	}
	rootRO := false
	mountFunc = func(source, target, fstype string, flags uintptr, data string) error {
		if target == "/" && flags&unix.MS_RDONLY != 0 {
			rootRO = true
		}
		return nil
	}

	unmountAll(logging.New(logging.LevelError))

	for _, want := range []string{"/home", "/var/lib/c/merged"} {
		if !unmounted[want] {
			t.Errorf("%s was not unmounted (unmounted: %v)", want, unmounted)
		}
	}
	if !rootRO {
		t.Error("/ was not remounted read-only")
	}
}

// With no mount table to read (/proc gone), / is still remounted
// read-only.
func TestUnmountAllRemountsRootWithoutATable(t *testing.T) {
	origProc, origUmount, origMount := unmountProcPath, unmountFunc, mountFunc
	t.Cleanup(func() { unmountProcPath, unmountFunc, mountFunc = origProc, origUmount, origMount })
	unmountProcPath = filepath.Join(t.TempDir(), "absent")
	unmountFunc = func(string, int) error { return nil }
	rootRO := false
	mountFunc = func(source, target, fstype string, flags uintptr, data string) error {
		rootRO = rootRO || (target == "/" && flags&unix.MS_RDONLY != 0)
		return nil
	}
	unmountAll(logging.New(logging.LevelError))
	if !rootRO {
		t.Error("/ was not remounted read-only")
	}
}

// A root that stays writable is said at warning level: at debug nobody
// saw it, and the next boot's recovery was the only trace.
func TestUnmountAllWarnsWhenRootRemountFails(t *testing.T) {
	origUmount, origMount, origPath := unmountFunc, mountFunc, unmountProcPath
	t.Cleanup(func() { unmountFunc, mountFunc, unmountProcPath = origUmount, origMount, origPath })

	p := filepath.Join(t.TempDir(), "mounts")
	if err := os.WriteFile(p, []byte("/dev/sda1 / ext4 rw 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	unmountProcPath = p
	unmountFunc = func(string, int) error { return nil }
	mountFunc = func(_, target, _ string, _ uintptr, _ string) error { return syscall.EBUSY }

	var out strings.Builder
	l := logging.New(logging.LevelWarn)
	l.SetOutput(&out)
	unmountAll(l)
	if got := out.String(); !strings.Contains(got, "WARN: Remounting / read-only failed: device or resource busy") {
		t.Errorf("console at warn level got %q, want the remount failure", got)
	}
}

func TestUnmountOneWarnsWhenNothingWorks(t *testing.T) {
	origUmount, origMount := unmountFunc, mountFunc
	t.Cleanup(func() { unmountFunc, mountFunc = origUmount, origMount })
	unmountFunc = func(string, int) error { return syscall.EBUSY }
	mountFunc = func(_, _, _ string, _ uintptr, _ string) error { return syscall.EBUSY }

	var out strings.Builder
	l := logging.New(logging.LevelWarn)
	l.SetOutput(&out)
	unmountOne(mountEntry{target: "/home"}, l)
	if got := out.String(); !strings.Contains(got, "WARN: Could not unmount /home") {
		t.Errorf("console at warn level got %q, want the failure for /home", got)
	}
}

// Detached after a refused remount, it goes down writable all the same.
func TestUnmountOneWarnsWhenDetachedWritable(t *testing.T) {
	origUmount, origMount := unmountFunc, mountFunc
	t.Cleanup(func() { unmountFunc, mountFunc = origUmount, origMount })
	unmountFunc = func(_ string, flags int) error {
		if flags&unix.MNT_DETACH != 0 {
			return nil
		}
		return syscall.EBUSY
	}
	mountFunc = func(_, _, _ string, _ uintptr, _ string) error { return syscall.EBUSY }

	var out strings.Builder
	l := logging.New(logging.LevelWarn)
	l.SetOutput(&out)
	unmountOne(mountEntry{target: "/home"}, l)
	if got := out.String(); !strings.Contains(got, "WARN: /home is in use and could not be remounted read-only (device or resource busy); detached read-write") {
		t.Errorf("console at warn level got %q, want the refused remount of /home", got)
	}
}

// One space ends a field. The kernel writes nothing for an empty source,
// and leaves white space other than space, tab and newline in a name.
func TestParseMountsFields(t *testing.T) {
	got, err := parseMounts(strings.NewReader(" /mnt/empty tmpfs rw 0 0\n" +
		"t /mnt/no\u00a0break tmpfs rw 0 0\ns\rx /mnt/cr nfs4 rw,hard 0 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []mountEntry{
		{source: "", target: "/mnt/empty", fstype: "tmpfs", opts: "rw"},
		{source: "t", target: "/mnt/no\u00a0break", fstype: "tmpfs", opts: "rw"},
		{source: "s\rx", target: "/mnt/cr", fstype: "nfs4", opts: "rw,hard"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestParseSwapsName(t *testing.T) {
	got, err := parseSwaps(strings.NewReader("Filename\t\t\t\tType\t\tSize\n/swap\u00a0file   \t file\t\t1024\n"))
	if err != nil || len(got) != 1 || got[0] != "/swap\u00a0file" {
		t.Errorf("parseSwaps: %q, %v", got, err)
	}
}
