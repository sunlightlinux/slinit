package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// inMountNS re-runs the calling test as root in a private mount
// namespace (and, when not root, a user namespace mapping the caller to
// root), after setup — a shell script, given the test's scratch
// directory as $BASE — has built the mounts it needs there. With lock
// set the test runs one user namespace further down, where the kernel
// locks the flags of every mount setup made, as it does in an
// unprivileged container. It returns true in the re-run, where the test
// goes on, and false in the caller, which then returns.
func inMountNS(t *testing.T, setup string, lock bool) bool {
	t.Helper()
	if base := os.Getenv("SLINIT_TEST_MOUNTNS"); base != "" {
		if os.Geteuid() != 0 {
			t.Skip("not root inside the namespace")
		}
		return true
	}
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("unshare not available")
	}
	outer := []string{"--mount"}
	if os.Geteuid() != 0 {
		outer = []string{"--user", "--map-root-user", "--mount"}
	}
	if exec.Command(unshare, append(outer, "true")...).Run() != nil {
		t.Skipf("unshare %s not permitted here", strings.Join(outer, " "))
	}
	inner := "exec \"$@\""
	if lock {
		inner = "exec unshare --user --map-root-user --mount \"$@\""
	}
	base := t.TempDir()
	args := append(outer, "sh", "-c", "set -e\n"+setup+"\n"+inner, "sh",
		os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.count=1")
	cmd := exec.Command(unshare, args...)
	cmd.Env = append(os.Environ(), "SLINIT_TEST_MOUNTNS="+base, "BASE="+base)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("in mount namespace: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "--- SKIP") {
		t.Skipf("skipped in mount namespace:\n%s", out)
	}
	return false
}

func mountFlags(t *testing.T, path string) int64 {
	t.Helper()
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		t.Fatalf("statfs %s: %v", path, err)
	}
	return st.Flags
}

func wantRO(t *testing.T, path string, ro bool) {
	t.Helper()
	if got := mountFlags(t, path)&unix.ST_RDONLY != 0; got != ro {
		t.Errorf("%s read-only = %v; want %v", path, got, ro)
	}
}

// The read-only remount used to act on the one mount at the path: a
// recursive bind brought the submounts along, writable as they were.
// read-only-paths=$BASE left $BASE/sub writable.
func TestReadOnlyPathCoversSubmounts(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir "$BASE/sub"
mount -t tmpfs tmpfs "$BASE/sub"
mkdir "$BASE/sub/deeper"
mount -t tmpfs tmpfs "$BASE/sub/deeper"`, false) {
		return
	}
	base := os.Getenv("BASE")
	if err := bindMount(base, base, true); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{base, base + "/sub", base + "/sub/deeper"} {
		wantRO(t, p, true)
	}
}

// protect-home=read-only left /run/user/UID, a mount of its own on any
// system with a logged-in user, writable.
func TestProtectHomeReadOnlyCoversRunUser(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs /home
mkdir /home/alice
mount -t tmpfs tmpfs /home/alice
mkdir -p /run/user
mount -t tmpfs tmpfs /run/user
mkdir /run/user/1000
mount -t tmpfs tmpfs /run/user/1000`, false) {
		return
	}
	if _, err := applyProtectHome("read-only", nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/home", "/home/alice", "/run/user", "/run/user/1000"} {
		wantRO(t, p, true)
	}
}

// protect-home=tmpfs mounted writable tmpfs over /home, /root and
// /run/user, kept writable under protect-system: a service could fill
// them, or leave files there for itself. systemd mounts them read-only,
// /root with mode 0700.
func TestProtectHomeTmpfsReadOnly(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs /home
mount -t tmpfs tmpfs /run
mkdir /run/user`, false) {
		return
	}
	if err := applySandbox(sandboxSpec{protectHome: "tmpfs", protectSystem: "strict"}); err != nil {
		t.Fatal(err)
	}
	for p, mode := range map[string]os.FileMode{"/home": 0o755, "/root": 0o700, "/run/user": 0o755} {
		wantRO(t, p, true)
		if st, err := os.Stat(p); err != nil {
			t.Error(err)
		} else if st.Mode().Perm() != mode {
			t.Errorf("%s mode %v; want %v", p, st.Mode().Perm(), mode)
		}
	}
}

// protect-system=strict made / read-only and nothing mounted below it;
// the documented exceptions (/dev, /proc, /sys, /tmp, /var/tmp) must
// stay writable, and so must a read-write-path's submounts; /run must
// not.
func TestProtectSystemStrictCoversSubmounts(t *testing.T) {
	if _, err := os.Stat("/mnt"); err != nil {
		t.Skip("no /mnt to mount a fixture on")
	}
	if !inMountNS(t, `mount -t tmpfs tmpfs /mnt
mkdir /mnt/sub /mnt/rw
mount -t tmpfs tmpfs /mnt/sub
mount -t tmpfs tmpfs /mnt/rw
mkdir /mnt/rw/data
mount -t tmpfs tmpfs /mnt/rw/data
mount -t tmpfs tmpfs "$BASE"`, false) {
		return
	}
	base := os.Getenv("BASE") // under /tmp
	if err := applyProtectSystem("strict", nil); err != nil {
		t.Fatal(err)
	}
	if err := bindMount("/mnt/rw", "/mnt/rw", false); err != nil {
		t.Fatal(err)
	}
	wantRO(t, "/", true)
	wantRO(t, "/mnt", true)
	wantRO(t, "/mnt/sub", true)
	wantRO(t, "/mnt/rw", false)
	wantRO(t, "/mnt/rw/data", false)
	wantRO(t, base, false)
	for _, p := range []string{"/dev", "/proc", "/sys"} {
		if mountFlags(t, p)&unix.ST_RDONLY != 0 {
			continue // read-only on the host already
		}
		wantRO(t, p, false)
	}
	// /run is the host's: read-only, as systemd 263 has it.
	wantRO(t, "/run", true)
}

// A read-write-path below a read-only-path is a hole in it, as in
// systemd, where the deeper path wins. read-only-paths are applied after
// read-write-paths, and once the read-only remount covered submounts it
// turned the hole read-only too: read-only-paths=/etc with
// read-write-paths=/etc/x left /etc/x read-only.
func TestReadWritePathInsideReadOnlyPath(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir "$BASE/rw" "$BASE/ro" "$BASE/sub"
mount -t tmpfs tmpfs "$BASE/sub"`, false) {
		return
	}
	base := os.Getenv("BASE")
	// "/" is listed too: a read-write path above the read-only one is
	// not a hole in it and must not keep anything below it writable.
	err := applySandbox(sandboxSpec{
		readOnlyPaths:  []string{base},
		readWritePaths: []string{"/", base + "/rw"},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantRO(t, base, true)
	wantRO(t, base+"/sub", true)
	wantRO(t, base+"/rw", false)
	if err := os.WriteFile(base+"/rw/f", nil, 0o600); err != nil {
		t.Errorf("write in the read-write hole: %v", err)
	}
	if err := os.WriteFile(base+"/ro/f", nil, 0o600); err == nil {
		t.Errorf("write beside the hole succeeded; %s should be read-only", base)
	}
}

// A read-write-path turned back every mount below it that any directive
// had made read-only: protect-home=read-only with read-write-paths=/run
// left /run/user/1000 writable, and a bind-read-only-path below a
// read-write-path became writable. In systemd the deeper path wins, and
// of two on the same path the read-only one.
func TestReadWritePathKeepsDeeperReadOnly(t *testing.T) {
	if _, err := os.Stat("/mnt"); err != nil {
		t.Skip("no /mnt to mount a fixture on")
	}
	if !inMountNS(t, `mount -t tmpfs tmpfs /run
mkdir -p /run/user/1000
mount -t tmpfs tmpfs /run/user/1000
mount -t tmpfs tmpfs /home
mkdir /home/alice
mount -t tmpfs tmpfs /mnt
mkdir -p /mnt/src /mnt/app/conf`, false) {
		return
	}
	err := applySandbox(sandboxSpec{
		protectHome:    "read-only",
		bindROPaths:    []string{"/mnt/src:/mnt/app/conf"},
		readWritePaths: []string{"/run", "/mnt/app", "/home", "/home/alice"},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantRO(t, "/run", false)
	wantRO(t, "/run/user", true)
	wantRO(t, "/run/user/1000", true)
	wantRO(t, "/mnt/app", false)
	wantRO(t, "/mnt/app/conf", true)
	wantRO(t, "/home", true)        // same path: read-only wins
	wantRO(t, "/home/alice", false) // deeper: read-write wins
}

// The read-only remount passed MS_RDONLY alone, and a bind remount
// replaces the per-mount flags: a noexec, nosuid or nodev mount made
// read-only lost them, so a script on a noexec tmpfs listed in
// read-only-paths could be run.
func TestReadOnlyPathKeepsMountFlags(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs -o nosuid,nodev,noexec tmpfs "$BASE"
mkdir "$BASE/sub"
mount -t tmpfs -o nosuid,noexec,noatime tmpfs "$BASE/sub"`, false) {
		return
	}
	base := os.Getenv("BASE")
	if err := bindMount(base, base, true); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]int64{
		base:          unix.ST_RDONLY | unix.ST_NOSUID | unix.ST_NODEV | unix.ST_NOEXEC,
		base + "/sub": unix.ST_RDONLY | unix.ST_NOSUID | unix.ST_NOEXEC | unix.ST_NOATIME,
	} {
		if got := mountFlags(t, p); got&want != want {
			t.Errorf("%s flags %#x; want %#x set", p, got, want)
		}
	}
}

// In a user namespace below the one that made a mount, as in an
// unprivileged container, the kernel refuses a remount that would clear
// its nosuid, nodev, noexec or atime flags: dropping them made every
// read-only remount there fail with EPERM, and the service did not start.
func TestReadOnlyPathLockedMountFlags(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs -o nosuid,nodev,noexec tmpfs "$BASE"
mkdir "$BASE/sub"
mount -t tmpfs -o nosuid,nodev tmpfs "$BASE/sub"`, true) {
		return
	}
	base := os.Getenv("BASE")
	if err := remountRO(base); err != nil {
		t.Fatal(err)
	}
	wantRO(t, base, true)
	wantRO(t, base+"/sub", true)
}

// protect-kernel-tunables remounted /proc/sys read-only and left
// /proc/sys/fs/binfmt_misc, a mount of its own, writable: the service
// could register an interpreter for every binary on the system. In a
// user namespace /proc's flags are locked, so this also needs the
// remount to keep them.
func TestProtectKernelTunablesCoversBinfmtMisc(t *testing.T) {
	if !inMountNS(t, `mount -t binfmt_misc binfmt_misc /proc/sys/fs/binfmt_misc 2>/dev/null || true`, false) {
		return
	}
	var st unix.Statfs_t
	if unix.Statfs("/proc/sys/fs/binfmt_misc", &st) != nil || st.Type != 0x42494e4d {
		t.Skip("binfmt_misc cannot be mounted here")
	}
	if err := remountROIfMount("/proc/sys"); err != nil {
		t.Fatal(err)
	}
	wantRO(t, "/proc/sys", true)
	wantRO(t, "/proc/sys/fs/binfmt_misc", true)
}

// protect-hostname refused sethostname and setdomainname but left
// /proc/sys/kernel/hostname and domainname writable, which set the same
// names; systemd's ProtectHostname= makes both read-only.
func TestProtectHostnameReadOnlySysctl(t *testing.T) {
	if !inMountNS(t, "", false) {
		return
	}
	runtime.LockOSThread() // the call filter is per thread; see below
	if err := applyHardening(hardeningSpec{protectHostname: true}); err != nil {
		t.Fatal(err)
	}
	wantRO(t, "/proc/sys/kernel/hostname", true)
	wantRO(t, "/proc/sys/kernel/domainname", true)
}

// protect-kernel-tunables, -modules, -logs and protect-clock only
// filtered system calls (and made /proc/sys and /dev/kmsg safe), while
// systemd's also make /sys and the rest of /proc's kernel knobs
// read-only, hide /proc/kallsyms, /proc/kcore, /proc/kmsg and
// /usr/lib/modules, and take CAP_SYS_MODULE, CAP_SYSLOG, CAP_SYS_TIME and
// CAP_WAKE_ALARM out of the bounding set.
func TestProtectKernelMatchesSystemd(t *testing.T) {
	if !inMountNS(t, "", false) {
		return
	}
	cgroupRO := mountFlags(t, "/sys/fs/cgroup")&unix.ST_RDONLY != 0
	// The bounding set is per thread, as in the runner, which execs
	// from the thread that dropped it; this one is discarded when the
	// test returns still locked to it.
	runtime.LockOSThread()
	if err := applyHardening(hardeningSpec{
		protectKernelTunables: true, protectKernelModules: true,
		protectKernelLogs: true, protectClock: true,
	}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/proc/sys", "/proc/sysrq-trigger", "/proc/irq", "/proc/bus", "/proc/fs", "/sys", "/sys/kernel/security"} {
		if _, err := os.Stat(p); err == nil {
			wantRO(t, p, true)
		}
	}
	wantRO(t, "/sys/fs/cgroup", cgroupRO) // protect-control-groups' business
	for _, p := range []string{"/proc/kallsyms", "/proc/kcore", "/proc/kmsg"} {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
			t.Errorf("%s readable: %d bytes", p, len(b))
		}
	}
	if _, err := os.Stat("/usr/lib/modules"); err == nil {
		if ents, err := os.ReadDir("/usr/lib/modules"); err == nil && len(ents) > 0 {
			t.Errorf("/usr/lib/modules still lists %d entries", len(ents))
		}
	}
	status, err := os.ReadFile("/proc/thread-self/status")
	if err != nil {
		t.Fatal(err)
	}
	var bnd uint64
	for _, line := range strings.Split(string(status), "\n") {
		if v, ok := strings.CutPrefix(line, "CapBnd:"); ok {
			bnd, _ = strconv.ParseUint(strings.TrimSpace(v), 16, 64)
		}
	}
	for name, c := range map[string]uint{"CAP_SYS_MODULE": 16, "CAP_SYS_TIME": 25, "CAP_SYSLOG": 34, "CAP_WAKE_ALARM": 35} {
		if bnd&(1<<c) != 0 {
			t.Errorf("%s still in the bounding set (%#x)", name, bnd)
		}
	}
}

// private-devices: /dev holds the pseudo devices, which work, the pts
// tree and the /dev/fd links, and no physical device; it is noexec and
// nosuid; CAP_MKNOD and CAP_SYS_RAWIO are out of the bounding set.
func TestPrivateDevices(t *testing.T) {
	if !inMountNS(t, `true`, false) {
		return
	}
	// A device node of the host that is not a pseudo device, to see it
	// gone: whichever of these the machine has.
	var physical string
	for _, p := range []string{"/dev/kmsg", "/dev/loop-control", "/dev/mem", "/dev/vda", "/dev/sda", "/dev/nvme0"} {
		if _, err := os.Stat(p); err == nil {
			physical = p
			break
		}
	}
	if err := mountPrivateDev(); err != nil {
		t.Fatal(err)
	}
	if err := dropPrivateDevCaps(); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile("/dev/null", os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("/dev/null: %v", err)
	}
	if _, err := f.Write([]byte("x")); err != nil {
		t.Errorf("write /dev/null: %v", err)
	}
	f.Close()
	b := make([]byte, 8)
	if r, err := os.Open("/dev/urandom"); err != nil {
		t.Errorf("/dev/urandom: %v", err)
	} else {
		if _, err := r.Read(b); err != nil {
			t.Errorf("read /dev/urandom: %v", err)
		}
		r.Close()
	}
	if st, err := os.Stat("/dev/pts"); err != nil || !st.IsDir() {
		t.Errorf("/dev/pts: %v", err)
	}
	if target, err := os.Readlink("/dev/fd"); err != nil || target != "/proc/self/fd" {
		t.Errorf("/dev/fd -> %q, %v", target, err)
	}
	if physical != "" {
		if _, err := os.Stat(physical); err == nil {
			t.Errorf("%s still in the private /dev", physical)
		}
	}
	if fl := mountFlags(t, "/dev"); fl&unix.MS_NOEXEC == 0 || fl&unix.MS_NOSUID == 0 {
		t.Errorf("/dev flags %#x, want noexec and nosuid", fl)
	}
	for _, c := range []int{unix.CAP_MKNOD, unix.CAP_SYS_RAWIO} {
		if r, _ := unix.PrctlRetInt(unix.PR_CAPBSET_READ, uintptr(c), 0, 0, 0); r != 0 {
			t.Errorf("capability %d still in the bounding set", c)
		}
	}
}

// protect-control-groups leaves the service's PSI files writable, as
// systemd does: the service writes its trigger into them. Every other
// file of the tree goes read-only.
func TestProtectControlGroupsKeepsPressureWritable(t *testing.T) {
	if !inMountNS(t, "", false) {
		return
	}
	if mountFlags(t, "/sys/fs/cgroup")&unix.ST_RDONLY != 0 {
		t.Skip("/sys/fs/cgroup is read-only already")
	}
	self, err := os.ReadFile("/proc/self/cgroup")
	if err != nil || !strings.HasPrefix(string(self), "0::") {
		t.Skip("no cgroup v2 here")
	}
	cg := "/sys/fs/cgroup" + strings.TrimSpace(strings.TrimPrefix(string(self), "0::"))
	file := cg + "/memory.pressure"
	if _, err := os.Stat(file); err != nil {
		t.Skip("no PSI here")
	}
	if err := applyHardening(hardeningSpec{
		protectControlGroups: true,
		pressurePaths:        []string{file, cg + "/no-such.pressure"},
	}); err != nil {
		t.Fatal(err)
	}
	wantRO(t, "/sys/fs/cgroup", true)
	wantRO(t, cg+"/cgroup.procs", true)
	wantRO(t, file, false)
}

// namespace-mount (systemd's PrivateMounts=): a mount the service makes
// stays in its namespace. A plain namespace-mount did not involve the
// runner, and every mount kept the propagation it had on the host, so
// where / is shared (a host systemd booted, many containers) a mount
// the service made appeared on the host. --private-mounts makes /
// a slave first, as systemd's setup_namespace does.
func TestPrivateMountsDoNotPropagateToParent(t *testing.T) {
	if os.Getenv("SLINIT_TEST_MOUNTNS") == "" {
		t.Setenv("SLINIT_TEST_RUNNER", buildRunner(t))
	}
	// The test's namespace stands for the host: / shared, as systemd
	// leaves it.
	if !inMountNS(t, `mount --make-rshared /
mkdir "$BASE/with" "$BASE/without"`, false) {
		return
	}
	runner, base := os.Getenv("SLINIT_TEST_RUNNER"), os.Getenv("BASE")
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("unshare not available")
	}
	// What slinit does for namespace-mount: the runner starts in a
	// mount namespace cloned from the "host's", propagation unchanged.
	mountIn := func(dir string, flags ...string) {
		t.Helper()
		argv := append([]string{"--mount", "--propagation", "unchanged", runner}, flags...)
		argv = append(argv, "--", "/bin/sh", "-c", `mount -t tmpfs tmpfs "$0"`, dir)
		if out, err := exec.Command(unshare, argv...).CombinedOutput(); err != nil {
			t.Fatalf("runner %v: %v\n%s", flags, err, out)
		}
	}
	isMount := func(dir string) bool {
		var st, parent unix.Stat_t
		if unix.Stat(dir, &st) != nil || unix.Stat(dir+"/..", &parent) != nil {
			t.Fatalf("stat %s", dir)
		}
		return st.Dev != parent.Dev
	}
	// Without it the mount reaches the parent: the harness can fail.
	mountIn(base + "/without")
	if !isMount(base + "/without") {
		t.Skip("a mount in a cloned namespace does not reach its parent here; nothing to test")
	}
	mountIn(base+"/with", "--private-mounts")
	if isMount(base + "/with") {
		t.Error("with --private-mounts the service's mount reached the parent namespace")
	}
}

// A mount still in a shared peer group is one the service's mounts can
// propagate through; master:N alone (a slave) is not, whatever else.
func TestStillSharedMount(t *testing.T) {
	for _, c := range []struct {
		name, table, want string
	}{
		{"all slave", "22 1 8:2 / / rw master:1 - ext4 /dev/sda2 rw\n23 22 0:5 / /proc rw master:2 - proc proc rw\n", ""},
		{"private", "22 1 8:2 / / rw - ext4 /dev/sda2 rw\n", ""},
		{"shared", "22 1 8:2 / / rw master:1 - ext4 /dev/sda2 rw\n23 22 0:5 / /proc rw shared:4 - proc proc rw\n", "/proc"},
		{"shared and slave", "22 1 8:2 / / rw shared:7 master:1 - ext4 /dev/sda2 rw\n", "/"},
		{"after the dash", "22 1 0:9 / / rw - tmpfs shared:9 rw\n", ""},
		{"escaped space", `22 1 0:9 / /a\040b rw shared:3 - tmpfs t rw` + "\n", `/a\040b`},
	} {
		got, err := stillSharedMount(strings.NewReader(c.table))
		if err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
	if _, err := stillSharedMount(strings.NewReader("")); err == nil {
		t.Error("an empty mount table read as all slave; want an error")
	}
}

// namespace-mount with a user namespace that does not map host root
// (namespace-uid-map = 0:100000:65536): the runner has no CAP_SYS_ADMIN
// over its mount namespace and the slave remount is refused, which made
// the start fail where it used to start. The kernel already made every
// mount a slave when it created the mount namespace with the user
// namespace, so nothing can reach the host: the runner checks that in
// mountinfo and goes on. A mount still shared fails the start.
func TestPrivateMountsWithoutCapSysAdmin(t *testing.T) {
	runner := buildRunner(t)
	for _, tool := range []string{"unshare", "setpriv"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available", tool)
		}
	}
	if exec.Command("unshare", "--user", "--map-user=1000", "--map-group=1000", "--mount", "--propagation", "unchanged", "true").Run() != nil {
		t.Skip("unshare --user --mount without root mapping not permitted here")
	}
	out, err := exec.Command("unshare", "--user", "--map-user="+strconv.Itoa(os.Getuid()), "--map-group="+strconv.Itoa(os.Getgid()),
		"--mount", "--propagation", "unchanged", runner, "--private-mounts", "--", "/bin/sh", "-c", "echo started").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "started") {
		t.Errorf("all mounts slave, no CAP_SYS_ADMIN: %v\n%s", err, out)
	}

	// Still shared, and no capability to change it: refused.
	if exec.Command("unshare", "--user", "--map-root-user", "--map-auto", "true").Run() != nil {
		t.Skip("unshare --map-auto not permitted here")
	}
	out, err = exec.Command("unshare", "--user", "--map-root-user", "--map-auto", "--mount", "sh", "-c",
		`mount --make-rshared / && exec setpriv --reuid=1 --regid=1 --clear-groups "$0" --private-mounts -- /bin/sh -c "echo started"`,
		runner).CombinedOutput()
	if err == nil || strings.Contains(string(out), "started") || !strings.Contains(string(out), "still shared") {
		t.Errorf("a shared mount, no CAP_SYS_ADMIN: %v\n%s; want the start refused naming the shared mount", err, out)
	}
}

// createErr opens path as given (no cleaning: the ".." must reach the
// kernel) for creating, and returns the errno.
func createErr(path string) error {
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_WRONLY, 0o600)
	if err == nil {
		unix.Close(fd)
		unix.Unlink(path)
	}
	return err
}

// protect-system=strict and read-only-paths=/ bound the root onto itself
// and made the tree below the process's root read-only. A ".." into the
// root crosses onto the bound copy, which stayed writable, so
// "/../etc/x" and "/usr/../etc/x" were written where "/etc/x" was
// refused.
func TestReadOnlyRootHoldsThroughDotDot(t *testing.T) {
	for _, tc := range []struct {
		name  string
		apply func() error
	}{
		{"protect-system=strict", func() error { return applyProtectSystem("strict", nil) }},
		{"read-only-paths=/", func() error { return bindMount("/", "/", true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A directory outside /tmp, which strict leaves writable when
			// it is a mount of its own.
			if !inMountNS(t, `for d in /mnt /srv /opt /media; do
	if [ -d $d ]; then mount -t tmpfs tmpfs $d; mkdir $d/slinit-dotdot; break; fi
done`, false) {
				return
			}
			top := ""
			for _, d := range []string{"/mnt", "/srv", "/opt", "/media"} {
				if _, err := os.Stat(d + "/slinit-dotdot"); err == nil {
					top = d
					break
				}
			}
			if top == "" {
				t.Skip("no top-level directory to mount a scratch tmpfs on")
			}
			if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
				t.Fatal(err)
			}
			if err := tc.apply(); err != nil {
				t.Fatal(err)
			}
			d := top + "/slinit-dotdot/x"
			for _, p := range []string{d, "/.." + d, top + "/.." + d, top + "/slinit-dotdot/../.." + d} {
				if err := createErr(p); err != unix.EROFS {
					t.Errorf("create %s: %v; want EROFS", p, err)
				}
			}
		})
	}
}

// In a child (the test binary again): be the runner, with the arguments
// in SLINIT_TEST_RUNNER_ARGS (separated by 0x1f).
func TestRunnerHelper(t *testing.T) {
	args := os.Getenv("SLINIT_TEST_RUNNER_ARGS")
	if args == "" {
		t.Skip("helper")
	}
	os.Args = append([]string{"slinit-runner"}, strings.Split(args, "\x1f")...)
	if os.Getenv("SLINIT_TEST_NO_SETATTR") != "" {
		mountSetattr = noMountSetattr
	}
	if err := run(); err != nil {
		os.Stderr.WriteString("slinit-runner: " + err.Error() + "\n")
		os.Exit(2)
	}
	os.Exit(0)
}

// noMountSetattr is mount_setattr(2) on a kernel before 5.12.
func noMountSetattr(int, string, uint, *unix.MountAttr) error { return unix.ENOSYS }

// byTable makes the tree remounts of the test, and of the runners it
// starts, go by the mount table, as on a kernel without
// mount_setattr(2).
func byTable(t *testing.T) {
	t.Helper()
	mountSetattr = noMountSetattr
	t.Setenv("SLINIT_TEST_NO_SETATTR", "1")
	t.Cleanup(func() { mountSetattr = unix.MountSetattr })
}

// runRunner runs the runner's whole run() in a child with args, in the
// caller's working directory and mount namespace.
func runRunner(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunnerHelper$")
	cmd.Env = append(os.Environ(), "SLINIT_TEST_RUNNER_ARGS="+strings.Join(args, "\x1f"))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// A service without working-dir inherits slinit's working directory (a
// container's WORKDIR, when slinit is its PID 1). The sandbox mounts over
// paths, and a working directory held from before them still named the
// directory underneath: relative paths wrote into a read-only-paths tree
// and read a directory that inaccessible-paths or protect-home had
// hidden.
func TestSandboxAppliesToInheritedWorkingDir(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir "$BASE/ro" "$BASE/hidden"
echo secret > "$BASE/hidden/secret"`, false) {
		return
	}
	base := os.Getenv("BASE")
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}

	if err := os.Chdir(base + "/ro"); err != nil {
		t.Fatal(err)
	}
	out, _ := runRunner(t, "--read-only-path="+base+"/ro", "--", sh, "-c", ": > ./written")
	if _, err := os.Stat(base + "/ro/written"); err == nil {
		t.Errorf("a relative path wrote into read-only-paths through the inherited working directory\n%s", out)
	}

	if err := os.Chdir(base + "/hidden"); err != nil {
		t.Fatal(err)
	}
	out, _ = runRunner(t, "--inaccessible-path="+base+"/hidden", "--", sh, "-c", "cat ./secret")
	if strings.Contains(out, "secret") && !strings.Contains(out, "No such file") {
		t.Errorf("a relative path read below inaccessible-paths through the inherited working directory: %q", out)
	}
}

// When the inherited working directory's path leads nowhere inside the
// sandbox (it lay below a directory that inaccessible-paths or
// private-tmp replaced with an empty one), the service starts in "/",
// not in the directory the sandbox hid.
func TestInheritedWorkingDirFallsBackToRoot(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir -p "$BASE/hidden/below"
echo secret > "$BASE/hidden/below/secret"`, false) {
		return
	}
	base := os.Getenv("BASE")
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	if err := os.Chdir(base + "/hidden/below"); err != nil {
		t.Fatal(err)
	}
	out, err := runRunner(t, "--inaccessible-path="+base+"/hidden", "--", sh, "-c", "cat ./secret; /bin/pwd")
	if strings.Contains(out, "secret\n") && !strings.Contains(out, "No such file") {
		t.Errorf("the hidden directory is still the working directory: %q", out)
	}
	if lines := strings.Split(strings.TrimSpace(out), "\n"); lines[len(lines)-1] != "/" {
		t.Errorf("working directory %q (err %v), want /\n%s", lines[len(lines)-1], err, out)
	}
}

// Without /proc the sandbox cannot name a mount to the kernel
// (/proc/self/fd/N) nor read the mount table. Every setting that mounts
// must then fail the start. The missing /proc was read as "the path is
// missing", which several settings skip: protect-system, private-tmp,
// inaccessible-paths, protect-home and the protect-kernel settings were
// silently not applied and the service started.
func TestSandboxWithoutProcFailsTheStart(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir "$BASE/d" "$BASE/empty"
echo x > "$BASE/d/f"
mount -t tmpfs -o mode=755 tmpfs /proc`, false) {
		return
	}
	base := os.Getenv("BASE")
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, args := range [][]string{
		{"--protect-system=yes"},
		{"--protect-system=full"},
		{"--protect-system=strict"},
		{"--private-tmp"},
		{"--private-devices"},
		{"--protect-home=yes"},
		{"--protect-home=read-only"},
		{"--protect-home=tmpfs"},
		{"--inaccessible-path=" + base + "/d"},
		{"--inaccessible-path=" + base + "/d/f"},
		{"--read-only-path=" + base + "/d"},
		{"--read-write-path=" + base + "/d"},
		{"--no-exec-path=" + base + "/d"},
		{"--tmpfs-path=" + base + "/d"},
		{"--bind-path=" + base + "/d:" + base + "/empty"},
		{"--bind-ro-path=" + base + "/d:" + base + "/empty"},
		{"--protect-kernel-tunables"},
		{"--protect-kernel-modules"},
		{"--protect-kernel-logs"},
		{"--protect-control-groups"},
		{"--protect-hostname"},
	} {
		out, err := runRunner(t, append(args, "--", sh, "-c", "echo STARTED")...)
		if err == nil || strings.Contains(out, "STARTED") {
			t.Errorf("%v without /proc: the service started (%v)\n%s", args, err, out)
		} else if !strings.Contains(out, "/proc") {
			t.Errorf("%v without /proc: the refusal does not name /proc:\n%s", args, out)
		}
	}
	// A setting that mounts nothing starts as before.
	if out, err := runRunner(t, "--no-new-privs", "--", sh, "-c", "echo STARTED"); err != nil || !strings.Contains(out, "STARTED") {
		t.Errorf("--no-new-privs without /proc: %v\n%s", err, out)
	}
}

// runRunnerNS is runRunner in a mount namespace of the child's own, so
// that a sandbox that is applied leaves the test's mounts alone.
func runRunnerNS(t *testing.T, args ...string) (string, error) {
	t.Helper()
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("unshare not available")
	}
	cmd := exec.Command(unshare, "--mount", "--propagation", "unchanged", os.Args[0], "-test.run=^TestRunnerHelper$")
	cmd.Env = append(os.Environ(), "SLINIT_TEST_RUNNER_ARGS="+strings.Join(args, "\x1f"))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// A setting that hides /proc, or the runner's descriptors below it, is
// the service's business: the mounts made after it must still be made.
// The runner named its descriptors to mount(2) as /proc/self/fd/N and
// read the mount table by path, so with inaccessible-paths = /proc
// every later entry failed ("/proc is not mounted"), and in the other
// order the same service started.
func TestSandboxThatHidesProc(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir "$BASE/home" "$BASE/data" "$BASE/srv"
echo secret > "$BASE/home/secret"
echo x > "$BASE/srv/file"`, false) {
		return
	}
	base := os.Getenv("BASE")
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	home := base + "/home"
	// What the service prints: whether /proc is still the kernel's,
	// whether the secret can be read, whether data can be written.
	probe := `p=visible; [ -e /proc/self/status ] || p=hidden
s=readable; cat "$1/home/secret" >/dev/null 2>&1 || s=hidden
w=writable; ( : > "$1/data/w" ) 2>/dev/null || w=read-only
echo "STARTED proc=$p secret=$s data=$w"`
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"/proc, then a path", []string{"--inaccessible-path=/proc", "--inaccessible-path=" + home}, "proc=hidden secret=hidden data=writable"},
		{"a path, then /proc", []string{"--inaccessible-path=" + home, "--inaccessible-path=/proc"}, "proc=hidden secret=hidden data=writable"},
		{"/proc/self/fd, then a path", []string{"--inaccessible-path=/proc/self/fd", "--inaccessible-path=" + home}, "proc=visible secret=hidden data=writable"},
		{"a path, then /proc/self/fd", []string{"--inaccessible-path=" + home, "--inaccessible-path=/proc/self/fd"}, "proc=visible secret=hidden data=writable"},
		{"/proc, then read-only", []string{"--inaccessible-path=/proc", "--read-only-path=" + base + "/data", "--inaccessible-path=" + home}, "proc=hidden secret=hidden data=read-only"},
		{"read-only, then /proc", []string{"--read-only-path=" + base + "/data", "--inaccessible-path=" + home, "--inaccessible-path=/proc"}, "proc=hidden secret=hidden data=read-only"},
		{"a tmpfs on /proc, then read-only", []string{"--tmpfs-path=/proc", "--read-only-path=" + base + "/data", "--inaccessible-path=" + home}, "proc=hidden secret=hidden data=read-only"},
		{"a bind on /proc, then read-only", []string{"--bind-ro-path=" + base + "/srv:/proc", "--read-only-path=" + base + "/data", "--inaccessible-path=" + home}, "proc=hidden secret=hidden data=read-only"},
		{"a bind on /proc/self/fd", []string{"--bind-path=" + base + "/srv:/proc/self/fd", "--inaccessible-path=" + home, "--no-exec-path=" + base + "/data"}, "proc=visible secret=hidden data=writable"},
		{"/proc and protect-kernel-modules", []string{"--inaccessible-path=/proc", "--protect-kernel-modules", "--inaccessible-path=" + home}, "proc=hidden secret=hidden data=writable"},
		{"/proc and protect-kernel-tunables", []string{"--inaccessible-path=/proc", "--protect-kernel-tunables", "--protect-control-groups", "--protect-kernel-logs", "--protect-hostname", "--inaccessible-path=" + home}, "proc=hidden secret=hidden data=writable"},
		{"/proc and protect-system=strict", []string{"--inaccessible-path=/proc", "--protect-system=strict", "--protect-home=read-only", "--private-tmp", "--inaccessible-path=" + home}, "proc=hidden secret=hidden data=read-only"},
	} {
		out, err := runRunnerNS(t, append(tc.args, "--", sh, "-c", probe, "sh", base)...)
		if err != nil || !strings.Contains(out, "STARTED "+tc.want) {
			t.Errorf("%s (%v): %v, want it started with %s\n%s", tc.name, tc.args, err, tc.want, out)
		}
	}
}

// mountByID returns the mount point and per-mount options the table
// lists for a mount id now.
func mountByID(t *testing.T, id int) (point, opts string) {
	t.Helper()
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) > 5 && f[0] == strconv.Itoa(id) {
			return unescapeMountinfo(f[4]), f[5]
		}
	}
	t.Fatalf("mount %d is gone", id)
	return "", ""
}

func hasOpt(opts, o string) bool { return strings.Contains(","+opts+",", ","+o+",") }

// A user who owns a directory above a mount point can swap that
// directory for another while the service starts (renameat2 with
// RENAME_EXCHANGE). The remounts went by the path the mount table
// gave, did not find the mount there, took it for covered and skipped
// it: the service started, and the submount stayed writable under
// protect-system = strict and read-only-paths, executable under
// no-exec-paths. Every remount of the tree must now either leave the
// submount as asked or fail.
func TestRemountTreeWhileADirectoryIsSwapped(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir -p "$BASE/top/u/a/vol" "$BASE/top/u/b/vol"
mount --bind "$BASE/top" "$BASE/top"
mount -t tmpfs vol "$BASE/top/u/a/vol"`, false) {
		return
	}
	base := os.Getenv("BASE")
	top, a, b := base+"/top", base+"/top/u/a", base+"/top/u/b"
	fd, err := unix.Open(a+"/vol", unix.O_PATH, 0)
	if err != nil {
		t.Fatal(err)
	}
	vol, err := mountIDOf(fd)
	unix.Close(fd)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE); err != nil {
		t.Skipf("renameat2(RENAME_EXCHANGE): %v", err)
	}
	var stop atomic.Bool
	flipped := make(chan struct{})
	go func() {
		defer close(flipped)
		for !stop.Load() {
			unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
		}
	}()
	// The submount is put back by its id, wherever its path is.
	reset := func(flags uintptr) {
		for range 1000 {
			p, _ := mountByID(t, vol)
			fd, err := unix.Open(p, unix.O_PATH|unix.O_NOFOLLOW, 0)
			if err != nil {
				continue
			}
			id, _ := mountIDOf(fd)
			if id == vol && mountFD(-1, "", fd, "", unix.MS_REMOUNT|unix.MS_BIND|flags, "") == nil {
				unix.Close(fd)
				return
			}
			unix.Close(fd)
		}
		t.Fatal("cannot put the submount back")
	}
	const starts = 300
	for _, tc := range []struct {
		name  string
		apply func() error
		opt   string
		table bool
	}{
		// In one call for the tree: nothing to find, nothing refused.
		{"read-only", func() error { return remountTreeRO(top, nil) }, "ro", false},
		{"no-exec", func() error { return remountTreeExec(top, false, nil) }, "noexec", false},
		// By the table, as before 5.12: protected or refused.
		{"read-only by the table", func() error { return remountTreeRO(top, nil) }, "ro", true},
		{"no-exec by the table", func() error { return remountTreeExec(top, false, nil) }, "noexec", true},
	} {
		mountSetattr = unix.MountSetattr
		if tc.table {
			mountSetattr = noMountSetattr
		}
		protected, refused, open := 0, 0, 0
		for range starts {
			err := tc.apply()
			_, opts := mountByID(t, vol)
			switch {
			case err != nil:
				refused++
			case hasOpt(opts, tc.opt):
				protected++
			default:
				open++
			}
			reset(unix.MS_RELATIME)
			// The top goes back too, for the next round.
			if err := mountOn("", top, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RELATIME, ""); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("%s: %d starts, %d protected, %d refused", tc.name, starts, protected, refused)
		if open > 0 {
			t.Errorf("%s: %d of %d remounts returned no error and left the submount without %s", tc.name, open, starts, tc.opt)
		}
		if protected == 0 {
			t.Errorf("%s: no remount got through in %d tries", tc.name, starts)
		}
		// (Read-only is refused here now and then: the renaming goes
		// through the very mount that is to become read-only, which is
		// then busy. A user's renames go through the mounts of another
		// namespace.)
		if tc.name == "no-exec" && refused > 0 && unix.MountSetattr(-1, "", 0, nil) != unix.ENOSYS {
			t.Errorf("%s: %d of %d refused, with the whole tree remounted in one call", tc.name, refused, starts)
		}
	}
	stop.Store(true)
	<-flipped
	// The rest is about what the table way leaves alone.
	byTable(t)

	// Without the swapping every one goes through, and a submount that
	// a later mount covers is skipped without failing the start.
	for range 20 {
		if err := remountTreeRO(top, nil); err != nil {
			t.Fatalf("with nothing moving: %v", err)
		}
		if _, opts := mountByID(t, vol); !hasOpt(opts, "ro") {
			t.Fatalf("with nothing moving: the submount is %s", opts)
		}
		reset(unix.MS_RELATIME)
	}
	if err := unix.Mount("cover", top+"/u", "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := remountTreeRO(top, nil); err != nil {
		t.Errorf("with the submount covered: %v", err)
	}
	if _, opts := mountByID(t, vol); hasOpt(opts, "ro") {
		t.Errorf("a covered submount was remounted (%s): through what path?", opts)
	}
	// The same with the submount's path present in what covers it: the
	// path leads to a directory of the cover, which is not the mount
	// listed and is not remounted in its place.
	if err := unix.Unmount(top+"/u", unix.MNT_DETACH); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("cover", top+"/u", "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"/u/a/vol", "/u/b/vol"} {
		if err := os.MkdirAll(top+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := remountTreeRO(top, nil); err != nil {
		t.Errorf("with the submount covered and its path there in the cover: %v", err)
	}
	if _, opts := mountByID(t, vol); hasOpt(opts, "ro") {
		t.Errorf("a covered submount was remounted (%s)", opts)
	}
}

// A remount the kernel refuses fails the start, for the top of a tree
// and for a mount below it: it is not one of the mounts nobody reaches.
func TestRemountFailureFailsTheStart(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir -p "$BASE/top/sub"
mount --bind "$BASE/top" "$BASE/top"
mount -t tmpfs sub "$BASE/top/sub"`, false) {
		return
	}
	top := os.Getenv("BASE") + "/top"
	byTable(t)
	defer func() { mountSyscall = unix.Mount }()
	for _, failAt := range []int{1, 2} {
		for name, apply := range map[string]func() error{
			"read-only":  func() error { return remountTreeRO(top, nil) },
			"no-exec":    func() error { return remountTreeExec(top, false, nil) },
			"read-write": func() error { return remountTreeRW(top, top, nil) },
		} {
			sub, err := mountIDOf(mustOpenPath(t, top+"/sub"))
			if err != nil {
				t.Fatal(err)
			}
			madeRO[sub] = true // so that the writable pass reaches it
			calls := 0
			mountSyscall = func(source, target, fstype string, flags uintptr, data string) error {
				if calls++; calls == failAt {
					return unix.EPERM
				}
				return unix.Mount(source, target, fstype, flags, data)
			}
			if err := apply(); !errors.Is(err, unix.EPERM) {
				t.Errorf("%s, remount %d refused by the kernel: %v; want the error", name, failAt, err)
			}
		}
	}
}

// The cost of remounting a tree must grow with the number of mounts in
// it, not with its square. Each mount the path did not lead to was
// proven out of reach by itself: the mount table read and parsed four
// times and walked twice, the path followed from the root, and all of
// it again in the next pass and for the next tree. protect-home = yes
// hides every mount below /home, and protect-system = strict then met
// each of them: with 300 mounts there a start took 333 ms, against 3 ms
// before the remount went by mount id, and 3.8 s with 1,000 mounts under
// an overmounted directory. The mounts a pass does not reach are now
// judged together.
//
// A ratio, not a ceiling: nine times the mounts may cost about nine
// times as much on any machine, and cost eighty-one times as much before.
func TestRemountTreeCostGrowsWithTheMounts(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir -p "$BASE/t/m1" "$BASE/t/m2"
mount --bind "$BASE/t" "$BASE/t"`, false) {
		return
	}
	byTable(t)
	tree := os.Getenv("BASE") + "/t"
	// hide mounts n filesystems below dir and then one on dir itself.
	const n = 100
	for i := range 8 * n {
		// Made now: the first remount leaves the tree read-only.
		for _, d := range []string{"/m1/", "/m2/"} {
			if err := os.Mkdir(tree+d+strconv.Itoa(i), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	hide := func(dir string, n int) {
		for i := range n {
			p := dir + "/" + strconv.Itoa(i)
			if err := unix.Mount("vol", p, "tmpfs", 0, ""); err != nil {
				t.Skipf("mount %d of %d: %v", i, n, err)
			}
		}
		if err := unix.Mount("cover", dir, "tmpfs", 0, ""); err != nil {
			t.Fatal(err)
		}
	}
	cost := func() time.Duration {
		best := time.Duration(0)
		for range 5 {
			start := time.Now()
			if err := remountTreeRO(tree, nil); err != nil {
				t.Fatal(err)
			}
			if d := time.Since(start); best == 0 || d < best {
				best = d
			}
		}
		return best
	}
	hide(tree+"/m1", n)
	small := cost()
	hide(tree+"/m2", 8*n)
	large := cost()
	t.Logf("%d hidden mounts: %v, %d: %v", n, small, 9*n, large)
	// Linear is 9 times, quadratic 81: the bound sits between them with
	// room for a loaded machine, where 4n against a bound of 8 failed.
	if large > 30*small {
		t.Errorf("nine times the hidden mounts cost %.1f times as much (%v, %v): quadratic", float64(large)/float64(small), small, large)
	}
}

// Going by the table, a mount under another one is left as it is, and
// only while it is under it: once what covered it is gone it is
// remounted like any other, also when that happens in the middle of a
// pass that would have been the last. In one call for the tree the
// kernel remounts it with the rest.
func TestUnreachableVerdictEndsWithTheTable(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir -p "$BASE/t/h/vol" "$BASE/t/x" "$BASE/t/away"
mount --bind "$BASE/t" "$BASE/t"
mount -t tmpfs vol "$BASE/t/h/vol"
mount -t tmpfs x "$BASE/t/x"`, false) {
		return
	}
	tree := os.Getenv("BASE") + "/t"
	fd, err := unix.Open(tree+"/h/vol", unix.O_PATH, 0)
	if err != nil {
		t.Fatal(err)
	}
	vol, err := mountIDOf(fd)
	unix.Close(fd)
	if err != nil {
		t.Fatal(err)
	}
	cover := func() {
		t.Helper()
		if err := unix.Mount("cover", tree+"/h", "tmpfs", 0, ""); err != nil {
			t.Fatal(err)
		}
	}
	volRO := func() bool {
		t.Helper()
		_, opts := mountByID(t, vol)
		return hasOpt(opts, "ro")
	}

	// In one call: the mount under the cover too.
	cover()
	if err := remountTreeRO(tree, nil); err != nil {
		t.Fatal(err)
	}
	if !volRO() && unix.MountSetattr(-1, "", 0, nil) != unix.ENOSYS {
		t.Error("mount_setattr left the mount under the cover writable")
	}
	if err := unix.Unmount(tree+"/h", 0); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"", "/h/vol", "/x"} {
		if err := mountFD(-1, "", mustOpenPath(t, tree+p), "", unix.MS_REMOUNT|unix.MS_BIND, ""); err != nil {
			t.Fatal(err)
		}
	}
	byTable(t)

	// A path that leads to another mount is not the mount listed, and
	// that other mount is not remounted in its place.
	reached, _, err := remountByID(mountPoint{id: vol, point: tree + "/x"}, unix.MS_RDONLY)
	if reached || err != nil || mountFlags(t, tree+"/x")&unix.ST_RDONLY != 0 {
		t.Fatalf("the mount on x remounted as another one: reached %v, err %v", reached, err)
	}

	cover()
	if err := remountTreeRO(tree, nil); err != nil {
		t.Fatal(err)
	}
	if volRO() {
		t.Fatal("the covered mount was remounted: through what path?")
	}
	if err := unix.Unmount(tree+"/h", 0); err != nil {
		t.Fatal(err)
	}
	if err := remountTreeRO(tree, nil); err != nil {
		t.Fatal(err)
	}
	if !volRO() {
		t.Error("uncovered, the mount was still taken for one out of reach and left writable")
	}

	// Moved away, the cover is the same mount with the same parent, at
	// another place.
	rw := func(paths ...string) {
		t.Helper()
		for _, p := range paths {
			if err := mountFD(-1, "", mustOpenPath(t, tree+p), "", unix.MS_REMOUNT|unix.MS_BIND, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	rw("/h/vol")
	cover()
	if err := remountTreeRO(tree, nil); err != nil {
		t.Fatal(err)
	}
	if volRO() {
		t.Fatal("the covered mount was remounted: through what path?")
	}
	if err := unix.Mount(tree+"/h", tree+"/away", "", unix.MS_MOVE, ""); err != nil {
		t.Skipf("move the cover: %v", err)
	}
	if err := remountTreeRO(tree, nil); err != nil {
		t.Fatal(err)
	}
	if !volRO() {
		t.Error("with the cover moved away, the mount was still taken for one out of reach and left writable")
	}

	// The same in the middle of a start. The first pass does not find
	// the mount on x (its directory is not there, the once), so a
	// second pass tries it again, with the covered mount already found
	// out of reach in the first; the cover goes away during that try.
	rw("/h/vol", "/x")
	cover()
	opens := 0
	walkOpenat = func(dirfd int, name string, flags int, mode uint32) (int, error) {
		if name == "x" && flags&unix.O_DIRECTORY != 0 {
			switch opens++; opens {
			case 1:
				return -1, unix.ENOENT
			case 3:
				if err := unix.Unmount(tree+"/h", 0); err != nil {
					t.Errorf("unmount the cover: %v", err)
				}
			}
		}
		return unix.Openat(dirfd, name, flags, mode)
	}
	defer func() { walkOpenat = unix.Openat }()
	if err := remountTreeRO(tree, nil); err != nil {
		t.Fatal(err)
	}
	if opens < 3 {
		t.Fatalf("the mount on x was tried %d times, want a second pass", opens)
	}
	if !volRO() {
		t.Error("uncovered during the last pass, the mount was left writable and the start went on")
	}
}

// mustOpenPath opens path O_PATH; the descriptor is left to the test's
// end.
func mustOpenPath(t *testing.T, path string) int {
	t.Helper()
	fd, err := unix.Open(path, unix.O_PATH|unix.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	return fd
}

// The swap again, with more than one mount in the directories swapped:
// a mount on a/c and another on b/c, and two stacked on a/c with a
// third on b/c. A table read while the directories change places can
// name two mounts by one path, and of the mounts at one path only one
// was remounted: the other stayed writable (83 of 300 starts under
// protect-system = strict), and the start went on.
func TestRemountTreeWhileMountsChangePlaces(t *testing.T) {
	for _, shape := range []string{"two", "stacked"} {
		t.Run(shape, func(t *testing.T) { swapShape(t, shape) })
	}
}

func swapShape(t *testing.T, shape string) {
	// The kernel hands the table out a page at a time, and what lies
	// on different pages is read at different moments: the mounts in
	// between put the ones that matter on different pages.
	const fill = `for i in 0 1 2 3 4 5 6 7 8 9; do for j in 0 1 2 3 4 5; do
mkdir -p "$BASE/fill/$1$i$j"; mount -t tmpfs fill "$BASE/fill/$1$i$j"; done; done`
	setup := `mount -t tmpfs tmpfs "$BASE"
mkdir -p "$BASE/top/u/a/c" "$BASE/top/u/b/c"
mount --bind "$BASE/top" "$BASE/top"
fill() {
` + fill + `
}
`
	if shape == "two" {
		setup += `mount -t tmpfs ONE "$BASE/top/u/a/c"
fill x
mount -t tmpfs TWO "$BASE/top/u/b/c"`
	} else {
		setup += `mount -t tmpfs LOWER "$BASE/top/u/a/c"
fill x
mount -t tmpfs COVER "$BASE/top/u/a/c"
fill y
mount -t tmpfs TWIN "$BASE/top/u/b/c"`
	}
	if !inMountNS(t, setup, false) {
		return
	}
	base := os.Getenv("BASE")
	top, a, b := base+"/top", base+"/top/u/a", base+"/top/u/b"
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	// What the service finds at the two paths must be read-only,
	// whichever mount is at which path when it looks.
	probe := `for i in 1 2 3; do for d in a b; do ( : > "$0/u/$d/c/x" ) 2>/dev/null && echo "WROTE $d/c"; done; done; echo started`
	if err := unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE); err != nil {
		t.Skipf("renameat2(RENAME_EXCHANGE): %v", err)
	}
	var stop atomic.Bool
	flipped := make(chan struct{})
	go func() {
		defer close(flipped)
		for !stop.Load() {
			unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
		}
	}()
	defer func() { stop.Store(true); <-flipped }()
	// Each start is a runner in a mount namespace of its own, as slinit
	// starts it; the renaming goes on in this one, as a user's does.
	// Once with the tree remounted in one call, once by the table.
	const starts = 150
	for _, table := range []bool{false, true} {
		if table {
			byTable(t)
		}
		swapStarts(t, starts, table, sh, probe, top)
	}
}

func swapStarts(t *testing.T, starts int, table bool, sh, probe, top string) {
	protected, refused, open := 0, 0, 0
	left := ""
	for range starts {
		out, err := runRunnerNS(t, "--read-only-path="+top, "--", sh, "-c", probe, top)
		switch {
		case err != nil && strings.Contains(out, "slinit-runner:"):
			refused++
		case err != nil || !strings.Contains(out, "started"):
			t.Fatalf("%v\n%s", err, out)
		case strings.Contains(out, "WROTE"):
			open++
			left = out
		default:
			protected++
		}
	}
	t.Logf("by the table %v: %d starts, %d protected, %d refused", table, starts, protected, refused)
	if open > 0 {
		t.Errorf("by the table %v: %d of %d starts went on with a mount left writable that a path leads to, as in:\n%s", table, open, starts, left)
	}
	// By the table a mount under another one must be shown to be out
	// of reach, which a table that changes all the time does not do:
	// with two mounts stacked every start may be refused.
	if protected == 0 && !table {
		t.Errorf("no start got through in %d tries", starts)
	}
	if !table && refused > 0 && unix.MountSetattr(-1, "", 0, nil) != unix.ENOSYS {
		t.Errorf("%d of %d starts refused, with the whole tree remounted in one call", refused, starts)
	}
}

// The same without the luck of a race: every reading of the table
// names the two mounts by one path, as one made during the swap does.
// By the table the start is then refused, and goes through once the
// table reads true; in one call the table's paths are not asked.
func TestTornTableNeverEndsARemount(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir -p "$BASE/top/u/a/c" "$BASE/top/u/b/c"
mount --bind "$BASE/top" "$BASE/top"
mount -t tmpfs ONE "$BASE/top/u/a/c"
mount -t tmpfs TWO "$BASE/top/u/b/c"`, false) {
		return
	}
	top := os.Getenv("BASE") + "/top"
	one, two := top+"/u/a/c", top+"/u/b/c"
	torn := -1 // readings left that are torn; -1 for all
	mountinfoRead = func(table string) string {
		if torn == 0 {
			return table
		}
		if torn > 0 {
			torn--
		}
		return strings.Replace(table, " "+two+" ", " "+one+" ", 1)
	}
	defer func() { mountinfoRead = nil }()
	ro := func(p string) bool { return mountFlags(t, p)&unix.ST_RDONLY != 0 }
	rw := func() {
		t.Helper()
		for _, p := range []string{top, one, two} {
			if err := mountFD(-1, "", mustOpenPath(t, p), "", unix.MS_REMOUNT|unix.MS_BIND, ""); err != nil {
				t.Fatal(err)
			}
		}
	}

	if unix.MountSetattr(-1, "", 0, nil) != unix.ENOSYS {
		if err := remountTreeRO(top, nil); err != nil {
			t.Fatalf("in one call: %v", err)
		}
		if !ro(one) || !ro(two) {
			t.Errorf("in one call: read-only %v and %v, want both", ro(one), ro(two))
		}
		rw()
	}

	byTable(t)
	err := remountTreeRO(top, nil)
	if err == nil {
		t.Errorf("by a table that names two mounts by one path the remount ended well: read-only %v and %v", ro(one), ro(two))
	} else if !strings.Contains(err.Error(), "not found at its path") {
		t.Errorf("refused with: %v", err)
	}
	rw()
	torn = 3
	if err := remountTreeRO(top, nil); err != nil {
		t.Fatalf("once the table reads true: %v", err)
	}
	if !ro(one) || !ro(two) {
		t.Errorf("once the table reads true: read-only %v and %v, want both", ro(one), ro(two))
	}
}

// The one call for a tree knows no exceptions, and protect-system =
// strict has some: what is at or below a read-write path stays as it
// was, the mount that was writable and the one that was read-only.
// They are put back by descriptor, a whole subtree at a time where
// each mount on the border between the two kinds is found at its
// path, and mount by mount where one is not (it is under another
// mount here).
func TestRemountAtOnceKeepsTheExceptions(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir -p "$BASE/top/keep" "$BASE/top/other"
mount --bind "$BASE/top" "$BASE/top"
mount -t tmpfs other "$BASE/top/other"
mount -t tmpfs keep "$BASE/top/keep"
mkdir "$BASE/top/keep/ro" "$BASE/top/keep/rw" "$BASE/top/keep/c"
mount -t tmpfs ro "$BASE/top/keep/ro"
mkdir "$BASE/top/keep/ro/below"
mount -t tmpfs below "$BASE/top/keep/ro/below"
mount -o remount,bind,ro "$BASE/top/keep/ro"
mount -t tmpfs rw "$BASE/top/keep/rw"`, false) {
		return
	}
	if unix.MountSetattr(-1, "", 0, nil) == unix.ENOSYS {
		t.Skip("no mount_setattr(2) on this kernel")
	}
	top := os.Getenv("BASE") + "/top"
	calls := 0
	mountSetattr = func(fd int, path string, flags uint, attr *unix.MountAttr) error {
		calls++
		return unix.MountSetattr(fd, path, flags, attr)
	}
	defer func() { mountSetattr = unix.MountSetattr }()
	var warned []string
	warnf = func(format string, a ...any) { warned = append(warned, fmt.Sprintf(format, a...)) }
	defer func() { warnf = warnToStderr }()
	check := func(when string, want map[string]bool) {
		t.Helper()
		for p, ro := range want {
			id, err := mountIDOf(mustOpenPath(t, top+p))
			if err != nil {
				t.Fatal(err)
			}
			if _, opts := mountByID(t, id); hasOpt(opts, "ro") != ro {
				t.Errorf("%s: %s is %s, want read-only = %v", when, top+p, opts, ro)
			}
		}
	}
	want := map[string]bool{
		"": true, "/other": true,
		"/keep": false, "/keep/rw": false, "/keep/ro": true, "/keep/ro/below": false,
	}
	if err := remountTreeRO(top, []string{top + "/keep"}); err != nil {
		t.Fatal(err)
	}
	if calls == 0 {
		t.Fatal("the tree was not remounted in one call")
	}
	check("a subtree at a time", want)

	// A read-only mount under another one, below the read-write path:
	// it is to stay read-only where what it hangs on is writable, and
	// no path leads to it.
	for p := range want {
		if err := mountFD(-1, "", mustOpenPath(t, top+p), "", unix.MS_REMOUNT|unix.MS_BIND|map[bool]uintptr{true: unix.MS_RDONLY}[p == "/keep/ro"], ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, src := range []string{"lower", "cover"} {
		if err := unix.Mount(src, top+"/keep/c", "tmpfs", 0, ""); err != nil {
			t.Fatal(err)
		}
		if src == "lower" {
			if err := mountFD(-1, "", mustOpenPath(t, top+"/keep/c"), "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	want["/keep/c"] = false
	// And a writable one under another: it cannot be put back, nothing
	// leads to it, and no warning is due.
	if err := os.Mkdir(top+"/keep/c2", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{"lower2", "cover2"} {
		if err := unix.Mount(src, top+"/keep/c2", "tmpfs", 0, ""); err != nil {
			t.Fatal(err)
		}
	}
	want["/keep/c2"] = false
	calls = 0
	if err := remountTreeRO(top, []string{top + "/keep"}); err != nil {
		t.Fatal(err)
	}
	if calls == 0 {
		t.Fatal("the tree was not remounted in one call")
	}
	check("mount by mount", want)
	if len(warned) != 0 {
		t.Errorf("warned with every mount that can be reached put back: %q", warned)
	}

	// A kept mount that is not found at its path stays read-only, and
	// that is said: the service will find it so.
	for p := range want {
		if err := mountFD(-1, "", mustOpenPath(t, top+p), "", unix.MS_REMOUNT|unix.MS_BIND|map[bool]uintptr{true: unix.MS_RDONLY}[p == "/keep/ro"], ""); err != nil {
			t.Fatal(err)
		}
	}
	rw, err := mountIDOf(mustOpenPath(t, top+"/keep/rw"))
	if err != nil {
		t.Fatal(err)
	}
	walkOpenat = func(dirfd int, name string, flags int, mode uint32) (int, error) {
		if name == "rw" {
			return -1, unix.ENOENT
		}
		return unix.Openat(dirfd, name, flags, mode)
	}
	defer func() { walkOpenat = unix.Openat }()
	if err := remountTreeRO(top, []string{top + "/keep"}); err != nil {
		t.Fatal(err)
	}
	walkOpenat = unix.Openat
	if _, opts := mountByID(t, rw); !hasOpt(opts, "ro") {
		t.Errorf("the mount that was not found is %s, want read-only", opts)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], top+"/keep/rw") {
		t.Errorf("warnings: %q, want one that names %s/keep/rw", warned, top)
	}
}

// Going by the table, a mount under another one is left alone on what
// the table says, and the table had to read the same, all of it, four
// times: a directory renamed anywhere else on the system while the
// service started made every reading differ, and the start was
// refused (11 of 300). Only the mounts on the way to the one that is
// judged count: those it hangs on, and those at its path or at a
// directory above it.
func TestCoveredMountAndAnUnrelatedRename(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir -p "$BASE/top/h/vol" "$BASE/top/g" "$BASE/else/a/m" "$BASE/else/b"
mount --bind "$BASE/top" "$BASE/top"
mount -t tmpfs vol "$BASE/top/h/vol"
mount -t tmpfs cover "$BASE/top/h"
mount -t tmpfs m "$BASE/else/a/m"`, false) {
		return
	}
	byTable(t)
	base := os.Getenv("BASE")
	top := base + "/top"
	// Every other reading shows from, a mount point, as to.
	from, to := "", ""
	reads := 0
	mountinfoRead = func(table string) string {
		if reads++; reads%2 == 0 {
			return strings.Replace(table, " "+from+" ", " "+to+" ", 1)
		}
		return table
	}
	defer func() { mountinfoRead = nil }()

	from, to = base+"/else/a/m", base+"/else/b/m"
	if err := remountTreeRO(top, nil); err != nil {
		t.Errorf("with a mount elsewhere changing its path: %v", err)
	}
	// The mount that covers it is on the way: with that one changing
	// its path nothing is known about what is under it.
	if err := mountFD(-1, "", mustOpenPath(t, top), "", unix.MS_REMOUNT|unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	from, to = top+"/h", top+"/g"
	if err := remountTreeRO(top, nil); err == nil {
		t.Error("with the covering mount changing its path the mount under it was left alone and the remount ended well")
	}
}

// Going by the table, with a directory root cannot enter on the way
// (in a user namespace, /run/docker of the host): the mounts below it
// are out of reach, the one the path leads to and also the one under
// a bind of a directory above, which the path does not even lead to.
// Since every mount of the tree counts, that second one failed the
// start: its path could not be followed as far as the mount in its
// way (read-write-paths = /run with no-exec-paths = / on such a host).
func TestCoveredMountBehindADirectoryRootCannotEnter(t *testing.T) {
	if !inMountNS(t, `mount -t tmpfs tmpfs "$BASE"
mkdir -p "$BASE/top/r/d/m"
mount --bind "$BASE/top" "$BASE/top"
mount -t tmpfs m "$BASE/top/r/d/m"
mount --rbind "$BASE/top/r" "$BASE/top/r"`, false) {
		return
	}
	byTable(t)
	top := os.Getenv("BASE") + "/top"
	walkOpenat = func(dirfd int, name string, flags int, mode uint32) (int, error) {
		if name == "d" {
			return -1, unix.EACCES
		}
		return unix.Openat(dirfd, name, flags, mode)
	}
	defer func() { walkOpenat = unix.Openat }()
	if err := remountTreeRO(top, nil); err != nil {
		t.Errorf("with the mounts behind a directory that cannot be entered: %v", err)
	}
	if mountFlags(t, top+"/r")&unix.ST_RDONLY == 0 {
		t.Error("the bind in front of them was not remounted")
	}
}
