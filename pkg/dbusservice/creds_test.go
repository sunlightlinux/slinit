package dbusservice

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// credsBus answers GetConnectionCredentials as a bus daemon does, with
// what say returns; hold, when set, keeps the answer back.
type credsBus struct {
	say  func() map[string]dbus.Variant
	hold chan struct{}
}

func (b *credsBus) GetConnectionCredentials(name string) (map[string]dbus.Variant, *dbus.Error) {
	if name != ":1.5" {
		return nil, dbus.NewError("org.freedesktop.DBus.Error.NameHasNoOwner", []any{name})
	}
	if b.hold != nil {
		<-b.hold
	}
	return b.say(), nil
}

// onCredsBus is a daemon's connection to b.
func onCredsBus(t *testing.T, b *credsBus) *dbus.Conn {
	t.Helper()
	server, client := dbustest.Pair(t, CloseReceivedFDs()...)
	if err := client.Export(b, "/org/freedesktop/DBus", "org.freedesktop.DBus"); err != nil {
		t.Fatal(err)
	}
	return server
}

func ownPidfd(t *testing.T) int {
	t.Helper()
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		t.Skipf("no pidfd_open: %v", err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	return fd
}

// The pidfd the bus daemon gives with a connection's credentials reaches
// the one who asked, open, and nothing else that came with it stays.
func TestConnectionCredentialsWithAProcessFD(t *testing.T) {
	pidfd := ownPidfd(t)
	conn := onCredsBus(t, &credsBus{say: func() map[string]dbus.Variant {
		return map[string]dbus.Variant{
			"UnixUserID": dbus.MakeVariant(uint32(1000)),
			"ProcessID":  dbus.MakeVariant(uint32(4242)),
			"ProcessFD":  dbus.MakeVariant(dbus.UnixFD(pidfd)),
			"Another":    dbus.MakeVariant(dbus.UnixFD(pidfd)),
		}
	}})
	ask := func() {
		t.Helper()
		c, err := ConnectionCredentials(context.Background(), conn, ":1.5")
		if err != nil {
			t.Fatalf("the credentials did not arrive: %v", err)
		}
		if !c.HasUID || c.UID != 1000 || !c.HasPID || c.PID != 4242 {
			t.Errorf("got %+v", c)
		}
		if c.ProcessFD < 0 {
			t.Fatal("no pidfd")
		}
		if err := unix.PidfdSendSignal(c.ProcessFD, 0, nil, 0); err != nil {
			t.Errorf("the descriptor given is no open pidfd: %v", err)
		}
		c.Close()
	}
	ask()
	before := openFDs(t)
	for i := 0; i < 50; i++ {
		ask()
	}
	// One may be another goroutine's, open for the moment.
	for end := time.Now().Add(20 * time.Second); openFDs(t) > before; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d descriptors left open", openFDs(t)-before)
		}
	}
}

// A bus daemon that gives no pidfd, and one that does not know the name.
func TestConnectionCredentialsWithout(t *testing.T) {
	conn := onCredsBus(t, &credsBus{say: func() map[string]dbus.Variant {
		return map[string]dbus.Variant{"ProcessID": dbus.MakeVariant(uint32(4242))}
	}})
	c, err := ConnectionCredentials(context.Background(), conn, ":1.5")
	if err != nil || c.HasUID || c.PID != 4242 || c.ProcessFD != -1 {
		t.Errorf("got %+v %v", c, err)
	}
	_, err = ConnectionCredentials(context.Background(), conn, ":1.6")
	var derr dbus.Error
	if !errors.As(err, &derr) || derr.Name != "org.freedesktop.DBus.Error.NameHasNoOwner" {
		t.Errorf("an unknown name: %v", err)
	}
}

// An answer that comes when nobody waits for it any more: its descriptors
// are closed.
func TestLateCredentialsAreClosed(t *testing.T) {
	pidfd := ownPidfd(t)
	b := &credsBus{hold: make(chan struct{}), say: func() map[string]dbus.Variant {
		return map[string]dbus.Variant{"ProcessFD": dbus.MakeVariant(dbus.UnixFD(pidfd))}
	}}
	conn := onCredsBus(t, b)
	before := openFDs(t)
	const calls = 20
	for i := 0; i < calls; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		_, err := ConnectionCredentials(ctx, conn, ":1.5")
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("no answer: %v", err)
		}
	}
	close(b.hold)
	// Sent after the late ones, and so answered with them read, most likely;
	// the loop waits for the rest.
	c, err := ConnectionCredentials(context.Background(), conn, ":1.5")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	for end := time.Now().Add(20 * time.Second); openFDs(t) > before; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d descriptors left open", openFDs(t)-before)
		}
	}
}
