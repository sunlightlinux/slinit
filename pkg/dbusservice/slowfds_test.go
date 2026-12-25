package dbusservice

import (
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/internal/unixsock/unixsocktest"
)

// Closing what a call carried does not hold up the connection's reader.
func TestReceivedFDsAreClosedWithoutWaiting(t *testing.T) {
	c := &fdCloser{pending: map[callKey]*pendingCall{}, answers: map[uint32]bool{}}
	call := func(flags dbus.Flags) int {
		fd := unixsocktest.SlowToClose(t)
		c.incoming(&dbus.Message{Type: dbus.TypeMethodCall, Flags: flags,
			Headers: map[dbus.HeaderField]dbus.Variant{}, Body: []any{dbus.UnixFD(fd)}})
		return fd
	}
	unixsocktest.Within(t, 20*time.Second, "the descriptors are closed", func() {
		refused := call(dbus.FlagNoReplyExpected)
		answered := call(0)
		c.outgoing(&dbus.Message{Type: dbus.TypeMethodReply, Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldReplySerial: dbus.MakeVariant(uint32(0)), dbus.FieldDestination: dbus.MakeVariant("")}})
		for _, fd := range []int{refused, answered} {
			for {
				if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == unix.EBADF {
					break
				}
				time.Sleep(time.Millisecond)
			}
		}
		for c.received.Pending() != 0 {
			time.Sleep(time.Millisecond)
		}
	})
}

// While too many closes are under way no more are begun.
func TestReceivedFDsLimit(t *testing.T) {
	var c fdCloser
	c.received.AddPending(unixsock.MaxPendingCloses)
	done := make(chan struct{})
	fd := unixsocktest.SlowToClose(t)
	go func() { defer close(done); c.closeReceived([]int{fd}) }()
	select {
	case <-done:
		t.Error("one more than the limit")
	case <-time.After(100 * time.Millisecond):
	}
	c.received.AddPending(-unixsock.MaxPendingCloses)
	unixsocktest.Within(t, 20*time.Second, "closeReceived", func() { <-done })
}
