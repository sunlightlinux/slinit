package dbusservice

import (
	"bytes"
	"encoding/binary"
	"net"
	"os"
	"reflect"
	"sort"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// fdGiver answers Give with a CloseWhenSent duplicate of f.
type fdGiver struct {
	f     *os.File
	grace time.Duration
	gave  chan int
}

func (g *fdGiver) Give() (dbus.UnixFD, *dbus.Error) {
	fd, err := unix.FcntlInt(g.f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return -1, dbus.MakeFailedError(err)
	}
	CloseWhenSent(fd, g.grace, 0)
	g.gave <- fd
	return dbus.UnixFD(fd), nil
}

func isFile(fd int, st *unix.Stat_t) bool {
	var got unix.Stat_t
	if err := unix.Fstat(fd, &got); err != nil {
		return false
	}
	return got.Dev == st.Dev && got.Ino == st.Ino
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// rawMessage encodes msg with the given serial, as a peer would send it.
func rawMessage(t *testing.T, msg *dbus.Message, serial uint32) []byte {
	t.Helper()
	var raw bytes.Buffer
	if err := msg.EncodeTo(&raw, binary.LittleEndian); err != nil {
		t.Fatal(err)
	}
	b := raw.Bytes()
	binary.LittleEndian.PutUint32(b[8:], serial)
	return b
}

// stalledGive sets up a connection whose peer has stopped reading, with
// a write blocked under the send lock, and calls Give on it: the reply,
// with its descriptor, waits. It returns the peer, the pipe the
// descriptor is a copy of, and the descriptor's number.
func stalledGive(t *testing.T, grace time.Duration, opts ...dbus.ConnOption) (conn *dbus.Conn, peer *net.UnixConn, pr *os.File, st *unix.Stat_t, number int) {
	t.Helper()
	if len(opts) == 0 {
		opts = CloseReceivedFDs()
	}
	conn, peer = dbustest.Peer(t, opts...)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pr.Close() })
	st = new(unix.Stat_t)
	if err := unix.Fstat(int(pw.Fd()), st); err != nil {
		t.Fatal(err)
	}
	g := &fdGiver{f: pw, grace: grace, gave: make(chan int, 1)}
	if err := Export(conn, g, "/g", "g.G"); err != nil {
		t.Fatal(err)
	}
	var sent atomic.Int64
	go func() {
		big := make([]byte, 60000)
		for i := 0; i < 100; i++ {
			if conn.Emit("/g", "g.G.S", big) != nil {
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
			dbus.FieldPath:      dbus.MakeVariant(dbus.ObjectPath("/g")),
			dbus.FieldInterface: dbus.MakeVariant("g.G"),
			dbus.FieldMember:    dbus.MakeVariant("Give"),
		},
	}
	if _, err := peer.Write(rawMessage(t, call, 7)); err != nil {
		t.Fatal(err)
	}
	select {
	case number = <-g.gave:
	case <-time.After(10 * time.Second):
		t.Fatal("Give was not called")
	}
	// Ours goes: only the reply's copy and the reader are left.
	pw.Close()
	return conn, peer, pr, st, number
}

// receiveFD reads from the socket until a message brings a descriptor.
func receiveFD(t *testing.T, c *net.UnixConn) int {
	t.Helper()
	buf := make([]byte, 64<<10)
	oob := make([]byte, syscall.CmsgSpace(16*4))
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
	for {
		_, oobn, _, _, err := c.ReadMsgUnix(buf, oob)
		if err != nil {
			t.Fatalf("no message with a descriptor: %v", err)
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

func pipeEnded(pr *os.File) bool {
	_ = pr.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	n, err := pr.Read(make([]byte, 1))
	return n == 0 && err != nil && !os.IsTimeout(err)
}

// A CloseWhenSent descriptor a reply has picked up stays open, and the
// same file, for as long as the reply waits to be written — far past
// the grace, which is for descriptors nothing picked up — and is closed
// when it has been.
func TestCloseWhenSentWaitsForTheWrite(t *testing.T) {
	_, peer, pr, st, number := stalledGive(t, 20*time.Millisecond)
	time.Sleep(200 * time.Millisecond)
	if !isFile(number, st) {
		t.Fatalf("descriptor %d was closed or replaced while its reply waited to be written", number)
	}
	got := receiveFD(t, peer)
	if !isFile(got, st) {
		t.Errorf("the reply carried another file than the one the method returned")
	}
	unix.Close(got)
	eventually(t, "the pipe to end: the reply's descriptor closed once sent", func() bool { return pipeEnded(pr) })
}

// godbus retires the serial an incoming reply names, whoever sent it
// and whatever the serial. A peer naming the serial of our reply while
// it waits must not get its descriptor closed: the number would go to
// the next file opened, and the reply would carry that.
func TestForgedReplyDoesNotCloseAWaitingDescriptor(t *testing.T) {
	_, peer, pr, st, number := stalledGive(t, time.Minute)
	for serial := uint32(1); serial <= 300; serial++ {
		forged := &dbus.Message{
			Type: dbus.TypeMethodReply,
			Headers: map[dbus.HeaderField]dbus.Variant{
				dbus.FieldReplySerial: dbus.MakeVariant(serial),
			},
		}
		if _, err := peer.Write(rawMessage(t, forged, 1000+serial)); err != nil {
			t.Fatal(err)
		}
	}
	// Time for the reader to have had them all.
	time.Sleep(200 * time.Millisecond)
	if !isFile(number, st) {
		t.Fatalf("a reply from the peer naming our reply's serial closed the descriptor %d it was waiting to carry", number)
	}
	got := receiveFD(t, peer)
	if !isFile(got, st) {
		t.Errorf("the reply carried another file than the one the method returned")
	}
	unix.Close(got)
	eventually(t, "the pipe to end", func() bool { return pipeEnded(pr) })
}

// A reply that is never written, the connection closed under it, does
// not keep its descriptor.
func TestCloseWhenSentClosesWhenTheConnectionGoes(t *testing.T) {
	conn, peer, pr, _, _ := stalledGive(t, time.Minute)
	peer.Close()
	conn.Close()
	eventually(t, "the pipe to end: the unsent reply's descriptor closed", func() bool { return pipeEnded(pr) })
}

// A descriptor no message picks up lets go of its file after the grace
// while the number stays taken, by /dev/null, and is closed after
// another; CloseUnsent closes one at once.
func TestUnsentDescriptorIsNulledThenClosed(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	var st, null unix.Stat_t
	if err := unix.Fstat(int(pw.Fd()), &st); err != nil {
		t.Fatal(err)
	}
	if err := unix.Stat("/dev/null", &null); err != nil {
		t.Skip("no /dev/null")
	}
	fd, err := unix.FcntlInt(pw.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	pw.Close()
	const grace = 300 * time.Millisecond
	start := time.Now()
	CloseWhenSent(fd, grace, 0)
	eventually(t, "the pipe to end", func() bool { return pipeEnded(pr) })
	if d := time.Since(start); d < grace {
		t.Errorf("the descriptor let go of its file after %v, before the grace of %v", d, grace)
	}
	if time.Since(start) < 2*grace-50*time.Millisecond && !isFile(fd, &null) {
		t.Errorf("after the grace the number %d is not /dev/null: it was freed for another file", fd)
	}
	eventually(t, "the number to be freed", func() bool {
		unsent.mu.Lock()
		defer unsent.mu.Unlock()
		return unsent.m[fd] == nil
	})
	if d := time.Since(start); d < 2*grace {
		t.Errorf("the number was freed after %v, before two graces of %v", d, grace)
	}

	pr2, pw2, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr2.Close()
	fd2, err := unix.FcntlInt(pw2.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	pw2.Close()
	CloseWhenSent(fd2, time.Minute, 0)
	CloseUnsent(fd2)
	if !pipeEnded(pr2) {
		t.Error("CloseUnsent left the descriptor open")
	}
	CloseUnsent(fd2) // no longer ours: must not close whatever has the number now
}

// A serial is free again once godbus retires it, which a reply from the
// peer naming it does while our message with that serial still waits to
// be written. It must not be given to a second message meanwhile: the
// first of the two to be written would close the descriptors of both.
func TestSerialOfAWaitingMessageIsNotReused(t *testing.T) {
	c := &fdCloser{
		used:    map[uint32]bool{0: true},
		next:    1,
		carried: map[uint32][]int{},
		inbound: map[uint32]int{},
	}
	s := c.GetSerial()
	c.carried[s] = []int{-1} // a message waiting with a descriptor
	c.inbound[s]++           // the peer's reply naming it
	c.RetireSerial(s)
	c.next = s // the counter come round
	if again := c.GetSerial(); again == s {
		t.Fatalf("serial %d given out again while the message carrying descriptors under it waits", s)
	}
	if len(c.carried[s]) != 1 {
		t.Errorf("the waiting message's descriptors were dropped: %v", c.carried)
	}
}

// godbus sends a descriptor wherever the body holds one: in a struct's
// exported fields and behind a pointer as well as in slices, maps and
// variants. One the walk did not reach was never claimed by its
// message, and fell to the grace.
func TestCollectFDsReachesEveryPlaceGodbusEncodes(t *testing.T) {
	type inner struct {
		FD     dbus.UnixFD
		Hidden dbus.UnixFD `dbus:"-"`
		hidden dbus.UnixFD
	}
	type outer struct {
		Name string
		In   inner
		Ptr  *dbus.UnixFD
		Var  dbus.Variant
	}
	p := dbus.UnixFD(12)
	body := []any{
		dbus.UnixFD(10),
		outer{In: inner{FD: 11, Hidden: 90, hidden: 91}, Ptr: &p, Var: dbus.MakeVariant(dbus.UnixFD(13))},
		&inner{FD: 14},
		[]inner{{FD: 15}},
		map[string]dbus.Variant{"k": dbus.MakeVariant([]dbus.UnixFD{16})},
		[2]dbus.UnixFD{17, 10},
	}
	got := collectFDs(reflect.ValueOf(body), nil)
	sort.Ints(got)
	want := []int{10, 11, 12, 13, 14, 15, 16, 17}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("collected %v, want %v", got, want)
	}
	if got := collectFDs(reflect.ValueOf([]any{(*inner)(nil), nil}), nil); len(got) != 0 {
		t.Errorf("collected %v from nil pointers", got)
	}
	// And godbus does send exactly those.
	msg := &dbus.Message{
		Type: dbus.TypeSignal,
		Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldPath:      dbus.MakeVariant(dbus.ObjectPath("/p")),
			dbus.FieldInterface: dbus.MakeVariant("a.b"),
			dbus.FieldMember:    dbus.MakeVariant("S"),
			dbus.FieldSignature: dbus.MakeVariant(dbus.SignatureOf(body...)),
		},
		Body: body,
	}
	n, err := msg.CountFds()
	if err != nil {
		t.Fatal(err)
	}
	if n != 9 { // 10 is named twice
		t.Errorf("godbus counts %d descriptors in the body, the test expects 9", n)
	}
}

// /dev/null is opened when the connection's options are made, and a
// failure to open it is not remembered: it was opened on first need,
// once, so a daemon whose descriptor table was full at that moment
// closed every unsent descriptor by the clock from then on, the number
// free for the next file.
func TestDevNullIsOpenedEarlyAndRetried(t *testing.T) {
	nullFD.mu.Lock()
	saved := nullFD.fd
	nullFD.fd = -1
	nullFD.mu.Unlock()
	prev := openDevNull
	calls, fail := 0, true
	openDevNull = func() (int, error) {
		calls++
		if fail {
			return -1, unix.EMFILE
		}
		return prev()
	}
	t.Cleanup(func() {
		openDevNull = prev
		nullFD.mu.Lock()
		if nullFD.fd >= 0 && nullFD.fd != saved {
			unix.Close(nullFD.fd)
		}
		nullFD.fd = saved
		nullFD.mu.Unlock()
	})

	CloseReceivedFDs()
	if calls != 1 {
		t.Fatalf("/dev/null opened %d times when the options were made, want 1", calls)
	}
	if fd := devNull(); fd != -1 {
		t.Fatalf("devNull() = %d with the open failing", fd)
	}
	fail = false
	fd := devNull()
	if fd < 0 {
		t.Fatal("a failure to open /dev/null was remembered: it is not tried again")
	}
	before := calls
	if again := devNull(); again != fd || calls != before {
		t.Errorf("devNull() = %d after %d, with %d more opens: want the one descriptor kept", again, fd, calls-before)
	}
}

// nullDup is a descriptor of /dev/null for a test to hand over.
func nullDup(t *testing.T) int {
	t.Helper()
	fd, err := unix.Open("/dev/null", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("no /dev/null: %v", err)
	}
	return fd
}

// Descriptors waiting to be sent are bounded: behind a bus that does
// not read, a caller that keeps calling would otherwise add one per
// call up to the daemon's descriptor limit. The one a stalled reply
// carries counts, and its place is free again once the reply is out.
func TestUnsentDescriptorsAreBounded(t *testing.T) {
	const limit = 8
	_, peer, _, st, _ := stalledGive(t, time.Minute)
	base := unsent.open.Load()
	if base != 1 {
		t.Fatalf("%d descriptors counted with one reply waiting, want 1", base)
	}
	var held []int
	t.Cleanup(func() {
		for _, fd := range held {
			CloseUnsent(fd)
		}
	})
	for i := 1; i < limit; i++ {
		fd := nullDup(t)
		if err := CloseWhenSent(fd, time.Minute, limit); err != nil {
			unix.Close(fd)
			t.Fatalf("descriptor %d of %d refused: %v", i+1, limit, err)
		}
		held = append(held, fd)
	}
	over := nullDup(t)
	defer unix.Close(over)
	if err := CloseWhenSent(over, time.Minute, limit); err != ErrTooManyUnsent {
		t.Fatalf("descriptor %d: %v, want ErrTooManyUnsent", limit+1, err)
	}
	var null unix.Stat_t
	if err := unix.Stat("/dev/null", &null); err != nil {
		t.Fatal(err)
	}
	if !isFile(over, &null) {
		t.Error("the refused descriptor was closed: it is the caller's")
	}
	CloseUnsent(over) // not registered: must leave it alone
	if !isFile(over, &null) {
		t.Error("CloseUnsent closed a descriptor that was refused")
	}

	// The stalled reply goes out: its place is free.
	got := receiveFD(t, peer)
	if !isFile(got, st) {
		t.Error("the reply carried another file")
	}
	unix.Close(got)
	eventually(t, "the sent reply's place to be free", func() bool {
		return unsent.open.Load() == int64(limit)-1
	})
	again := nullDup(t)
	if err := CloseWhenSent(again, time.Minute, limit); err != nil {
		unix.Close(again)
		t.Fatalf("after the reply was sent: %v", err)
	}
	held = append(held, again)
}
