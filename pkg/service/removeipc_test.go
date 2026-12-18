package service

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Tables as the kernel prints them (ipc/shm.c, ipc/msg.c, ipc/sem.c). The
// UID looked for, 990, is also the creator PID of another user's segment
// and the byte count of another user's queue.
const (
	procShm = `       key      shmid perms                  size  cpid  lpid nattch   uid   gid  cuid  cgid      atime      dtime      ctime                   rss                  swap
         0         10   600                  4096   990   990      0  1000  1000  1000  1000          0          0          0                  4096                     0
         0         11   600                  4096   700   700      0   990   990   990   990          0          0          0                  4096                     0
         0         12   600                  4096   701   701      2   990   990   990   990          0          0          0                  4096                     0
`
	procMsg = `       key      msqid perms      cbytes       qnum lspid lrpid   uid   gid  cuid  cgid      stime      rtime      ctime
         0         20   600         990          1   700     0  1000  1000  1000  1000          0          0          0
         0         21   600           0          0     0     0   990   990   990   990          0          0          0
`
	procSem = `       key      semid perms      nsems   uid   gid  cuid  cgid      otime      ctime
         0         30   600         990  1000  1000  1000  1000          0          0
         0         31   600           1   990   990   990   990          0          0
`
)

func TestRemoveIPCSysVOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"shm": procShm, "msg": procMsg, "sem": procSem} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var got []int
	oldDir, oldPosix, oldTables := sysvIPCDir, posixIPCDirs, sysvTables
	t.Cleanup(func() { sysvIPCDir, posixIPCDirs, sysvTables = oldDir, oldPosix, oldTables })
	sysvIPCDir, posixIPCDirs = dir, nil
	sysvTables = slices.Clone(sysvTables)
	for i := range sysvTables {
		sysvTables[i].rmid = func(id int) { got = append(got, id) }
	}

	removeIPCForUID(990)
	// Not 10, 20 and 30, another user's; not 12, still attached.
	if want := []int{11, 21, 31}; !slices.Equal(got, want) {
		t.Errorf("removed %v, want %v", got, want)
	}
}

func TestRemoveIPCPosix(t *testing.T) {
	shm, mq := t.TempDir(), t.TempDir()
	target := filepath.Join(t.TempDir(), "target")
	for _, f := range []string{filepath.Join(shm, "seg"), filepath.Join(mq, "queue"), target} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Judged by the link itself: where it leads does not matter, nor
	// whether that exists.
	if err := os.Symlink("/nonexistent/target", filepath.Join(shm, "dangling")); err != nil {
		t.Fatal(err)
	}
	uid := uint32(os.Getuid())
	sweepPosixIPC(shm, uid+1)
	if n := len(readNames(t, shm)); n != 2 {
		t.Fatalf("another user's objects removed: %d of 2 left", n)
	}
	for _, d := range []string{shm, mq} {
		sweepPosixIPC(d, uid)
		if left := readNames(t, d); len(left) != 0 {
			t.Errorf("%s: left behind: %v", d, left)
		}
	}
	if !slices.Contains(posixIPCDirs, "/dev/mqueue") {
		t.Error("POSIX message queues are not swept")
	}
}

func readNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}
