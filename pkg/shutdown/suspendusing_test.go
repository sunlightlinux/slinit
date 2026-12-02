package shutdown

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// sleepTool writes an executable program that logs its name, its
// arguments and SYSTEMD_SLEEP_ACTION to log, then runs body.
func sleepTool(t *testing.T, dir, name, log, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	script := "#!/bin/sh\necho \"" + name + " [$*] $SYSTEMD_SLEEP_ACTION\" >> " + log + "\n" + body + "\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func readLog(t *testing.T, p string) []string {
	t.Helper()
	b, _ := os.ReadFile(p)
	s := strings.TrimSpace(string(b))
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// The programs run between the hooks in place of the write: the first
// to exit 0 ends it, with no arguments and the hooks' action variable;
// one that fails hands over to the next; none succeeding, the state is
// written after all, as elogind's execute_external falls back.
func TestSuspendUsing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		exits   []string // each program's exit status
		want    []string // the log, hooks included
		written bool
	}{
		{"first succeeds", []string{"0", "0"},
			[]string{"pre", "a [] suspend", "post"}, false},
		{"second succeeds", []string{"1", "0"},
			[]string{"pre", "a [] suspend", "b [] suspend", "post"}, false},
		{"none succeeds", []string{"1", "3"},
			[]string{"pre", "a [] suspend", "b [] suspend", "post"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := withFakePowerState(t, "freeze mem disk")
			log := withSleepHook(t, `echo "$1" >> @LOG@`)
			dir := t.TempDir()
			a := sleepTool(t, dir, "a", log, "exit "+tc.exits[0])
			b := sleepTool(t, dir, "b", log, "exit "+tc.exits[1])

			if err := SuspendUsing("mem", []string{a, b}, nil); err != nil {
				t.Fatalf("SuspendUsing: %v", err)
			}
			if got := readLog(t, log); strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("ran %q, want %q", got, tc.want)
			}
			data, _ := os.ReadFile(state)
			if written := strings.TrimSpace(string(data)) == "mem"; written != tc.written {
				t.Errorf("state written %v, want %v (%q)", written, tc.written, data)
			}
		})
	}
}

// A hibernation and a hybrid sleep tell their programs which, as the
// hooks are told.
func TestSuspendUsingHibernateAction(t *testing.T) {
	withFakePowerState(t, "mem disk")
	log := filepath.Join(t.TempDir(), "log")
	tool := sleepTool(t, t.TempDir(), "h", log, "exit 0")
	if err := SuspendUsing("disk", []string{tool}, nil); err != nil {
		t.Fatal(err)
	}
	if got := readLog(t, log); len(got) != 1 || got[0] != "h [] hibernate" {
		t.Errorf("ran %q, want [h [] hibernate]", got)
	}
}

// One that hangs is killed at the bound and the sleep fails with
// nothing written and nothing more tried: it may have slept already.
// The post hook still runs.
func TestSuspendUsingTimeout(t *testing.T) {
	state := withFakePowerState(t, "freeze mem disk")
	log := withSleepHook(t, `echo "$1" >> @LOG@`)
	prev := sleepToolTimeout
	sleepToolTimeout = 300 * time.Millisecond
	t.Cleanup(func() { sleepToolTimeout = prev })
	dir := t.TempDir()
	a := sleepTool(t, dir, "a", log, "sleep 30")
	b := sleepTool(t, dir, "b", log, "exit 0")

	start := time.Now()
	err := SuspendUsing("mem", []string{a, b}, nil)
	if err == nil || !strings.Contains(err.Error(), "did not finish") {
		t.Fatalf("err %v, want the timeout", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("took %s: the bound did not hold", time.Since(start))
	}
	if got := readLog(t, log); strings.Join(got, "|") != "pre|a [] suspend|post" {
		t.Errorf("ran %q, want pre, a, post", got)
	}
	if data, _ := os.ReadFile(state); strings.TrimSpace(string(data)) == "mem" {
		t.Error("the state was written after a program timed out")
	}
}

// A program PID 1 does not trust, or that is not there, is skipped like
// one that failed; one that is not an absolute clean path refuses the
// request before any hook runs.
func TestSuspendUsingRefusals(t *testing.T) {
	state := withFakePowerState(t, "freeze mem disk")
	log := withSleepHook(t, `echo "$1" >> @LOG@`)
	dir := t.TempDir()
	bad := sleepTool(t, dir, "bad", log, "exit 0")
	good := sleepTool(t, dir, "good", log, "exit 0")
	prev := hookFileTrusted
	hookFileTrusted = func(_ string, fi os.FileInfo) bool { return fi.Name() != "bad" }
	t.Cleanup(func() { hookFileTrusted = prev })

	if err := SuspendUsing("mem", []string{filepath.Join(dir, "absent"), bad, good}, nil); err != nil {
		t.Fatal(err)
	}
	if got := readLog(t, log); strings.Join(got, "|") != "pre|good [] suspend|post" {
		t.Errorf("ran %q, want only good between the hooks", got)
	}

	os.Remove(log)
	for _, p := range []string{"good", dir + "/../x/good", ""} {
		if err := SuspendUsing("mem", []string{p}, nil); err == nil {
			t.Errorf("program %q accepted", p)
		}
	}
	if got := readLog(t, log); len(got) != 0 {
		t.Errorf("a refused request ran %q", got)
	}
	if data, _ := os.ReadFile(state); strings.TrimSpace(string(data)) == "mem" {
		t.Error("a refused request wrote the state")
	}
}

// The real trust check: a program in a directory others may write is
// refused, as a hook there is.
func TestSleepToolUntrusted(t *testing.T) {
	prev := hookFileTrusted
	hookFileTrusted = trustedHook
	t.Cleanup(func() { hookFileTrusted = prev })
	dir := t.TempDir()
	p := filepath.Join(dir, "tool")
	os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755)
	if os.Getuid() != 0 {
		if why := sleepToolUntrusted(p); !strings.Contains(why, "not owned by root") {
			t.Errorf("a program of uid %d: %q, want refused as not root's", os.Getuid(), why)
		}
	}
	os.Chmod(p, 0o644)
	if why := sleepToolUntrusted(p); why != "not an executable file" {
		t.Errorf("non-executable: %q", why)
	}
	if why := sleepToolUntrusted("/bin/sh"); why != "" && os.Getuid() == 0 {
		t.Errorf("/bin/sh: %q", why)
	}
}

// Every directory on the way to a sleep tool is checked, not only the
// file's own: one a user can write, higher up or along a chain of links,
// would let them swap the program PID 1 runs as root.
func TestSleepToolAncestorsChecked(t *testing.T) {
	prev := dirTrusted
	dirTrusted = func(fi os.FileInfo) bool { return fi.Name() != "open" }
	t.Cleanup(func() { dirTrusted = prev })
	root := t.TempDir()
	deep := filepath.Join(root, "open", "sub")
	os.MkdirAll(deep, 0o755)
	tool := filepath.Join(deep, "tool")
	os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755)
	if why := sleepToolUntrusted(tool); !strings.Contains(why, "open") {
		t.Errorf("tool below a writable grandparent: %q, want refused naming it", why)
	}
	// A clean place, reached through a link that lives in the open dir.
	clean := filepath.Join(root, "clean")
	os.MkdirAll(clean, 0o755)
	good := filepath.Join(clean, "tool")
	os.WriteFile(good, []byte("#!/bin/sh\n"), 0o755)
	if real, why := sleepToolTrusted(good); why != "" || real != good {
		t.Fatalf("clean tool: %q %q", real, why)
	}
	hop := filepath.Join(root, "open", "hop")
	os.Symlink(good, hop)
	entry := filepath.Join(clean, "entry")
	os.Symlink(hop, entry)
	if why := sleepToolUntrusted(entry); !strings.Contains(why, "open") {
		t.Errorf("a chain through a writable dir: %q, want refused", why)
	}
	// A chain through clean places only resolves to the file itself.
	entry2 := filepath.Join(clean, "entry2")
	os.Symlink(good, entry2)
	if real, why := sleepToolTrusted(entry2); why != "" || real != good {
		t.Errorf("clean chain: %q %q, want %q", real, why, good)
	}
}

// A tool is called by the name it was given, though the resolved file
// is what runs: pm-suspend is a link to pm-action, which reads $0.
func TestSleepToolKeepsItsName(t *testing.T) {
	dir := t.TempDir()
	logf := filepath.Join(dir, "argv0")
	action := filepath.Join(dir, "pm-action")
	os.WriteFile(action, []byte("#!/bin/sh\necho \"$0\" > "+logf+"\n"), 0o755)
	link := filepath.Join(dir, "pm-suspend")
	os.Symlink(action, link)
	if slept, err := runSleepTools([]string{link}, "mem", nil); err != nil || !slept {
		t.Fatalf("slept %v err %v", slept, err)
	}
	b, _ := os.ReadFile(logf)
	if got := strings.TrimSpace(string(b)); got != link {
		t.Errorf("argv[0] %q, want the configured name %q", got, link)
	}
}

// A relative link is resolved from where it really is, as the kernel
// does: through a linked directory, ".." climbs from the real one.
func TestSleepToolRelativeLinkThroughLinkedDir(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "x", "y"), 0o755)
	os.MkdirAll(filepath.Join(root, "x", "other"), 0o755)
	os.MkdirAll(filepath.Join(root, "other"), 0o755)
	good := filepath.Join(root, "x", "other", "tool")
	os.WriteFile(good, []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(root, "other", "tool"), []byte("#!/bin/sh\n"), 0o755) // the lexical decoy
	os.Symlink(filepath.Join(root, "x", "y"), filepath.Join(root, "l"))
	os.Symlink("../other/tool", filepath.Join(root, "x", "y", "entry"))
	real, why := sleepToolTrusted(filepath.Join(root, "l", "entry"))
	if why != "" || real != good {
		t.Errorf("got %q %q, want %q (what the kernel reaches)", real, why, good)
	}
}

// A link not root's is refused, even where every directory is trusted.
func TestSleepToolLinkMustBeRoots(t *testing.T) {
	prev := linkTrusted
	linkTrusted = func(fi os.FileInfo) bool { return fi.Name() != "users-link" }
	t.Cleanup(func() { linkTrusted = prev })
	dir := t.TempDir()
	tool := filepath.Join(dir, "tool")
	os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755)
	link := filepath.Join(dir, "users-link")
	os.Symlink(tool, link)
	if why := sleepToolUntrusted(link); !strings.Contains(why, "not root's") {
		t.Errorf("a user's link: %q, want refused", why)
	}
}

// A directory link in the middle of the path is a link like any other:
// one not root's is refused (its owner could repoint it between the
// check and the exec).
func TestSleepToolDirectoryLinkChecked(t *testing.T) {
	prev := linkTrusted
	linkTrusted = func(fi os.FileInfo) bool { return fi.Name() != "users-dir" }
	t.Cleanup(func() { linkTrusted = prev })
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	os.WriteFile(filepath.Join(root, "bin", "tool"), []byte("#!/bin/sh\n"), 0o755)
	os.Symlink(filepath.Join(root, "bin"), filepath.Join(root, "users-dir"))
	if why := sleepToolUntrusted(filepath.Join(root, "users-dir", "tool")); !strings.Contains(why, "not root's") {
		t.Errorf("through a user's directory link: %q, want refused", why)
	}
}

// ".." inside a link target climbs from where the kernel is, not
// lexically: target sub/../tool with sub a directory link reaches
// other/tool, which is what is checked.
func TestSleepToolDotDotInsideTarget(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"bin", "x/other", "x/real"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	os.WriteFile(filepath.Join(root, "bin", "tool"), []byte("#!/bin/sh\n"), 0o755) // the lexical answer
	want := filepath.Join(root, "x", "other", "tool")
	os.WriteFile(want, []byte("#!/bin/sh\n"), 0o755)
	os.Symlink(filepath.Join(root, "x", "real"), filepath.Join(root, "bin", "sub"))
	os.Symlink("sub/../other/tool", filepath.Join(root, "bin", "entry"))
	real, why := sleepToolTrusted(filepath.Join(root, "bin", "entry"))
	if why != "" || real != want {
		t.Errorf("got %q %q, want %q (where the kernel goes)", real, why, want)
	}
}

// A hook in a hook directory that links through a directory a user
// controls is refused, as a SuspendUsing program is: it is run by the
// link, which the kernel resolves again at exec.
func TestHookDirLinkThroughUntrustedDir(t *testing.T) {
	prev := dirTrusted
	dirTrusted = func(fi os.FileInfo) bool { return fi.Name() != "open" }
	t.Cleanup(func() { dirTrusted = prev })
	root := t.TempDir()
	hooks, bin := filepath.Join(root, "system-sleep"), filepath.Join(root, "open", "bin")
	os.MkdirAll(hooks, 0o755)
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "h"), []byte("#!/bin/sh\n"), 0o755)
	os.Symlink(filepath.Join(bin, "h"), filepath.Join(hooks, "h"))
	os.WriteFile(filepath.Join(hooks, "plain"), []byte("#!/bin/sh\n"), 0o755)
	got := hookDirScripts([]string{hooks})
	if len(got) != 1 || filepath.Base(got[0]) != "plain" {
		t.Errorf("hooks %v, want only plain (h links through a user's directory)", got)
	}
}

func TestSleepToolTrailingSlashRefused(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "tool")
	os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755)
	if why := sleepToolUntrusted(tool + "/"); !strings.Contains(why, "not a directory") {
		t.Errorf("tool/: %q, want refused", why)
	}
}

// A tool reached through procfs is refused: /proc/<pid>/root and the
// like jump where their text does not say, so the walk and the kernel
// would reach different files. Real procfs, real statfs.
func TestSleepToolThroughProcRefused(t *testing.T) {
	prev := fsStat
	fsStat = realFsStat
	t.Cleanup(func() { fsStat = prev })
	if why := sleepToolUntrusted("/proc/self/root/bin/sh"); !strings.Contains(why, "procfs") {
		t.Errorf("/proc/self/root/bin/sh: %q, want refused as procfs", why)
	}
}

// A tool on a nosuid mount (as every user mount is: udisks, FUSE) is
// refused: its owners are whatever the user wrote. /dev/shm is nosuid
// on most systems; skipped where it is not.
func TestSleepToolOnNosuidMountRefused(t *testing.T) {
	prev := fsStat
	fsStat = realFsStat
	t.Cleanup(func() { fsStat = prev })
	var st unix.Statfs_t
	if err := unix.Statfs("/dev/shm", &st); err != nil || st.Flags&unix.ST_NOSUID == 0 {
		t.Skip("no nosuid /dev/shm here")
	}
	dir, err := os.MkdirTemp("/dev/shm", "slinit-test-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	tool := filepath.Join(dir, "tool")
	os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755)
	if why := sleepToolUntrusted(tool); !strings.Contains(why, "nosuid") {
		t.Errorf("a tool on nosuid /dev/shm: %q, want refused", why)
	}
	// And a system program stays accepted on its own filesystem.
	if fsUntrusted("/bin/sh", false) != "" && unix.Statfs("/bin/sh", &st) == nil && st.Flags&unix.ST_NOSUID == 0 {
		t.Errorf("/bin/sh refused: %q", fsUntrusted("/bin/sh", false))
	}
}

// FUSE is refused whatever its mount flags (stubbed statfs).
func TestSleepToolOnFUSERefused(t *testing.T) {
	prev := fsStat
	fsStat = func(p string) (unix.Statfs_t, error) {
		if strings.HasSuffix(p, "/tool") {
			return unix.Statfs_t{Type: unix.FUSE_SUPER_MAGIC}, nil
		}
		return unix.Statfs_t{}, nil
	}
	t.Cleanup(func() { fsStat = prev })
	tool := filepath.Join(t.TempDir(), "tool")
	os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755)
	if why := sleepToolUntrusted(tool); !strings.Contains(why, "FUSE") {
		t.Errorf("a tool on FUSE: %q, want refused", why)
	}
}
