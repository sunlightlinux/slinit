package ipcclean

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/nstest"
)

// The tables as Linux prints them. In shm column 4 is the creator's pid
// and in msg the number of messages: read as the owner, they had the
// objects of others removed and the user's own left.
const (
	shmTable = "       key      shmid perms                  size  cpid  lpid nattch   uid   gid  cuid  cgid      atime      dtime      ctime                   rss                  swap\n" +
		"         0          7  1600                 524288  1234  1234      0  1000  1000  1000  1000          0          0          0                  4096                     0\n" +
		"         0          8  1600                 524288  1000  1000      0    70    70    70    70          0          0          0                  4096                     0\n" +
		"         0          9  1600                 524288  1234  1234      2  1000  1000  1000  1000          0          0          0                  4096                     0\n" +
		"         0         10  1600                 524288  1234  1234      0    70    70  1000  1000          0          0          0                  4096                     0\n"
	msgTable = "       key      msqid perms      cbytes       qnum lspid lrpid   uid   gid  cuid  cgid      stime      rtime      ctime\n" +
		"         0          3   600           0          0     0     0  1000  1000  1000  1000          0          0          0\n" +
		"         0          4   600       64000       1000     0     0    70    70    70    70          0          0          0\n"
	semTable = "       key      semid perms      nsems   uid   gid  cuid  cgid      otime      ctime\n" +
		"         0          5   600          1  1000  1000  1000  1000          0          0\n" +
		"         0          6   600       1000    70    70    70    70          0          0\n"
)

func TestRemoveUIDSysV(t *testing.T) {
	dir := t.TempDir()
	for name, table := range map[string]string{"shm": shmTable, "msg": msgTable, "sem": semTable} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(table), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	oldDir, oldPosix, oldKinds := sysvIPCDir, posixIPCDirs, sysvKinds
	t.Cleanup(func() { sysvIPCDir, posixIPCDirs, sysvKinds = oldDir, oldPosix, oldKinds })
	sysvIPCDir, posixIPCDirs, sysvKinds = dir, nil, slices.Clone(sysvKinds)
	var got []string
	for i := range sysvKinds {
		k := &sysvKinds[i]
		k.remove = func(id int) error {
			got = append(got, k.file+strconv.Itoa(id))
			if k.file == "shm" {
				return unix.EPERM // does not keep the others from going
			}
			return unix.EIDRM // gone meanwhile: no failure
		}
	}
	errs := RemoveUID(1000, 0)
	slices.Sort(got)
	if want := []string{"msg3", "sem5", "shm7"}; !slices.Equal(got, want) {
		t.Errorf("removed %v, want %v", got, want)
	}
	if len(errs) != 1 || !errors.Is(errs[0], unix.EPERM) {
		t.Errorf("errors %v, want the one EPERM", errs)
	}
	got = nil
	if errs := RemoveUID(0, 0); len(errs) != 1 || got != nil {
		t.Errorf("root: removed %v, errors %v", got, errs)
	}
}

func write(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// What uid owns under /dev/shm goes; what others own stays, and a
// symlink planted there is removed as a link, never followed.
func TestRemoveOwnedUnder(t *testing.T) {
	me := uint32(os.Getuid())
	shm, outside := t.TempDir(), t.TempDir()
	keep := filepath.Join(outside, "precious")
	write(t, keep)
	write(t, filepath.Join(shm, "seg"))
	write(t, filepath.Join(shm, "dir", "nested"))
	if err := os.Symlink(outside, filepath.Join(shm, "link")); err != nil {
		t.Fatal(err)
	}
	if err := removeOwnedUnder(shm, me+1, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(shm, "seg")); err != nil {
		t.Fatal("another uid's clean-up removed our file")
	}
	if err := removeOwnedUnder(shm, me, 0); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(shm); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error("the walk followed the symlink and removed a file outside /dev/shm")
	}
	if err := removeOwnedUnder(filepath.Join(shm, "absent"), me, 0); err != nil {
		t.Errorf("a missing directory: %v", err)
	}
}

func TestRemoveOwnedUnderBounded(t *testing.T) {
	shm := t.TempDir()
	for i := range 5 {
		write(t, filepath.Join(shm, strconv.Itoa(i)))
	}
	if err := removeOwnedUnder(shm, uint32(os.Getuid()), 3); !errors.Is(err, errTooMany) {
		t.Errorf("error %v, want errTooMany", err)
	}
	if left, _ := os.ReadDir(shm); len(left) != 2 {
		t.Errorf("%d left, want 2", len(left))
	}
	if err := removeOwnedUnder(shm, uint32(os.Getuid()), 2); err != nil {
		t.Error(err)
	}
	if left, _ := os.ReadDir(shm); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A file system mounted below keeps its files.
func TestRemoveOwnedUnderMount(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("mounts only in a namespace of its own")
	}
	shm, data := t.TempDir(), t.TempDir()
	write(t, filepath.Join(shm, "seg"))
	write(t, filepath.Join(data, "bound"))
	for _, d := range []string{"tmpfs", "bind"} {
		if err := os.Mkdir(filepath.Join(shm, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mount("tmpfs", filepath.Join(shm, "tmpfs"), "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(data, filepath.Join(shm, "bind"), "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		unix.Unmount(filepath.Join(shm, "tmpfs"), unix.MNT_DETACH)
		unix.Unmount(filepath.Join(shm, "bind"), unix.MNT_DETACH)
	})
	write(t, filepath.Join(shm, "tmpfs", "file"))
	if err := removeOwnedUnder(shm, uint32(os.Getuid()), 0); err != nil {
		t.Error(err)
	}
	for _, p := range []string{"tmpfs/file", "bind/bound"} {
		if _, err := os.Stat(filepath.Join(shm, p)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(shm, "seg")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("seg is still there: %v", err)
	}
}
