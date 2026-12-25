package journald

import (
	"encoding/binary"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

type keepSink struct {
	mu   sync.Mutex
	evts []*journal.Event
}

func (s *keepSink) Handle(e *journal.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evts = append(s.evts, e)
	return nil
}
func (*keepSink) Close() error { panic("the sockets of systemd's clients closed the sink") }

// find waits for an entry with the message msg.
func (s *keepSink) find(t *testing.T, msg string) *journal.Event {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		s.mu.Lock()
		evts := s.evts
		s.mu.Unlock()
		if i := slices.IndexFunc(evts, func(e *journal.Event) bool { return e.Msg == msg }); i >= 0 {
			return evts[i]
		}
	}
	t.Fatalf("no entry %.60q", msg)
	return nil
}

func binaryField(name, value string) string {
	return name + "\n" + string(binary.LittleEndian.AppendUint64(nil, uint64(len(value)))) + value + "\n"
}

func nativeEntries(data string, more bool) (evts []*journal.Event) {
	for rest := []byte(data); len(rest) > 0; {
		var e *journal.Event
		if e, rest = nextNativeEntry(rest, more, nativeEntryMaxUnpriv); e != nil {
			evts = append(evts, e)
		}
	}
	return evts
}

func TestNativeProtocol(t *testing.T) {
	long := strings.Repeat("x", 100<<10)
	many := "MESSAGE=many\n"
	for i := range 2000 {
		many += "F" + strings.Repeat("A", i%60) + string(rune('A'+i%26)) + "=v\n"
	}
	for name, c := range map[string]struct {
		in   string
		more bool
		msgs []string
		want func(e *journal.Event) bool
	}{
		"text": {in: "MESSAGE=a=b\nPRIORITY=3\nSYSLOG_IDENTIFIER=me\nCODE_FILE=x.c\n", msgs: []string{"a=b"}, want: func(e *journal.Event) bool {
			return e.Prio == 3 && e.SyslogIdentifier == "me" && e.Fields["CODE_FILE"] == "x.c"
		}},
		"binary":    {in: binaryField("MESSAGE", "a\nb\x00c") + "K=v\n", msgs: []string{"a\nb\x00c"}, want: func(e *journal.Event) bool { return e.Fields["K"] == "v" }},
		"several":   {in: "MESSAGE=a\n\nMESSAGE=b\n\n\nMESSAGE=c\n", msgs: []string{"a", "b", "c"}},
		"comments":  {in: "#x\n.y=1\nMESSAGE=a\n", msgs: []string{"a"}, want: func(e *journal.Event) bool { return len(e.Fields) == 0 }},
		"trusted":   {in: "_PID=1\n_UID=0\n" + binaryField("_COMM", "x") + "MESSAGE=a\n", msgs: []string{"a"}, want: func(e *journal.Event) bool { return len(e.Fields) == 0 && e.Pid == 0 }},
		"bad names": {in: "1A=x\nlower=x\n=x\nA B=x\n" + strings.Repeat("A", 65) + "=x\n" + strings.Repeat("A", 64) + "=y\nMESSAGE=a\n", msgs: []string{"a"}, want: func(e *journal.Event) bool { return len(e.Fields) == 1 }},
		"twice":     {in: "MESSAGE=a\nMESSAGE=b\nK=1\nK=2\n", msgs: []string{"a"}, want: func(e *journal.Event) bool { return e.Fields["K"] == "1" }},
		"priority":  {in: "PRIORITY=9\nMESSAGE=a\n", msgs: []string{"a"}, want: func(e *journal.Event) bool { return e.Prio == journal.PriorityInfo }},
		"no end":    {in: "MESSAGE=a\nK=v", msgs: []string{"a"}, want: func(e *journal.Event) bool { return len(e.Fields) == 0 }},
		"short":     {in: "K=v\nMESSAGE\n\x05\x00", msgs: []string{""}},
		"too long":  {in: "K=v\nMESSAGE\n\xff\xff\xff\xff\xff\xff\xff\xffabc\n", msgs: []string{""}},
		"cut value": {in: "K=v\nMESSAGE\n\xff\xff\x00\x00\x00\x00\x00\x00abc", more: true, msgs: []string{"abc"}},
		"large":     {in: "K=" + long + "\nMESSAGE=" + long + "\n", msgs: []string{long[:nativeEntryMaxUnpriv/4*3]}, want: func(e *journal.Event) bool { return len(e.Fields["K"]) > 1000 }},
		"many":      {in: many, msgs: []string{"many"}, want: func(e *journal.Event) bool { return len(e.Fields) == journal.MaxFields }},
		"nothing":   {in: "\n\n_A=1\n\n"},
	} {
		evts := nativeEntries(c.in, c.more)
		var msgs []string
		for _, e := range evts {
			msgs = append(msgs, e.Msg)
		}
		if !slices.Equal(msgs, c.msgs) {
			t.Errorf("%s: messages %.80q, want %.80q", name, msgs, c.msgs)
		} else if c.want != nil && !c.want(evts[0]) {
			t.Errorf("%s: %.200v", name, *evts[0])
		}
	}
}

func FuzzNativeProtocol(f *testing.F) {
	f.Add([]byte("MESSAGE=a\nPRIORITY=3\n\nMESSAGE=b\n"), false)
	f.Add([]byte(binaryField("MESSAGE", "a\nb")+"K=v\n#c\n"), false)
	f.Add([]byte("K=v\nMESSAGE\n\xff\xff\xff\xff\xff\xff\xff\xffabc\n"), true)
	f.Fuzz(func(t *testing.T, data []byte, more bool) {
		for rest := data; len(rest) > 0; {
			before := len(rest)
			var e *journal.Event
			e, rest = nextNativeEntry(rest, more, 1024)
			if len(rest) >= before {
				t.Fatalf("%d bytes left of %d", len(rest), before)
			}
			if e == nil {
				continue
			}
			size := len(e.Msg) + len(e.SyslogIdentifier)
			for k, v := range e.Fields {
				if size += len(k) + 1 + len(v); len(k) > nativeNameMax {
					t.Fatalf("name %q", k)
				}
			}
			e.Now()
			if err := e.Validate(); err != nil {
				t.Fatal(err)
			}
			if size > 1024+nativeIdentMax || size > len(data) || e.Pid != 0 || e.Uid != 0 || e.Unit != "" || e.Comm != "" || e.UserUnit != "" {
				t.Fatalf("%d bytes kept, of %d: %+v", size, len(data), *e)
			}
		}
	})
}

func startNative(t *testing.T, path string) *keepSink {
	t.Helper()
	sink := &keepSink{}
	r, err := NewNativeReceiver(path, NewClients(sink))
	if err != nil {
		t.Fatal(err)
	}
	r.Run(t.Context())
	t.Cleanup(func() { r.Stop() })
	return sink
}

func sendNative(t *testing.T, path, data string, fds ...int) {
	t.Helper()
	sock, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(sock)
	var oob []byte
	if len(fds) > 0 {
		oob = unix.UnixRights(fds...)
	}
	if err := unix.Sendmsg(sock, []byte(data), oob, &unix.SockaddrUnix{Name: path}, 0); err != nil {
		t.Fatal(err)
	}
}

func memfd(t *testing.T, data string, size int64) int {
	t.Helper()
	fd, err := unix.MemfdCreate("x", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	if _, err := unix.Write(fd, []byte(data)); err != nil {
		t.Fatal(err)
	}
	if size > 0 {
		if err := unix.Ftruncate(fd, size); err != nil {
			t.Fatal(err)
		}
	}
	return fd
}

func TestNativeSocket(t *testing.T) {
	path := tmpSocketPath(t)
	sink := startNative(t, path)
	sendNative(t, path, "MESSAGE=hello\n_PID=1\nMESSAGE_ID=ab\n")
	e := sink.find(t, "hello")
	if e.Pid != os.Getpid() || e.Uid != os.Getuid() || e.Comm == "" || e.Transport != journal.TransportNative ||
		e.Fields["MESSAGE_ID"] != "ab" || len(e.Fields) != 1 || e.Unit != "" || e.Ts == 0 {
		t.Errorf("%+v", *e)
	}

	// A file, sealed or not; one of 1 TiB with a hole after its start.
	long := strings.Repeat("y", 40<<10)
	sendNative(t, path, "", memfd(t, binaryField("MESSAGE", long), 0))
	sink.find(t, long)
	sendNative(t, path, "", memfd(t, "MESSAGE=sparse\n\n", 1<<40))
	sink.find(t, "sparse")

	// What is not one: none of these may stop the reader, nor be kept open.
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	var bad []int
	for _, p := range []string{fifo, "/dev/zero", "/dev/null", "/proc/self/maps", t.TempDir()} {
		flags := unix.O_RDONLY | unix.O_CLOEXEC
		if p == fifo {
			flags = unix.O_RDWR | unix.O_CLOEXEC
		}
		fd, err := unix.Open(p, flags, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer unix.Close(fd)
		bad = append(bad, fd)
		sendNative(t, path, "", fd)
	}
	open := func() int { ents, _ := os.ReadDir("/proc/self/fd"); return len(ents) }
	before := open()
	mem := memfd(t, "MESSAGE=never\n", 0)
	for range 20 {
		sendNative(t, path, "", slices.Repeat([]int{mem}, 200)...)
	}
	sendNative(t, path, "", mem, bad[0])
	sendNative(t, path, "MESSAGE=with descriptors\n", mem)
	sink.find(t, "with descriptors")
	sendNative(t, path, "MESSAGE=last\n")
	sink.find(t, "last")
	for end := time.Now().Add(10 * time.Second); open() > before+2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d descriptors open, %d before", open(), before)
		}
	}
	for _, e := range sink.evts {
		if e.Msg == "never" {
			t.Error("took an entry from one of several descriptors")
		}
	}
}

// A user past the rate limit is dropped, by entry and not by datagram, and
// a note says so.
func TestNativeRateLimit(t *testing.T) {
	uid := uint32(os.Getuid())
	sink := &keepSink{}
	c := NewClients(sink)
	r := newReceiver("", nil)
	limit := journal.UIDRateLimit(uid)
	c.handleNative(r, []byte(strings.Repeat("MESSAGE=m\n\n", limit+50)), credOOB(1, int(uid)), 0)
	c.handleNative(r, []byte("MESSAGE=m\n"), credOOB(1, int(uid)), 0)
	if len(sink.evts) != limit {
		t.Errorf("%d entries stored, want %d", len(sink.evts), limit)
	}
}

func TestClientSocketClaim(t *testing.T) {
	path := tmpSocketPath(t)
	c := NewClients(&keepSink{})
	open := map[string]func() (stop func(), err error){
		"native": func() (func(), error) {
			r, err := NewNativeReceiver(path, c)
			if err != nil {
				return nil, err
			}
			return func() { r.Stop() }, nil
		},
		"stdout": func() (func(), error) {
			s, err := NewStreamServer(path, c)
			if err != nil {
				return nil, err
			}
			return func() { s.Stop() }, nil
		},
	}
	for name, start := range open {
		for _, network := range []string{"unixgram", "unix"} {
			var other interface{ Close() error }
			var err error
			if network == "unix" {
				other, err = net.Listen(network, path)
			} else {
				other, err = net.ListenPacket(network, path)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := start(); !errors.Is(err, ErrSocketServed) {
				t.Errorf("%s: a %s socket that is served: %v", name, network, err)
			}
			if l, ok := other.(*net.UnixListener); ok {
				l.SetUnlinkOnClose(false)
			}
			other.Close() // leaves its file
			stop, err := start()
			if err != nil {
				t.Fatalf("%s: a stale %s socket: %v", name, network, err)
			}
			// Another daemon takes the path over: its file stays.
			os.Remove(path)
			next, err := net.ListenPacket("unixgram", path)
			if err != nil {
				t.Fatal(err)
			}
			stop()
			if _, err := os.Lstat(path); err != nil {
				t.Errorf("%s: removed another daemon's socket: %v", name, err)
			}
			next.Close()
			os.Remove(path)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := start(); err == nil {
			t.Errorf("%s: replaced a regular file", name)
		}
		os.Remove(path)
	}
}

// The clients systemd itself ships, against the sockets, in a mount
// namespace where these are at the paths they have built in.
func TestSystemdClients(t *testing.T) {
	if _, err := os.Stat("/run/systemd/journal"); err != nil {
		t.Skip("no /run/systemd/journal to mount on")
	}
	for _, p := range []string{"unshare", "systemd-cat", "logger"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip(err)
		}
	}
	dir := filepath.Dir(tmpSocketPath(t))
	run := func(script string) ([]byte, error) {
		cmd := exec.Command("unshare", "-rm", "sh", "-c", "mount --bind "+dir+" /run/systemd/journal || exit 77; "+script)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		return cmd.CombinedOutput()
	}
	if out, err := run("true"); err != nil {
		t.Skipf("no mount namespace here: %v: %s", err, out)
	}
	sink := &keepSink{}
	c := NewClients(sink)
	r, err := NewNativeReceiver(filepath.Join(dir, "socket"), c)
	if err != nil {
		t.Fatal(err)
	}
	r.Run(t.Context())
	defer r.Stop()
	s, err := NewStreamServer(filepath.Join(dir, "stdout"), c)
	if err != nil {
		t.Fatal(err)
	}
	s.Run()
	defer s.Stop()

	if out, err := run(`printf 'MESSAGE=by logger\nMESSAGE_ID=0123456789abcdef0123456789abcdef\nCODE_FILE=a.c\n' | logger --journald
systemd-cat -t ident -p warning sh -c 'echo by cat; echo "<3>with a level"'
head -c 300000 /dev/zero | tr '\0' z > /tmp/z.$$ 2>/dev/null; { printf MESSAGE=; cat /tmp/z.$$; echo; echo KIND=large; } | logger --journald; rm -f /tmp/z.$$`); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if e := sink.find(t, "by logger"); e.Fields["MESSAGE_ID"] != "0123456789abcdef0123456789abcdef" || e.Fields["CODE_FILE"] != "a.c" || e.Uid != os.Getuid() {
		t.Errorf("logger --journald: %+v", *e)
	}
	if e := sink.find(t, "by cat"); e.SyslogIdentifier != "ident" || e.Prio != journal.PriorityWarning || e.Transport != journal.TransportStdout {
		t.Errorf("systemd-cat: %+v", *e)
	}
	if e := sink.find(t, "with a level"); e.Prio != journal.PriorityError {
		t.Errorf("systemd-cat, a line with a level: %+v", *e)
	}
	// Larger than a datagram: libsystemd sends a memfd.
	if e := sink.find(t, strings.Repeat("z", nativeEntryMaxUnpriv/4*3)); e.Fields["KIND"] != "large" {
		t.Errorf("a large entry: %v", e.Fields)
	}
}
