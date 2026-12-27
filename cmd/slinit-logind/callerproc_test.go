package main

import (
	"os"
	"os/exec"
	"testing"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/dbustest"
	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// credsBus is a bus daemon that gives a caller's credentials: the pid it
// had when it connected and, from newer ones, a pidfd (-1 for none).
type credsBus struct {
	uid, pid uint32
	fd       int
}

func (b *credsBus) GetConnectionCredentials(string) (map[string]dbus.Variant, *dbus.Error) {
	c := map[string]dbus.Variant{"UnixUserID": dbus.MakeVariant(b.uid), "ProcessID": dbus.MakeVariant(b.pid)}
	if b.fd >= 0 {
		c["ProcessFD"] = dbus.MakeVariant(dbus.UnixFD(b.fd))
	}
	return c, nil
}

func (b *credsBus) GetConnectionUnixUser(string) (uint32, *dbus.Error) { return b.uid, nil }

func (b *credsBus) GetConnectionUnixProcessID(string) (uint32, *dbus.Error) { return b.pid, nil }

// onCredsBus connects m to b as main does.
func onCredsBus(t *testing.T, m *manager, b *credsBus) {
	t.Helper()
	server, client := dbustest.Pair(t, dbusservice.CloseReceivedFDs()...)
	if err := client.Export(b, "/org/freedesktop/DBus", "org.freedesktop.DBus"); err != nil {
		t.Fatal(err)
	}
	m.conn = server
}

func testPidfd(t *testing.T, pid int) int {
	t.Helper()
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Skipf("no pidfd_open: %v", err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	return fd
}

// exitedPidfd is a pidfd of a process that has exited and been reaped.
func exitedPidfd(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("cat")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start helper: %v", err)
	}
	fd := testPidfd(t, cmd.Process.Pid)
	in.Close()
	_ = cmd.Wait()
	return fd
}

// A bus daemon that gives a pidfd with the credentials names the
// controller by it. The answer was lost to the closing of received
// descriptors, and no controller was remembered over a restart.
func TestBusNameOwnerByProcessFD(t *testing.T) {
	me := pidfdID(uint32(os.Getpid()))
	if me == 0 {
		t.Skip("no pidfs on this kernel")
	}
	m := &manager{}
	// The pid is another process's by now.
	onCredsBus(t, m, &credsBus{uid: 1000, pid: uint32(os.Getppid()), fd: testPidfd(t, os.Getpid())})
	got, err := busNameOwner(m, ":1.5", busNameTimeout)
	if want := (nameOwner{1000, me}); err != nil || got != want {
		t.Errorf("owner %+v %v, want %+v", got, err, want)
	}
}
