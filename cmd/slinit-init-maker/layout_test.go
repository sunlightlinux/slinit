package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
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

// Each step needs the one before it; the gettys wait for the mounts, so a
// login finds its home, but start without them too.
func TestMountOrder(t *testing.T) {
	dir := generate(t)
	for name, want := range map[string][2][]string{
		"fsck":          {{"system-init"}, nil},
		"root-rw":       {{"fsck"}, nil},
		"system-mounts": {{"root-rw"}, nil},
		"swap":          {{"root-rw"}, {"system-mounts"}},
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

// The command of fsck, run with a stand-in for fsck(8): what it is asked,
// and which of its results let the boot go on.
func TestFsckCommand(t *testing.T) {
	d := parse(t, generate(t), "fsck")
	if d.StartTimeout != 0 {
		t.Errorf("start-timeout %v: a long check would be killed", d.StartTimeout)
	}
	if _, err := os.Stat("/etc/fstab"); err != nil {
		t.Skip("no /etc/fstab here")
	}
	bin := t.TempDir()
	args := filepath.Join(bin, "args")
	run := func(status string) int {
		t.Helper()
		script := "#!/bin/sh\necho \"$*\" > " + args + "\nexit " + status + "\n"
		if err := os.WriteFile(filepath.Join(bin, "fsck"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(d.Command[0], d.Command[1:]...)
		cmd.Env = []string{"PATH=" + bin}
		cmd.Run()
		return cmd.ProcessState.ExitCode()
	}
	for status, want := range map[string]int{"0": 0, "1": 0, "2": 2, "4": 4, "8": 8} {
		if got := run(status); got != want {
			t.Errorf("fsck status %s: the service ends with %d, want %d", status, got, want)
		}
	}
	want := "-A -T -a -t noopts=_netdev\n"
	if exec.Command("/bin/sh", "-c", "[ -w / ]").Run() == nil { // as root
		want = "-A -T -a -R -t noopts=_netdev\n"
	}
	if got, _ := os.ReadFile(args); string(got) != want {
		t.Errorf("fsck was called with %q, want %q", got, want)
	}
	os.Remove(filepath.Join(bin, "fsck"))
	cmd := exec.Command(d.Command[0], d.Command[1:]...)
	cmd.Env = []string{"PATH=" + bin}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("without fsck: %v: %s", err, out)
	}
}
