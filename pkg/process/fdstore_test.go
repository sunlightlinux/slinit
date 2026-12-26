package process

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
)

func TestParseNotifyMessageBasic(t *testing.T) {
	body := []byte("READY=1\nSTATUS=Listening\nFDSTORE=1\nFDNAME=upstream\n")
	m := ParseNotifyMessage(body)
	if !m.Ready {
		t.Error("Ready should be true")
	}
	if m.Status != "Listening" {
		t.Errorf("Status: got %q want %q", m.Status, "Listening")
	}
	if !m.FDStore {
		t.Error("FDStore should be true")
	}
	if m.FDName != "upstream" {
		t.Errorf("FDName: got %q want %q", m.FDName, "upstream")
	}
}

func TestParseNotifyMessageIgnoresUnknownAndComments(t *testing.T) {
	body := []byte("# comment\nUNKNOWN=ignored\n\nREADY=1\n")
	m := ParseNotifyMessage(body)
	if !m.Ready {
		t.Error("Ready not parsed")
	}
}

func TestParseNotifyMessageEmpty(t *testing.T) {
	m := ParseNotifyMessage(nil)
	if m.Ready || m.FDStore || m.Watchdog || m.Stopping {
		t.Errorf("empty body: got %+v", m)
	}
}

// --- FDStore behaviour ---

func makeTempFile(t *testing.T, name string) *os.File {
	t.Helper()
	f, err := os.CreateTemp("", "fdstore-"+name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.Remove(f.Name())
	})
	return f
}

func TestFDStoreAddRespectsMax(t *testing.T) {
	s := NewFDStore(2)
	if err := s.Add(FDStoreEntry{Name: "a", File: makeTempFile(t, "a")}); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(FDStoreEntry{Name: "b", File: makeTempFile(t, "b")}); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(FDStoreEntry{Name: "c", File: makeTempFile(t, "c")}); err == nil {
		t.Error("3rd Add should have been rejected (full)")
	}
	if s.Len() != 2 {
		t.Errorf("Len: got %d want 2", s.Len())
	}
}

func TestFDStoreDrainEmptiesAndReturns(t *testing.T) {
	s := NewFDStore(3)
	a := makeTempFile(t, "a")
	s.Add(FDStoreEntry{Name: "a", File: a})
	out := s.Drain()
	if len(out) != 1 || out[0].File != a {
		t.Errorf("drain: got %+v", out)
	}
	if s.Len() != 0 {
		t.Errorf("len after drain: got %d", s.Len())
	}
	// A second drain returns nothing.
	if got := s.Drain(); len(got) != 0 {
		t.Errorf("2nd drain: got %d entries", len(got))
	}
}

func TestFDStoreDisabledRejects(t *testing.T) {
	s := NewFDStore(0)
	f := makeTempFile(t, "rej")
	err := s.Add(FDStoreEntry{Name: "x", File: f})
	if err == nil {
		t.Error("Add with max=0 should error")
	}
	if s.Len() != 0 {
		t.Errorf("Len: got %d", s.Len())
	}
}

func TestParseNotifyMessageFDStoreRemoval(t *testing.T) {
	m := ParseNotifyMessage([]byte("FDSTOREREMOVE=1\nFDNAME=old\n"))
	if !m.FDStoreRemove || m.FDName != "old" || m.HasFDStoreWipe {
		t.Errorf("FDSTOREREMOVE=1: got %+v", m)
	}
	m = ParseNotifyMessage([]byte("FDSTOREWIPE=conn-*\n"))
	if !m.HasFDStoreWipe || m.FDStoreWipe != "conn-*" {
		t.Errorf("FDSTOREWIPE=conn-*: got %+v", m)
	}
	// An empty pattern is present but invalid; OnNotify must be able to
	// tell it from no FDSTOREWIPE= at all.
	m = ParseNotifyMessage([]byte("FDSTOREWIPE=\n"))
	if !m.HasFDStoreWipe || m.FDStoreWipe != "" {
		t.Errorf("FDSTOREWIPE= (empty): got %+v", m)
	}
}

// The cases sd_notify(3) spells out for FDSTOREWIPE=, which follows
// fnmatch(3) with no flags, plus the set syntax fnmatch has.
func TestMatchFDName(t *testing.T) {
	for _, c := range []struct {
		pattern, name string
		want          bool
	}{
		{"*", "anything", true},
		{"*", "", true},        // matches empty names
		{"*", ".hidden", true}, // and a leading dot
		{"*", "a/b", true},     // and slashes: no FNM_PATHNAME
		{"conn-*", "conn-12", true},
		{"conn-*", "conn", false},
		{"listener", "listener", true}, // no wildcard: exact name only
		{"listener", "listener2", false},
		{"Listener", "listener", false}, // case-sensitive
		{"a?c", "abc", true},
		{"a?c", "a/c", true},
		{"a?c", "ac", false},
		{"[ab]x", "bx", true},
		{"[ab]x", "cx", false},
		{"[!ab]x", "cx", true},
		{"[^ab]x", "ax", false},
		{"[a-c]", "b", true},
		{"[a-c]", "d", false},
		{"[]]", "]", true}, // ']' first in a set is a member
		{`\*`, "*", true},  // escaped wildcard is literal
		{`\*`, "x", false},
		{"[ab", "[ab", true}, // unclosed '[' is literal
		{"[ab", "a", false},
		{"*a*b*", "xxaYYbzz", true},
		{"*a*b*", "xxbYYazz", false},
	} {
		if got := MatchFDName(c.pattern, c.name); got != c.want {
			t.Errorf("MatchFDName(%q, %q) = %v, want %v", c.pattern, c.name, got, c.want)
		}
	}
}

func TestValidFDName(t *testing.T) {
	for _, ok := range []string{"stored", "conn-*", "a b", strings.Repeat("x", 255)} {
		if !ValidFDName(ok) {
			t.Errorf("ValidFDName(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "a:b", "tab\there", "nl\n", "\x7f", strings.Repeat("x", 256)} {
		if ValidFDName(bad) {
			t.Errorf("ValidFDName(%q) = true, want false", bad)
		}
	}
}

func TestFDStoreRemoveClosesWhatItDrops(t *testing.T) {
	s := NewFDStore(8)
	files := map[string]*os.File{}
	for _, name := range []string{"conn-1", "listener", "conn-2"} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		files[name] = r
		if err := s.Add(FDStoreEntry{Name: name, File: r}); err != nil {
			t.Fatal(err)
		}
	}
	if n := s.Remove(func(name string) bool { return MatchFDName("conn-*", name) }); n != 2 {
		t.Fatalf("Remove(conn-*) dropped %d, want 2", n)
	}
	if s.Len() != 1 {
		t.Fatalf("store has %d entries after the wipe, want 1", s.Len())
	}
	for name, f := range files {
		closed := errors.Is(f.Close(), os.ErrClosed)
		if wantClosed := name != "listener"; closed != wantClosed {
			t.Errorf("%s: closed by Remove = %v, want %v", name, closed, wantClosed)
		}
	}
	if left := s.Drain(); len(left) != 1 || left[0].Name != "listener" {
		t.Errorf("left in the store: %v, want only listener", left)
	}
}

// A service picks the pattern and PID 1 runs the match: a backtracking
// '*' takes exponential time on this, the linear form does not.
func TestMatchFDNameIsLinear(t *testing.T) {
	pattern := strings.Repeat("*a", 120) + "*b"
	name := strings.Repeat("a", 255)
	start := time.Now()
	if MatchFDName(pattern, name) {
		t.Fatal("matched a name with no 'b'")
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("worst-case match took %v; the matcher backtracks", d)
	}
}

// matchFDNameRef is the obvious recursive matcher, kept only as the
// reference the linear one is fuzzed against.
func matchFDNameRef(pattern, name string) bool {
	if pattern == "" {
		return name == ""
	}
	if pattern[0] == '*' {
		// "**" is "*"; collapsing keeps the reference usable, since a
		// run of stars is exactly what makes it exponential.
		pattern = strings.TrimLeft(pattern, "*")
		for i := 0; i <= len(name); i++ {
			if matchFDNameRef(pattern, name[i:]) {
				return true
			}
		}
		return false
	}
	if name == "" {
		return false
	}
	next, ok := matchFDNameOne(pattern, 0, name[0])
	return ok && matchFDNameRef(pattern[next:], name[1:])
}

func FuzzMatchFDName(f *testing.F) {
	for _, s := range [][2]string{
		{"*", ""}, {"conn-*", "conn-1"}, {"[!a-c]?*x", "dzzx"}, {`\*[]]*`, "*]q"}, {"[ab", "[ab"}, {"*a*b", "xaxb"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, pattern, name string) {
		if len(pattern) > 16 || len(name) > 16 {
			return // keep the exponential reference fast
		}
		if got, want := MatchFDName(pattern, name), matchFDNameRef(pattern, name); got != want {
			t.Fatalf("MatchFDName(%q, %q) = %v, reference says %v", pattern, name, got, want)
		}
	})
}

// FuzzParseNotifyMessage: PID 1 parses whatever a service sends on its
// notify socket; no datagram may panic it or yield a negative duration.
func FuzzParseNotifyMessage(f *testing.F) {
	for _, s := range []string{
		"READY=1", "STATUS=up\nWATCHDOG=1", "EXTEND_TIMEOUT_USEC=30000000",
		"WATCHDOG=trigger\nWATCHDOG_USEC=0", "WATCHDOG_USEC=18446744073709551615",
		"RELOADING=1\nMONOTONIC_USEC=123", "ERRNO=5\nBUSERROR=org.x.Y", "RESTART_RESET=1",
		"FDSTORE=1\nFDNAME=a", "FDSTOREWIPE=", "FDSTOREREMOVE=1\nFDNAME=", "=\n\n#x\nnoeq",
		"EXTEND_TIMEOUT_USEC=-1", "ERRNO=99999999999",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		m := ParseNotifyMessage(b)
		if m.ExtendTimeout < 0 || m.WatchdogUSec < 0 || m.Errno < 0 {
			t.Fatalf("negative value from %q: %+v", b, m)
		}
	})
}

// A daemon that sends its listener again at each reload filled the store
// with copies of it, and the next descriptor was refused.
func TestFDStoreTakesADescriptorOnce(t *testing.T) {
	s := NewFDStore(2)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	for i := 0; i < 3; i++ {
		fd, err := unix.FcntlInt(r.Fd(), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Add(FDStoreEntry{Name: "a", File: os.NewFile(uintptr(fd), "a")}); err != nil {
			t.Fatalf("copy %d: %v", i, err)
		}
	}
	if s.Len() != 1 {
		t.Errorf("the store holds %d copies of one descriptor", s.Len())
	}
	if err := s.Add(FDStoreEntry{Name: "b", File: w}); err != nil || s.Len() != 2 {
		t.Errorf("the pipe's other end: %v, store holds %d, want 2", err, s.Len())
	}
	s.Close()
}

// While too many closes wait, the kernel drops what is sent.
func TestNotifyTakesNoDescriptorsWhileClosesWait(t *testing.T) {
	l := testNotifyListener(t)
	defer l.Stop()
	l.closer.AddPending(unixsock.MaxPendingCloses)
	got := fdCapture{ch: make(chan []*os.File, 1)}
	l.Start(got)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	next := func() int {
		t.Helper()
		sendNotify(t, l.Path(), "FDSTORE=1", int(r.Fd()))
		select {
		case fds := <-got.ch:
			for _, f := range fds {
				f.Close()
			}
			return len(fds)
		case <-time.After(20 * time.Second):
			t.Fatal("no message")
			return 0
		}
	}
	if n := next(); n != 0 {
		t.Errorf("%d descriptors taken", n)
	}
	l.closer.AddPending(-unixsock.MaxPendingCloses)
	// The reader chose the room for the next message before it waited.
	next()
	if n := next(); n != 1 {
		t.Errorf("%d descriptors taken after the closes ended, want 1", n)
	}
}

// Only the whole lines of a message longer than the buffer count.
func TestNotifyMessageTooLong(t *testing.T) {
	l := testNotifyListener(t)
	defer l.Stop()
	got := make(notifyChan, 1)
	l.Start(got)
	body := "READY=1\nSTATUS="
	body += strings.Repeat("x", 4096-len(body)-len("\nMAINPID=12")) + "\nMAINPID=1234"
	sendNotify(t, l.Path(), body)
	select {
	case m := <-got:
		if !m.Ready || m.HasMainPID {
			t.Errorf("READY=1 %v, MAINPID=%d taken %v; want the first and not the cut one", m.Ready, m.MainPID, m.HasMainPID)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no message")
	}
}

// A field spelled as systemd knows it wins over one that only slinit takes.
func TestParseNotifyMessageSpelling(t *testing.T) {
	for _, body := range []string{"status=x\nSTATUS=y", "STATUS=y\nstatus=x", "STATUS=y\nSTATUS=x"} {
		if m := ParseNotifyMessage([]byte(body)); m.Status != "y" {
			t.Errorf("%q: %q, want y", body, m.Status)
		}
	}
}

// A connection that was closed does not keep a live one out of a full
// store, unless it was stored with FDPOLL=0. A regular file has no other
// end.
func TestFDStoreMakesRoomFromEnded(t *testing.T) {
	s := NewFDStore(3)
	pair := func() (*os.File, *os.File) {
		t.Helper()
		fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		a, b := os.NewFile(uintptr(fds[0]), "a"), os.NewFile(uintptr(fds[1]), "b")
		t.Cleanup(func() { a.Close(); b.Close() })
		return a, b
	}
	names := func() (n string) {
		for _, e := range s.Entries() {
			n += e.Name + " "
		}
		return n
	}
	add := func(name string, f *os.File, noPoll, want bool) {
		t.Helper()
		if err := s.Add(FDStoreEntry{Name: name, File: f, NoPoll: noPoll}); (err == nil) != want {
			t.Errorf("Add(%s): %v; store: %s", name, err, names())
		}
	}
	gone, gonePeer := pair()
	pinned, pinnedPeer := pair()
	live1, _ := pair()
	live2, _ := pair()
	add("gone", gone, false, true)
	add("file", makeTempFile(t, "f"), false, true)
	add("pinned", pinned, true, true)
	add("live1", live1, false, false) // nothing has ended yet
	gonePeer.Close()
	pinnedPeer.Close()
	live3, _ := pair()
	add("live2", live2, false, true)
	add("live3", live3, false, false)
	if got := names(); got != "file pinned live2 " {
		t.Errorf("store: %s", got)
	}
	if m := ParseNotifyMessage([]byte("FDSTORE=1\nFDPOLL=0")); !m.FDNoPoll {
		t.Error("FDPOLL=0 not read")
	}
	if m := ParseNotifyMessage([]byte("FDSTORE=1\nFDPOLL=1")); m.FDNoPoll {
		t.Error("FDPOLL=1 read as 0")
	}
}

// Only a socket or a pipe is polled: the poll handler of another file, one
// on a FUSE mount, may wait for its server, with the store locked.
func TestFDStorePollsOnlySocketsAndPipes(t *testing.T) {
	orig := pollFunc
	t.Cleanup(func() { pollFunc = orig })
	var polled []int32
	pollFunc = func(fds []unix.PollFd, timeout int) (int, error) {
		for _, p := range fds {
			polled = append(polled, p.Fd)
		}
		return orig(fds, timeout)
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	sp, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	sock, sockPeer := os.NewFile(uintptr(sp[0]), "sock"), os.NewFile(uintptr(sp[1]), "peer")
	defer sock.Close()
	defer sockPeer.Close()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()

	s := NewFDStore(4)
	for _, f := range []*os.File{makeTempFile(t, "f"), null, sock, w} {
		if err := s.Add(FDStoreEntry{Name: "x", File: f}); err != nil {
			t.Fatal(err)
		}
	}
	sockFD, wFD := int32(sock.Fd()), int32(w.Fd())
	r.Close() // the pipe has nobody to read it any more
	if err := s.Add(FDStoreEntry{Name: "new", File: makeTempFile(t, "g")}); err != nil {
		t.Errorf("no room made from the pipe: %v", err)
	}
	if want := []int32{-1, -1, sockFD, wFD}; !slices.Equal(polled, want) {
		t.Errorf("polled %v, want %v", polled, want)
	}
}
