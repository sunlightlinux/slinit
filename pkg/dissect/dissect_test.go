package dissect

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubTools puts fake losetup/lsblk/mount/umount on PATH. Each
// appends its argv to dir/calls; losetup --find answers with a loop
// device and lsblk with fstype.
func stubTools(t *testing.T, fstype string) (calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	stubs := map[string]string{
		"losetup": "case \"$1\" in --find) echo /dev/loopSTUB9;; esac",
		"lsblk":   "echo " + fstype,
		"mount":   "exit 0",
		"umount":  "exit 0",
	}
	for name, body := range stubs {
		script := "#!/bin/sh\necho \"" + name + " $*\" >> " + calls + "\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return calls
}

// TestMountROHardened: the image is untrusted — a setuid binary or a
// device node on it must not be usable through the mount.
func TestMountROHardened(t *testing.T) {
	calls := stubTools(t, "")
	if err := mountRO("/dev/loopSTUB9", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(calls)
	t.Logf("calls:\n%s", b)
	var opts string
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		for i := 0; i+1 < len(f); i++ {
			if f[0] == "mount" && f[i] == "-o" {
				opts = f[i+1]
			}
		}
	}
	got := map[string]bool{}
	for _, o := range strings.Split(opts, ",") {
		got[o] = true
	}
	for _, want := range []string{"ro", "nosuid", "nodev", "noexec"} {
		if !got[want] {
			t.Errorf("mount -o %q lacks %s", opts, want)
		}
	}
}

// TestAttachStrictRefusalCleansUp: --image-policy=strict refusing a
// LUKS device returned without detaching the loop device or removing
// the temporary mount point.
func TestAttachStrictRefusalCleansUp(t *testing.T) {
	calls := stubTools(t, "crypto_LUKS")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	origEUID := geteuid
	geteuid = func() int { return 0 }
	defer func() { geteuid = origEUID }()

	img := filepath.Join(t.TempDir(), "disk.img")
	if err := os.WriteFile(img, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, detach, err := Attach(img, &Policy{Strict: true})
	if err == nil {
		detach()
		t.Fatal("strict policy accepted a LUKS device")
	}
	b, _ := os.ReadFile(calls)
	t.Logf("err=%v\ncalls:\n%s", err, b)
	if !strings.Contains(string(b), "losetup --detach /dev/loopSTUB9") {
		t.Error("loop device left attached after the strict refusal")
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "slinit-dissect-*")); len(left) != 0 {
		t.Errorf("temporary mount point left behind: %v", left)
	}
}

// The journal directory was probed with os.Stat on the mount point plus
// the subpath, which follows the image's symlinks on the host: an image
// whose var/log/slinit-journal pointed at a host directory had that
// directory's journal shown as the image's.
func TestAttachResolvesJournalDirInsideImage(t *testing.T) {
	calls := stubTools(t, "")
	host := t.TempDir()
	if err := os.WriteFile(filepath.Join(host, "host.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mount := "#!/bin/sh\necho \"mount $*\" >> " + calls + "\nmkdir -p \"$4/var/log\" && ln -s " + host + " \"$4/var/log/slinit-journal\"\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(calls), "mount"), []byte(mount), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", t.TempDir())
	origEUID := geteuid
	geteuid = func() int { return 0 }
	defer func() { geteuid = origEUID }()
	img := filepath.Join(t.TempDir(), "disk.img")
	if err := os.WriteFile(img, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	mnt, jdir, detach, err := Attach(img, nil)
	if err != nil {
		return // no journal inside the image: right
	}
	defer detach()
	real, _ := filepath.EvalSymlinks(jdir)
	if !strings.HasPrefix(real, mnt+"/") {
		t.Fatalf("journal dir %s resolves to %s, outside the image mounted at %s", jdir, real, mnt)
	}
}

// A journal directory that is in the image is found, its symlinks
// resolved inside it.
func TestAttachFindsJournalDirInsideImage(t *testing.T) {
	calls := stubTools(t, "")
	mount := "#!/bin/sh\necho \"mount $*\" >> " + calls + "\nmkdir -p \"$4/data/j\" \"$4/var/log\" && ln -s /data/j \"$4/var/log/slinit-journal\"\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(calls), "mount"), []byte(mount), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", t.TempDir())
	origEUID := geteuid
	geteuid = func() int { return 0 }
	defer func() { geteuid = origEUID }()
	img := filepath.Join(t.TempDir(), "disk.img")
	if err := os.WriteFile(img, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	mnt, jdir, detach, err := Attach(img, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer detach()
	real, _ := filepath.EvalSymlinks(mnt)
	if jdir != filepath.Join(real, "data/j") {
		t.Errorf("journal dir = %s; want %s", jdir, filepath.Join(real, "data/j"))
	}
}

// stub replaces one of stubTools' programs.
func stub(t *testing.T, calls, name, body string) {
	t.Helper()
	script := "#!/bin/sh\necho \"" + name + " $*\" >> " + calls + "\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(calls), name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// attachStub runs Attach on an empty file as root would.
func attachStub(t *testing.T, policy *Policy) error {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	origEUID := geteuid
	geteuid = func() int { return 0 }
	defer func() { geteuid = origEUID }()
	img := filepath.Join(t.TempDir(), "disk.img")
	if err := os.WriteFile(img, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, detach, err := Attach(img, policy)
	if err == nil {
		detach()
	}
	return err
}

// Under strict, nothing is mounted before every partition is known to be
// one it takes: a verity hash partition follows the one it protects, and
// a probe that fails says nothing about the device.
func TestStrictProbesBeforeMounting(t *testing.T) {
	journal := "mkdir -p \"$4/var/log/slinit-journal\""
	for name, tc := range map[string]struct{ lsblk, want string }{
		"verity after the filesystem": {"case \"$3\" in *p2) echo DM_verity_hash;; *) echo ext4;; esac", "refuses verity"},
		"the probe fails":             {"exit 1", "cannot tell"},
	} {
		t.Run(name, func(t *testing.T) {
			calls := stubTools(t, "")
			stub(t, calls, "lsblk", tc.lsblk)
			stub(t, calls, "mount", journal)
			old := devDir
			devDir = t.TempDir()
			defer func() { devDir = old }()
			for _, p := range []string{"loopSTUB9p1", "loopSTUB9p2"} {
				if err := os.WriteFile(filepath.Join(devDir, p), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			err := attachStub(t, &Policy{Strict: true})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want one with %q", err, tc.want)
			}
			b, _ := os.ReadFile(calls)
			if strings.Contains(string(b), "\nmount ") {
				t.Errorf("mounted before the refusal:\n%s", b)
			}
			if !strings.Contains(string(b), "losetup --detach /dev/loopSTUB9") {
				t.Errorf("loop device left attached:\n%s", b)
			}
		})
	}
}

// A filesystem with a log to replay does not mount from a read-only
// device; it does without the replay.
func TestMountROWithoutRecovery(t *testing.T) {
	calls := stubTools(t, "")
	stub(t, calls, "mount", "case \"$2\" in *,norecovery) exit 0;; esac; echo 'cannot mount read-only' >&2; exit 32")
	if err := mountRO("/dev/loopSTUB9", t.TempDir()); err != nil {
		t.Error(err)
	}
	// What is no filesystem fails with the first error.
	stub(t, calls, "mount", "echo \"tried $2\"; exit 32")
	err := mountRO("/dev/loopSTUB9", t.TempDir())
	if err == nil || strings.Contains(err.Error(), "norecovery") {
		t.Errorf("error %v, want the first try's", err)
	}
}

func TestPolicyNotEnforced(t *testing.T) {
	for s, want := range map[string]bool{"": false, "strict": false, "loose": false, "root=verity+signed": true} {
		p, err := ParsePolicy(s)
		if err != nil || p.NotEnforced() != want {
			t.Errorf("%q: %v, want %v (%v)", s, p.NotEnforced(), want, err)
		}
	}
}
