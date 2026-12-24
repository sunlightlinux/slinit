package main

import (
	"bytes"
	"encoding/binary"
	"net"
	"os"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/dbustest"
	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// replyFDTaker answers Take with a replyFD of f, as Inhibit and
// TakeDevice answer.
type replyFDTaker struct {
	f        *os.File
	returned chan dbus.UnixFD
}

func (h *replyFDTaker) Take() (dbus.UnixFD, *dbus.Error) {
	fd, err := replyFD(h.f)
	if err != nil {
		return -1, dbus.MakeFailedError(err)
	}
	h.returned <- fd
	return fd, nil
}

// readFD reads from the socket until a message brings a descriptor.
func readFD(t *testing.T, c *net.UnixConn) int {
	t.Helper()
	buf := make([]byte, 64<<10)
	oob := make([]byte, syscall.CmsgSpace(16*4))
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
	for {
		_, oobn, _, _, err := c.ReadMsgUnix(buf, oob)
		if err != nil {
			t.Fatalf("no reply with a descriptor: %v", err)
		}
		scms, err := syscall.ParseSocketControlMessage(oob[:oobn])
		if err != nil {
			t.Fatal(err)
		}
		for i := range scms {
			if fds, _ := syscall.ParseUnixRights(&scms[i]); len(fds) > 0 {
				return fds[0]
			}
		}
	}
}

// A reply goes out under godbus's send lock, which a write the bus
// daemon is not reading holds for as long as the daemon stalls. The
// reply's descriptor was closed two seconds after the method returned,
// sent or not: a reply held up for longer went out with that number,
// which the kernel had meanwhile given to the next file the daemon
// opened — another session's device, another client's inhibitor pipe —
// and the caller was handed that. The descriptor now stays what it is
// until the reply carrying it has been written, and is closed then.
func TestReplyFDSurvivesAStalledBus(t *testing.T) {
	prev := fdSendGrace
	fdSendGrace = 50 * time.Millisecond
	t.Cleanup(func() { fdSendGrace = prev })

	server, peer := dbustest.Peer(t, dbusservice.CloseReceivedFDs()...)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	var pipeSt unix.Stat_t
	if err := unix.Fstat(int(pw.Fd()), &pipeSt); err != nil {
		t.Fatal(err)
	}
	taker := &replyFDTaker{f: pw, returned: make(chan dbus.UnixFD, 1)}
	if err := dbusservice.Export(server, taker, "/r", "r.R"); err != nil {
		t.Fatal(err)
	}

	// The bus stops reading: signals until a write blocks, holding the
	// send lock.
	var sent atomic.Int64
	go func() {
		big := make([]byte, 60000)
		for i := 0; i < 100; i++ {
			if server.Emit("/r", "r.R.S", big) != nil {
				return
			}
			sent.Add(1)
		}
	}()
	for last := int64(-1); ; {
		time.Sleep(100 * time.Millisecond)
		n := sent.Load()
		if n == last {
			break
		}
		last = n
	}
	if sent.Load() == 100 {
		t.Skip("the socket took every signal: no stall to test behind")
	}

	call := &dbus.Message{
		Type: dbus.TypeMethodCall,
		Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldPath:      dbus.MakeVariant(dbus.ObjectPath("/r")),
			dbus.FieldInterface: dbus.MakeVariant("r.R"),
			dbus.FieldMember:    dbus.MakeVariant("Take"),
		},
	}
	var raw bytes.Buffer
	if err := call.EncodeTo(&raw, binary.LittleEndian); err != nil {
		t.Fatal(err)
	}
	b := raw.Bytes()
	binary.LittleEndian.PutUint32(b[8:], 7) // the serial
	if _, err := peer.Write(b); err != nil {
		t.Fatal(err)
	}
	var number dbus.UnixFD
	select {
	case number = <-taker.returned:
	case <-time.After(10 * time.Second):
		t.Fatal("Take was not called")
	}
	// The reply now waits behind the stalled write. Meanwhile the
	// daemon goes on opening files, and each takes the lowest free
	// number.
	time.Sleep(fdSendGrace + 150*time.Millisecond)
	for i := 0; i < 8; i++ {
		f, err := os.Open("/proc/self/status")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
	}

	got := readFD(t, peer)
	if !sameFile(got, &pipeSt) {
		target, _ := os.Readlink("/proc/self/fd/" + strconv.Itoa(got))
		t.Errorf("the reply held up behind a stalled bus carried %s, not the pipe the method returned", target)
	}
	unix.Close(got)

	// And it is closed once sent: with our end gone too, the pipe ends.
	waitUntil(t, 10*time.Second, "the reply's descriptor to be closed after the send", func() bool {
		return !sameFile(int(number), &pipeSt)
	})
	pw.Close()
	_ = pr.SetReadDeadline(time.Now().Add(10 * time.Second))
	if n, err := pr.Read(make([]byte, 1)); n != 0 || err == nil || os.IsTimeout(err) {
		t.Errorf("the pipe did not end (n=%d, err=%v): a copy of the reply's descriptor is still open", n, err)
	}
}
