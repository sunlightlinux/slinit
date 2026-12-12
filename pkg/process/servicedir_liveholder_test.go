package process

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// startAs runs name as uid:uid with dir as its working directory, and
// waits for it to create the file "ready" there.
func startAs(t *testing.T, uid uint32, dir, name string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid, Groups: []uint32{uid}}}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	for i := 0; ; i++ {
		if _, err := os.Lstat(filepath.Join(dir, "ready")); err == nil {
			return cmd
		}
		if i > 500 {
			t.Fatalf("%s as UID %d in %s never got ready", name, uid, dir)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// finished waits for a process startAs started to end by itself.
func finished(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the process holding the directory never ended")
	}
}

// bigDir makes dir/big with n files, all owner's.
func bigDir(t *testing.T, dir string, n, owner int) {
	t.Helper()
	big := filepath.Join(dir, "big")
	if err := os.Mkdir(big, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		p := filepath.Join(big, fmt.Sprintf("f%05d", i))
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(p, owner, owner); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chown(big, owner, owner); err != nil {
		t.Fatal(err)
	}
}

// lateWriter is what a process of the old UID does from inside the
// tree: wait until the walk is seen at work in big (an entry there
// has changed owner), then open its working directory to everyone,
// drop a file in it and make that setuid.
const lateWriter = `: > ready
while [ -z "$(find big -maxdepth 1 ! -uid $(id -u) -print -quit 2>/dev/null)" ]; do :; done
chmod 0777 .
echo evil > late
chmod 4777 late
exit 0`

// ownedBy lists what uid owns in and below dir.
func ownedBy(t *testing.T, dir string, uid uint32) []string {
	t.Helper()
	var left []string
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if u, _, _ := ownerOf(t, p); u == uid {
			left = append(left, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return left
}

const holderFiles = 30000

// The re-own of a state directory for a new dynamic UID, against a
// process still running as the previous UID with its working directory
// in a subdirectory. The subdirectory stayed the old UID's until its
// entries had been read: the process opened it to everyone and left a
// setuid file of its own in the new service's tree. A directory is now
// taken before it is read.
func TestEnsureServiceDirsReownAgainstALiveHolder(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	const oldUID, newUID = 1000, 2000
	base, dir, _ := stateTree(t, oldUID)
	// The test's own directories, for the holder to get in by.
	if err := os.Chmod(filepath.Dir(filepath.Dir(base)), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	bigDir(t, sub, holderFiles, oldUID)
	holder := startAs(t, oldUID, sub, "sh", "-c", lateWriter)
	d := ServiceDir{Path: dir, Base: base, Mode: 0o755, Kind: "state"}
	if err := ensureServiceDirs([]ServiceDir{d}, newUID, newUID, testPool); err != nil {
		t.Fatal(err)
	}
	finished(t, holder)
	if left := ownedBy(t, dir, oldUID); len(left) != 0 {
		t.Errorf("the re-own ended with entries the previous UID owns: %v", left)
	}
	if u, _, _ := ownerOf(t, sub); u != newUID || fullMode(t, sub) != 0o755 {
		t.Errorf("the holder's directory ended UID %d's, mode %04o; want %d's, 0755 as it was", u, fullMode(t, sub), newUID)
	}
}
