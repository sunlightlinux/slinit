package process

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nstest"
)

// A network or IPC namespace of the service's own brings a mount
// namespace with it, unless namespace-mount = no is written out or there
// is no runner to mount anything in it.
func TestImpliesMountNS(t *testing.T) {
	for _, c := range []struct {
		flags uintptr
		host  bool
		want  bool
	}{
		{syscall.CLONE_NEWNET, false, true},
		{syscall.CLONE_NEWIPC, false, true},
		{syscall.CLONE_NEWNET | syscall.CLONE_NEWIPC, true, false},
		{syscall.CLONE_NEWUTS | syscall.CLONE_NEWPID, false, false},
		{0, false, false},
	} {
		if got := ImpliesMountNS(c.flags, c.host); got != c.want {
			t.Errorf("ImpliesMountNS(%#x, %v) = %v; want %v", c.flags, c.host, got, c.want)
		}
	}
}

// Only a mount namespace that nothing else asked for is optional.
func TestMountNSImplied(t *testing.T) {
	for flags, want := range map[uintptr]bool{
		syscall.CLONE_NEWNET:                       true,
		syscall.CLONE_NEWNET | syscall.CLONE_NEWNS: false,
	} {
		p := ExecParams{Cloneflags: flags, RunnerPath: "/sbin/slinit-runner", Command: []string{"/bin/true"}}
		p.implyMountNS()
		if p.Cloneflags&syscall.CLONE_NEWNS == 0 {
			t.Errorf("%#x: no mount namespace", flags)
		}
		if got := strings.Contains(strings.Join(wrapWithRunner(p), " "), "--private-mounts-optional"); got != want {
			t.Errorf("%#x: --private-mounts-optional %v; want %v", flags, got, want)
		}
	}
}

func TestOwnAPIFSArgs(t *testing.T) {
	const ns, net, ipc = syscall.CLONE_NEWNS, syscall.CLONE_NEWNET, syscall.CLONE_NEWIPC
	for _, c := range []struct {
		name        string
		p           ExecParams
		sys, mqueue bool
	}{
		{"both", ExecParams{Cloneflags: ns | net | ipc}, true, true},
		{"net", ExecParams{Cloneflags: ns | net}, true, false},
		{"ipc", ExecParams{Cloneflags: ns | ipc}, false, true},
		{"the host's mounts", ExecParams{Cloneflags: net | ipc, HostMounts: true}, false, false},
		{"joined", ExecParams{Cloneflags: ns | net | ipc, NetworkNamespacePath: "/run/netns/x",
			IPCNamespacePath: "/proc/2/ns/ipc"}, false, false},
	} {
		c.p.Command, c.p.RunnerPath = []string{"/bin/true"}, "/sbin/slinit-runner"
		args := " " + strings.Join(wrapWithRunner(c.p), " ") + " "
		if got := strings.Contains(args, " --private-sys "); got != c.sys {
			t.Errorf("%s: --private-sys %v; want %v (%s)", c.name, got, c.sys, args)
		}
		if got := strings.Contains(args, " --private-mqueue "); got != c.mqueue {
			t.Errorf("%s: --private-mqueue %v; want %v (%s)", c.name, got, c.mqueue, args)
		}
	}
}

// What a service with namespace-net and namespace-ipc finds in /sys and
// /dev/mqueue: its own namespaces', with the file systems below the old
// /sys still there, alone and under a sandbox that mounts over both.
func TestOwnAPIFSInNamespaces(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	if out, err := exec.Command("unshare", "--mount", "--net", "--ipc", "sh", "-c",
		"mount -t sysfs sysfs /mnt && mount -t mqueue mqueue /mnt").CombinedOutput(); err != nil {
		t.Skipf("no sysfs or mqueue may be mounted here: %v %s", err, out)
	}
	if out, err := exec.Command("mountpoint", "/dev/mqueue").CombinedOutput(); err != nil {
		t.Skipf("no /dev/mqueue here: %v %s", err, out)
	}
	// The interfaces, the mqueue's device, whether /sys is read-only (the
	// options of the last mount there), and the mounts below it with the
	// device found there: in a user namespace the old /sys stays under the
	// new one, and mountinfo lists its mounts whether they were kept or not.
	const script = `{ ls /sys/class/net | tr '\n' ,; echo; stat -c %d /dev/mqueue; ` +
		`awk '$5 == "/sys" { o = substr($6, 1, 2) } END { print o }' /proc/self/mountinfo; ` +
		`cut -d' ' -f5 /proc/self/mountinfo | grep '^/sys/' | sort -u | ` +
		`while read -r p; do printf %s, "$p:$(stat -c %d "$p")"; done; } > "$OUT"`
	host := strings.Fields(runPrivate(t, ExecParams{}, script))
	if len(host) != 4 || host[2] != "rw" || host[0] == "lo," {
		t.Skipf("the host has no interface or nothing below /sys: %q", host)
	}
	runner := buildRunner(t)
	// Replacing /sys needs / to be a slave; it ends shared, so that the
	// service's mounts reach the namespaces it makes itself.
	shared := runPrivate(t, ExecParams{Cloneflags: syscall.CLONE_NEWNET, RunnerPath: runner},
		`awk '$5 == "/" && / shared:/ { print "shared" }' /proc/self/mountinfo > "$OUT"`)
	if shared != "shared" {
		t.Errorf("/ in the service's mount namespace: %q; want shared", shared)
	}
	const both = syscall.CLONE_NEWNET | syscall.CLONE_NEWIPC
	for _, c := range []struct {
		name string
		p    ExecParams
		own  bool
		ro   string
	}{
		{"alone", ExecParams{Cloneflags: both}, true, "rw"},
		{"sandbox", ExecParams{Cloneflags: both | syscall.CLONE_NEWNS, PrivateDevices: true, ProtectSystem: "full"}, true, "rw"},
		{"private-pids", ExecParams{Cloneflags: both, PrivatePIDs: true}, true, "rw"},
		{"protect-kernel-tunables", ExecParams{Cloneflags: both | syscall.CLONE_NEWNS, ProtectKernelTunables: true}, true, "ro"},
		{"read-only-paths=/sys", ExecParams{Cloneflags: both | syscall.CLONE_NEWNS, ReadOnlyPaths: []string{"/sys"}}, true, "ro"},
		{"namespace-mount=no", ExecParams{Cloneflags: both, HostMounts: true}, false, "rw"},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.p.RunnerPath = runner
			got := strings.Fields(runPrivate(t, c.p, script))
			if len(got) != 4 {
				t.Fatalf("the service printed %q", got)
			}
			if own := got[0] == "lo,"; own != c.own {
				t.Errorf("/sys/class/net = %s, the host's %s; its own: want %v", got[0], host[0], c.own)
			}
			if own := got[1] != host[1]; own != c.own {
				t.Errorf("/dev/mqueue is device %s, the host's %s; its own: want %v", got[1], host[1], c.own)
			}
			if got[2] != c.ro {
				t.Errorf("/sys is %s; want %s", got[2], c.ro)
			}
			if got[3] != host[3] {
				t.Errorf("mounted below /sys: %s; the host has %s", got[3], host[3])
			}
		})
	}
}

// A /sys that is read-only, as in many containers, does not become
// writable by being replaced.
func TestOwnSysStaysReadOnly(t *testing.T) {
	unshare := []string{"--user", "--map-root-user", "--mount", "--net"}
	if out, err := exec.Command("unshare", append(unshare, "sh", "-c",
		"mount -o remount,bind,ro /sys && mount -t sysfs sysfs /mnt")...).CombinedOutput(); err != nil {
		t.Skipf("no sysfs may be mounted here: %v %s", err, out)
	}
	runner := buildRunner(t)
	for _, sandbox := range []string{"", "--protect-system=yes"} {
		script := `mount -o remount,bind,ro /sys && exec "$0" --private-mounts --private-sys ` + sandbox + ` -- /bin/sh -c '` +
			`ls /sys/class/net; awk "\$5 == \"/sys\" { o = substr(\$6, 1, 2) } END { print o }" /proc/self/mountinfo'`
		out, err := exec.Command("unshare", append(unshare, "sh", "-c", script, runner)...).CombinedOutput()
		if err != nil || string(out) != "lo\nro\n" {
			t.Errorf("%q: %v, the service printed %q; want its own lo and a read-only /sys", sandbox, err, out)
		}
	}
}

// Where it allows no mount at all and / is shared, nothing may be mounted;
// a namespace that only namespace-net brought does not fail the start.
func TestOwnAPIFSNoMountAtAll(t *testing.T) {
	unshare := []string{"--user", "--map-root-user", "--mount", "--net", "sh", "-c",
		`mount --make-rshared / && exec setpriv --bounding-set=-sys_admin "$@"`, "sh"}
	if out, err := exec.Command("unshare", append(unshare, "true")...).CombinedOutput(); err != nil {
		t.Skipf("no user namespace or setpriv here: %v %s", err, out)
	}
	runner := buildRunner(t)
	run := func(flags ...string) (string, error) {
		args := append(append(unshare, runner, "--private-mounts", "--private-credentials=none"), flags...)
		out, err := exec.Command("unshare", append(args, "--", "/bin/sh", "-c", "echo ran")...).CombinedOutput()
		return string(out), err
	}
	out, err := run("--private-mounts-optional", "--private-sys", "--private-mqueue")
	if err != nil || !strings.HasSuffix(out, "ran\n") {
		t.Errorf("the service did not start: %v\n%s", err, out)
	}
	if !strings.Contains(out, "stay the host's") {
		t.Errorf("nothing said about it:\n%s", out)
	}
	if out, err := run(); err == nil || strings.Contains(out, "ran\n") {
		t.Errorf("namespace-mount = yes started with its mounts still shared:\n%s", out)
	}
}

// Where the environment allows neither mount (here namespaces that belong
// to another user namespace, as in many containers) the service starts,
// with the /sys and /dev/mqueue it finds, and the runner says so.
func TestOwnAPIFSNotAllowed(t *testing.T) {
	unshare := []string{"--user", "--map-root-user", "--mount"}
	if out, err := exec.Command("unshare", append(unshare, "true")...).CombinedOutput(); err != nil {
		t.Skipf("no user namespace here: %v %s", err, out)
	}
	runner := buildRunner(t)
	for _, sandbox := range []string{"", "--protect-system=yes"} {
		args := append(append([]string{}, unshare...), runner, "--private-mounts", "--private-sys", "--private-mqueue")
		if sandbox != "" {
			args = append(args, sandbox)
		}
		out, err := exec.Command("unshare", append(args, "--", "/bin/sh", "-c", "ls /sys/class/net > /dev/null && echo ran")...).CombinedOutput()
		if err != nil || !strings.HasSuffix(string(out), "ran\n") {
			t.Fatalf("%q: the service did not start: %v\n%s", sandbox, err, out)
		}
		if !strings.Contains(string(out), "slinit-runner: namespace-net: no sysfs of the namespace's own") {
			t.Errorf("%q: nothing said about /sys:\n%s", sandbox, out)
		}
		if _, err := exec.Command("mountpoint", "/dev/mqueue").CombinedOutput(); err == nil &&
			!strings.Contains(string(out), "slinit-runner: namespace-ipc: ") {
			t.Errorf("%q: nothing said about /dev/mqueue:\n%s", sandbox, out)
		}
	}
}

// A service that only namespace-ipc sends through the runner is the process
// a direct start makes, and fails to start for the same reason; all it sees
// of the runner is the /dev/mqueue of its namespace.
func TestIPCThroughTheRunnerIsTheSame(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	runner := buildRunner(t)
	dir := openDir(t)
	show := `id -u; id -G; pwd; echo "$0 $*"; umask; ulimit -Sa; ulimit -Ha; ls /proc/self/fd; ` +
		// Not the values, which may be secrets, in a test's log.
		`env | sed -n 's/^\([A-Za-z_]*\)=.*/name \1/p' | sort; env | sort | cksum; ` +
		`cat /proc/$$/comm /proc/$$/oom_score_adj; set -- $(cat /proc/$$/stat); ` +
		`[ "$5" = $$ ] && echo leader; [ "$6" = $$ ] && echo session; echo "tty $7 nice ${19}"; ` +
		`grep -E '^(Sig|Shd|Cap|NoNew|Groups|Seccomp:)' /proc/self/status`
	script := writeProgram(t, filepath.Join(dir, "show"), "#!/bin/sh\n"+show+"\n", 0o755)
	umask := uint32(0o27)
	// Two ranges: the test's own namespace may have root on its own.
	ids := []syscall.SysProcIDMap{{ContainerID: 0, HostID: 0, Size: 1}, {ContainerID: 1, HostID: 1, Size: 100}}
	for name, c := range map[string]struct {
		p      ExecParams
		direct bool // not through the runner
	}{
		"a script":               {p: ExecParams{Command: []string{script, "a", "b c"}}},
		"a name in the PATH":     {p: ExecParams{Command: []string{"sh", "-c", show, "x"}}},
		"a name in its own PATH": {p: ExecParams{Command: []string{"show"}, Env: []string{"PATH=" + dir + ":/usr/bin:/bin"}}},
		"argv[0]":                {p: ExecParams{Command: []string{"/bin/sh", "-c", "cat /proc/$$/cmdline; echo $0"}, Argv0: "other"}},
		"a directory":            {p: ExecParams{Command: []string{"./show"}, WorkingDir: dir}},
		"its environment":        {p: ExecParams{Command: []string{script}, Env: []string{"A=b", "EMPTY="}}},
		"umask":                  {p: ExecParams{Command: []string{script}, Umask: &umask}},
		"a session":              {p: ExecParams{Command: []string{script}, NewSession: true}},
		"groups":                 {p: ExecParams{Command: []string{script}, RunAsGID: 5, SupplementaryGIDs: []uint32{3, 4}}},
		"another user":           {p: ExecParams{Command: []string{script}, RunAsUID: 1, RunAsGID: 2}},
		"ambient capabilities":   {p: ExecParams{Command: []string{script}, AmbientCaps: []uintptr{10}}},
		"a user namespace": {p: ExecParams{Command: []string{script}, Cloneflags: syscall.CLONE_NEWUSER,
			UidMappings: ids, GidMappings: ids}},
		"a user namespace without root": {direct: true, p: ExecParams{Command: []string{script}, RunAsUID: 1, RunAsGID: 1,
			Cloneflags: syscall.CLONE_NEWUSER, UidMappings: ids[1:], GidMappings: ids[1:]}},
		"an exit status":      {p: ExecParams{Command: []string{"/bin/sh", "-c", "exit 2"}}},
		"a missing one":       {p: ExecParams{Command: []string{"/nonexistent/prog"}}},
		"a missing name":      {p: ExecParams{Command: []string{"no-such-command-here"}}},
		"not executable":      {p: ExecParams{Command: []string{writeProgram(t, filepath.Join(dir, "plain"), "#!/bin/sh\n", 0o644)}}},
		"not a program":       {p: ExecParams{Command: []string{writeProgram(t, filepath.Join(dir, "junk"), "junk\n", 0o755)}}},
		"no interpreter":      {p: ExecParams{Command: []string{writeProgram(t, filepath.Join(dir, "interp"), "#!/nonexistent/sh\n", 0o755)}}},
		"a missing directory": {p: ExecParams{Command: []string{script}, WorkingDir: "/nonexistent"}},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(runner string, command ...string) string {
				out, err := os.Create(filepath.Join(t.TempDir(), "out"))
				if err != nil {
					t.Fatal(err)
				}
				defer out.Close()
				p := c.p
				p.Cloneflags |= syscall.CLONE_NEWIPC
				p.RunnerPath, p.OutputPipe, p.Warn = runner, out, func(string) {}
				if command != nil {
					p.Command, p.WorkingDir, p.Argv0 = command, "", ""
				}
				_, ch, err := StartProcess(p)
				how := "started"
				if err != nil {
					how = err.Error()
				} else if e := <-ch; e.ExecErr != nil {
					how = e.ExecErr.Error()
				} else {
					how += " " + e.Status.Signal().String() + " " + string(rune('0'+e.Status.ExitStatus()))
				}
				b, _ := os.ReadFile(out.Name())
				return how + "\n" + string(b)
			}
			if direct, through := run(""), run(runner); direct != through {
				t.Errorf("directly, and through the runner:\n%s", differing(direct, through))
			}
			if fi, err := os.Stat("/dev/mqueue"); err != nil || !fi.IsDir() {
				return
			}
			mq := []string{"/usr/bin/stat", "-c", "%d", "/dev/mqueue"}
			if own := run("", mq...) != run(runner, mq...); own == c.direct {
				t.Errorf("a /dev/mqueue of its own: %v, want %v", own, !c.direct)
			}
		})
	}
}

// With a runner that does not say when its exec failed, namespace-ipc alone
// starts the service without it.
func TestIPCNeedsRunner(t *testing.T) {
	emptyCgroups(t)
	dir := t.TempDir()
	now := fakeRunner(t, filepath.Join(dir, "now"), true)
	const ipc = syscall.CLONE_NEWIPC
	for _, c := range []struct {
		name string
		p    ExecParams
		want bool
	}{
		{"namespace-ipc", ExecParams{RunnerPath: now, Cloneflags: ipc}, true},
		{"not asked for", ExecParams{RunnerPath: now}, false},
		{"namespace-mount = no", ExecParams{RunnerPath: now, Cloneflags: ipc, HostMounts: true}, false},
		{"a chroot", ExecParams{RunnerPath: now, Cloneflags: ipc, Chroot: "/srv"}, false},
		{"no runner", ExecParams{Cloneflags: ipc}, false},
		{"an older runner", ExecParams{RunnerPath: fakeRunner(t, filepath.Join(dir, "old"), false), Cloneflags: ipc}, false},
	} {
		if got := ipcNeedsRunner(c.p); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
