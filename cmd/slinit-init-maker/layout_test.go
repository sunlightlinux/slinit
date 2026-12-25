package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// generate writes the default layout and returns its directory.
func generate(t *testing.T) string {
	t.Helper()
	c := DefaultConfig()
	c.OutputDir = filepath.Join(t.TempDir(), "boot.d")
	c.GettyCount, c.GettyCmd = 1, "/bin/sh"
	files, err := Plan(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WriteAll(c, files); err != nil {
		t.Fatal(err)
	}
	return c.OutputDir
}

// The kernel command line of the README named no directory, so slinit read
// /etc/slinit.d and found no service. It must lead to a layout that
// slinit-check passes, by the command the README gives for that.
func TestReadmeCommandLines(t *testing.T) {
	dir := generate(t)
	readme, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	line := func(prefix string) []string {
		for _, l := range strings.Split(string(readme), "\n") {
			if strings.HasPrefix(l, "    "+prefix) {
				return strings.Fields(l)
			}
		}
		t.Fatalf("no line %q in README.md", prefix)
		return nil
	}
	kernel := line("init=")
	want := []string{"init=/sbin/slinit", "--", "--services-dir", dir, "--service", "boot", "--env-file", dir + "/env"}
	if !slices.Equal(kernel, want) {
		t.Errorf("kernel command line %q, want %q", kernel, want)
	}
	check := line("slinit-check")
	bin := filepath.Join(t.TempDir(), "slinit-check")
	if out, err := exec.Command("go", "build", "-o", bin, "../slinit-check").CombinedOutput(); err != nil {
		t.Skipf("cannot build slinit-check: %v\n%s", err, out)
	}
	out, err := exec.Command(bin, check[1:]...).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Checking service: boot") {
		t.Errorf("%q: %v\n%s", check, err, out)
	}
}

// Only a failed check of the root holds back the rest: a root that cannot
// be made writable keeps neither the mounts nor the swap away. The gettys
// wait for the mounts, so a login finds its home, but start without them.
func TestMountOrder(t *testing.T) {
	dir := generate(t)
	for name, want := range map[string][2][]string{
		"fsck-root":     {{"system-init"}, nil},
		"root-rw":       {{"fsck-root"}, nil},
		"fsck":          {{"fsck-root"}, nil},
		"system-mounts": {{"fsck"}, {"root-rw"}},
		"swap":          {{"fsck-root"}, {"root-rw", "system-mounts"}},
		"getty-tty1":    {{"system-init"}, {"system-mounts"}},
	} {
		d := parse(t, dir, name)
		if !slices.Equal(d.DependsOn, want[0]) || !slices.Equal(d.WaitsFor, want[1]) {
			t.Errorf("%s: depends on %q, waits for %q, want %q", name, d.DependsOn, d.WaitsFor, want)
		}
	}
}

func parse(t *testing.T, dir, name string) *config.ServiceDescription {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d, err := config.Parse(f, name, f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// checkRun runs the command of a check service with stand-ins for fsck(8),
// /etc/fstab and /proc/mounts. It returns the exit status and the calls.
func checkRun(t *testing.T, name, fstab, mounts, fsck string) (int, string) {
	t.Helper()
	d := parse(t, generate(t), name)
	if d.StartTimeout != 0 {
		t.Errorf("%s: start-timeout %v: a long check would be killed", name, d.StartTimeout)
	}
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	files := map[string]string{"fstab": fstab, "mounts": mounts}
	if fsck != "" {
		files["fsck"] = "#!/bin/sh\n[ \"$1\" = --version ] || echo \"$*\" >> " + calls + "\n" + strings.Replace(fsck, "exit ", "echo '*** a word' >&2; exit ", 1)
		files["fsck.ext4"] = "#!/bin/sh\n"
	}
	for f, text := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	command := strings.NewReplacer("/etc/fstab", filepath.Join(dir, "fstab"),
		"/proc/mounts", filepath.Join(dir, "mounts"), "/dev/console", filepath.Join(dir, "console")).Replace(d.Command[2])
	cmd := exec.Command(d.Command[0], d.Command[1], command)
	cmd.Env = []string{"PATH=" + dir}
	out, _ := cmd.CombinedOutput()
	t.Logf("%s: %s", name, out)
	// What it says is for whoever has to repair the filesystem: it went to
	// /dev/null. "***" must not become the names of files.
	if d.LogType != service.LogToJournal {
		t.Errorf("%s: log-type %v, want journal", name, d.LogType)
	}
	console, _ := os.ReadFile(filepath.Join(dir, "console"))
	if string(console) != string(out) {
		t.Errorf("%s: %q on the console, %q in the journal", name, console, out)
	}
	if status := cmd.ProcessState.ExitCode(); status != 0 &&
		(!strings.HasPrefix(string(out), "*** a word\n") || !strings.Contains(string(out), fmt.Sprintf("%s: status %d: ", name, status))) {
		t.Errorf("%s: failed with status %d and said %q", name, status, out)
	}
	got, _ := os.ReadFile(calls)
	return cmd.ProcessState.ExitCode(), string(got)
}

const (
	testFstab = "# <file system> <mount> <type>\nUUID=1 / ext4 defaults 0 1\n/dev/b /boot vfat defaults 0 2\ntmpfs /tmp tmpfs defaults 0 0\n"
	rootRO    = "rootfs / rootfs rw 0 0\n/dev/a / ext4 ro,relatime 0 0\ntmpfs /tmp tmpfs rw 0 0\n"
	rootRW    = "/dev/a / ext4 rw,errors=remount-ro 0 0\n"
)

// The root is checked alone, and only while it is read-only. "test -w /"
// says yes to root on a read-only one in some shells.
func TestFsckRootCommand(t *testing.T) {
	const call = "-T -a /\n"
	for _, c := range []struct {
		name, fstab, mounts, fsck string
		status                    int
		calls                     string
	}{
		{"clean", testFstab, rootRO, "exit 0", 0, call},
		{"repaired", testFstab, rootRO, "exit 1", 0, call},
		{"repaired, reboot", testFstab, rootRO, "exit 3", 3, call},
		{"errors left", testFstab, rootRO, "exit 4", 4, call},
		{"writable", testFstab, rootRW, "exit 4", 0, ""},
		{"no pass number", "/dev/a / ext4 defaults\n", rootRO, "exit 4", 0, ""},
		{"not in fstab", "", rootRO, "exit 4", 0, ""},
		{"no newline at the end", "/dev/a / ext4 defaults 0 1", rootRO, "exit 4", 4, call},
		{"no fsck", testFstab, rootRO, "", 0, ""},
		{"no fsck.xfs", testFstab, "/dev/a / xfs ro 0 0\n", "exit 8", 0, ""},
	} {
		if status, calls := checkRun(t, "fsck-root", c.fstab, c.mounts, c.fsck); status != c.status || calls != c.calls {
			t.Errorf("%s: status %d, fsck called with %q, want %d, %q", c.name, status, calls, c.status, c.calls)
		}
	}
}

// Of the others, none that is mounted: after a soft reboot, or when the
// service is started again, fsck.vfat would write to a /boot in use.
// busybox fsck does not see to that itself.
func TestFsckCommand(t *testing.T) {
	const (
		ul       = "[ \"$1\" = --version ] && echo fsck from util-linux 2.41 && exit\n"
		ulCall   = "-A -R -M -T -a -t noopts=_netdev,noopts=noauto\n"
		bbCall   = "-A -R -T -a -t noopts=_netdev,noopts=noauto,noopts=nofail\n"
		bbNofail = "-A -R -T -a -t noopts=_netdev,noopts=noauto,opts=nofail\n"
		nofail   = "case \"$*\" in *,opts=nofail) exit "
	)
	for _, c := range []struct {
		name, mounts, fsck string
		status             int
		calls              string
	}{
		{"clean", rootRW, ul + "exit 0", 0, ulCall},
		{"repaired", rootRW, ul + "exit 1", 0, ulCall},
		{"errors left", rootRW, ul + "exit 4", 4, ulCall},
		{"mounted, util-linux", rootRW + "/dev/b /boot vfat rw 0 0\n", ul + "exit 0", 0, ulCall},
		{"busybox", rootRW, "exit 0", 0, bbCall + bbNofail},
		{"busybox, errors left", rootRW, "exit 4", 4, bbCall + bbNofail},
		{"busybox, a nofail device missing", rootRW, nofail + "8;; esac", 0, bbCall + bbNofail},
		{"busybox, errors on a nofail device", rootRW, nofail + "4;; esac", 4, bbCall + bbNofail},
		{"busybox, mounted", rootRW + "/dev/b /boot vfat rw 0 0\n", "exit 0", 0, ""},
		{"no fsck", rootRW, "", 0, ""},
	} {
		if status, calls := checkRun(t, "fsck", testFstab, c.mounts, c.fsck); status != c.status || calls != c.calls {
			t.Errorf("%s: status %d, fsck called with %q, want %d, %q", c.name, status, calls, c.status, c.calls)
		}
	}
}

// What is mounted is found however /etc/fstab writes it, and only that: fsck
// -a went over a mounted "/boot/", or one with a space in its name.
func TestFsckFindsMounted(t *testing.T) {
	const mounts = rootRW + "/dev/b /boot vfat rw 0 0\n/dev/c /my\\040disk vfat rw 0 0\n"
	for fstab, mounted := range map[string]bool{
		"/dev/b /boot vfat defaults 0 2\n":         true,
		"/dev/b /boot/ vfat defaults 0 2\n":        true,
		"/dev/c /my\\040disk vfat defaults 0 2\n":  true,
		"/dev/c /my\\040disk/ vfat defaults 0 2\n": true,
		"/dev/b /boot vfat defaults 0 2":           true, // no newline
		"/dev/d /boo? vfat defaults 0 2\n":         false,
		"/dev/d /boot/efi vfat defaults 0 2\n":     false,
		"/dev/d /my vfat defaults 0 2\n":           false,
	} {
		status, calls := checkRun(t, "fsck", fstab, mounts, "exit 0")
		if status != 0 || (calls == "") != mounted {
			t.Errorf("%q: status %d, fsck called with %q, mounted: %v", fstab, status, calls, mounted)
		}
	}
}

// A last line without a newline, of fsck's, is said too.
func TestFsckLastLine(t *testing.T) {
	d := parse(t, generate(t), "fsck-root")
	dir := t.TempDir()
	for f, text := range map[string]string{"fstab": testFstab, "mounts": rootRO, "fsck.ext4": "#!/bin/sh\n",
		"fsck": "#!/bin/sh\nprintf 'one\\ntwo words'\n"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	command := strings.NewReplacer("/etc/fstab", filepath.Join(dir, "fstab"),
		"/proc/mounts", filepath.Join(dir, "mounts"), "/dev/console", filepath.Join(dir, "console")).Replace(d.Command[2])
	cmd := exec.Command(d.Command[0], d.Command[1], command)
	cmd.Env = []string{"PATH=" + dir}
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "one\ntwo words\n" {
		t.Errorf("%v, said %q", err, out)
	}
}
