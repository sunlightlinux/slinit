package main

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/coredump"
)

const testBoot = "0123456789abcdef0123456789abcdef"

// harness points the helper at a fake /proc, a temp storage directory,
// a syslog socket it listens on, and a config file of the test's own.
type harness struct {
	proc, storage, conf string
	log                 *net.UnixConn
	exe                 string
	grants              []uint32 // uids given read access, one per file
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	base := t.TempDir()
	h := &harness{
		proc:    filepath.Join(base, "proc"),
		storage: filepath.Join(base, "var", "coredump"),
		conf:    filepath.Join(base, "coredump.conf"),
		exe:     filepath.Join(base, "bin", "crasher"),
	}
	os.MkdirAll(filepath.Join(h.proc, "sys", "kernel", "random"), 0o755)
	os.WriteFile(filepath.Join(h.proc, "sys", "kernel", "random", "boot_id"),
		[]byte("01234567-89ab-cdef-0123-456789abcdef\n"), 0o444)
	h.pipeLimit(t, "16")
	os.MkdirAll(filepath.Dir(h.exe), 0o755)
	os.WriteFile(h.exe, []byte("\x7fELF\x02\x01\x01rest-of-binary"), 0o755)

	sock := filepath.Join(base, "log")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	h.log = l
	t.Cleanup(func() { l.Close() })

	oldACL := setACL
	setACL = func(fd int, uid uint32) error {
		h.grants = append(h.grants, uid)
		return nil
	}
	t.Cleanup(func() { setACL = oldACL })
	saved := []any{procRoot, storageDir, configPaths, logSocket, kmsgPath}
	procRoot, storageDir, configPaths = h.proc, h.storage, []string{h.conf}
	logSocket, kmsgPath = sock, filepath.Join(base, "kmsg")
	fixedFS(t, 1<<40, 1<<40)
	t.Cleanup(func() {
		procRoot, storageDir = saved[0].(string), saved[1].(string)
		configPaths = saved[2].([]string)
		logSocket, kmsgPath = saved[3].(string), saved[4].(string)
	})
	return h
}

func (h *harness) pipeLimit(t *testing.T, v string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.proc, "sys", "kernel", "core_pipe_limit"), []byte(v+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// pidfd makes /proc/self/fdinfo/FD say the pidfd names pid.
func (h *harness) pidfd(t *testing.T, fd, pid string) {
	t.Helper()
	d := filepath.Join(h.proc, "self", "fdinfo")
	os.MkdirAll(d, 0o755)
	if err := os.WriteFile(filepath.Join(d, fd), []byte("pos:\t0\nflags:\t02000002\nPid:\t"+pid+"\nNSpid:\t"+pid+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// process creates /proc/PID for a crashing process of the given ids;
// setuid makes its effective uid root and sets AT_SECURE.
func (h *harness) process(t *testing.T, pid string, comm string, setuid bool) {
	t.Helper()
	d := filepath.Join(h.proc, pid)
	os.MkdirAll(d, 0o755)
	euid, secure := "1000", uint64(0)
	if setuid {
		euid, secure = "0", 1
	}
	status := "Name:\tcrasher\nUid:\t1000\t" + euid + "\t" + euid + "\t" + euid + "\nGid:\t100\t100\t100\t100\n" +
		"CapPrm:\t0000000000000000\nCapEff:\t0000000000000000\n"
	files := map[string]string{
		"comm":    comm + "\n",
		"cmdline": "crasher\x00--flag\x00",
		"cgroup":  "0::/system/crasher\n",
		"status":  status,
		"auxv":    string(ids(secure, 1000, 1000, 100, 100)),
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	os.Symlink(h.exe, filepath.Join(d, "exe"))
	os.Symlink("/home/user", filepath.Join(d, "cwd"))
	os.Symlink("/", filepath.Join(d, "root"))
	os.MkdirAll(filepath.Join(d, "ns"), 0o755)
	os.MkdirAll(filepath.Join(h.proc, "self", "ns"), 0o755)
	os.Symlink("user:[4026531837]", filepath.Join(d, "ns", "user"))
	os.Symlink("user:[4026531837]", filepath.Join(h.proc, "self", "ns", "user"))
	os.MkdirAll(filepath.Join(d, "task", pid), 0o755)
	os.WriteFile(filepath.Join(d, "task", pid, "status"), []byte(status), 0o444)
}

// crash runs the helper with core on its standard input and returns
// the log line it sent.
func (h *harness) crash(t *testing.T, core []byte, args ...string) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		w.Write(core)
		w.Close()
	}()
	defer r.Close()
	if err := run(args, r); err != nil {
		t.Fatalf("run: %v", err)
	}
	h.log.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 4096)
	n, err := h.log.Read(buf)
	if err != nil {
		t.Fatalf("no log line: %v", err)
	}
	return string(buf[:n])
}

func (h *harness) record(t *testing.T, stem string) *coredump.Record {
	t.Helper()
	rec, err := coredump.ReadRecord(filepath.Join(h.storage, stem+coredump.RecordSuffix))
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestEndToEndStoresCore(t *testing.T) {
	h := newHarness(t)
	h.process(t, "4242", "crash.er/x", false)
	core := bytes.Repeat([]byte("\x7fELF core "), 5000)

	line := h.crash(t, core, "4242", "1000", "100", "11", "1700000000", "18446744073709551615", "box", "1")
	if !strings.HasPrefix(line, "<26>slinit-coredump[") ||
		!strings.Contains(line, `Process 4242 (crash\x2eer\x2fx) of user 1000 dumped core.`) {
		t.Fatalf("log line %q", line)
	}

	stem := `core.crash\x2eer\x2fx.1000.` + testBoot + `.4242.1700000000000000`
	corePath := filepath.Join(h.storage, stem+".gz")
	st, err := os.Lstat(corePath)
	if err != nil {
		t.Fatalf("core not stored: %v (dir: %v)", err, dirNames(h.storage))
	}
	if st.Mode() != 0o640 {
		t.Errorf("core mode %v, want 0640", st.Mode())
	}
	f, _ := os.Open(corePath)
	defer f.Close()
	zr, err := coredump.Decompress(corePath, f)
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	got.ReadFrom(zr)
	if !bytes.Equal(got.Bytes(), core) {
		t.Fatalf("stored core differs: %d bytes, want %d", got.Len(), len(core))
	}

	rec := h.record(t, stem)
	want := coredump.Record{
		MessageID: coredump.MessageID, Message: rec.Message,
		PID: 4242, UID: 1000, GID: 100, Signal: 11, SignalName: "SIGSEGV",
		Timestamp: 1700000000000000, RLimit: 1<<64 - 1, Hostname: "box",
		Comm: "crash.er/x", Exe: h.exe, Cmdline: "crasher --flag", Cgroup: "/system/crasher",
		Cwd: "/home/user", Root: "/", BootID: testBoot, Filename: corePath, Size: uint64(len(core)),
	}
	if *rec != want {
		t.Fatalf("record\n got %+v\nwant %+v", *rec, want)
	}
	if !strings.HasSuffix(line, rec.Message) {
		t.Errorf("record message %q is not the logged one %q", rec.Message, line)
	}
	if n := dirNames(h.storage); len(n) != 2 {
		t.Errorf("storage holds %v; a temp file was left behind?", n)
	}

	// The user was granted read access to the core and the record.
	if fmt.Sprint(h.grants) != "[1000 1000]" {
		t.Errorf("grants %v, want the core and the record for uid 1000", h.grants)
	}
	if rec.Size != uint64(len(core)) {
		t.Errorf("size %d, want %d", rec.Size, len(core))
	}
}

func TestEndToEndSetuidGetsNoACL(t *testing.T) {
	h := newHarness(t)
	h.process(t, "77", "passwd", true)
	h.crash(t, []byte("core"), "77", "1000", "100", "6", "1700000001", "-1", "box", "2")
	stem := "core.passwd.1000." + testBoot + ".77.1700000001000000"
	for _, name := range []string{stem + ".gz", stem + ".json"} {
		st, err := os.Stat(filepath.Join(h.storage, name))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode() != 0o640 {
			t.Errorf("%s mode %v", name, st.Mode())
		}
	}
	if len(h.grants) != 0 {
		t.Errorf("a setuid process's core was granted to %v", h.grants)
	}
}

// Who gets a grant depends on the kernel's %d and on whether /proc was
// provably the crashing process's.
func TestEndToEndGrantNeeds(t *testing.T) {
	cases := []struct {
		name      string
		dumpable  []string // %d and %F as passed
		pipeLimit string
		fdinfoPid string // "" for no fdinfo
		grant     bool
		exe       bool // /proc metadata kept
	}{
		{"plain", []string{"1"}, "16", "", true, true},
		{"root dropped to the user: %d 2", []string{"2"}, "16", "", false, true},
		{"no %d", nil, "16", "", false, true},
		{"core_pipe_limit 0, no pidfd", []string{"1"}, "0", "", false, true},
		{"pidfd names the pid", []string{"1", "9"}, "0", "40", true, true},
		{"pidfd names another pid", []string{"1", "9"}, "16", "41", false, false},
		{"pidfd of a reaped process", []string{"1", "9"}, "16", "-1", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.process(t, "40", "cat", false)
			h.pipeLimit(t, c.pipeLimit)
			if c.fdinfoPid != "" {
				h.pidfd(t, "9", c.fdinfoPid)
			}
			h.crash(t, []byte("core"), append([]string{"40", "1000", "100", "11", "1700000010", "-1", "box"}, c.dumpable...)...)
			if got := len(h.grants) > 0; got != c.grant {
				t.Errorf("granted %v, want %v", h.grants, c.grant)
			}
			stem := "core.cat.1000." + testBoot + ".40.1700000010000000"
			if !c.exe {
				stem = "core.unknown.1000." + testBoot + ".40.1700000010000000"
			}
			if rec := h.record(t, stem); (rec.Exe != "") != c.exe {
				t.Errorf("exe %q, want kept=%v", rec.Exe, c.exe)
			}
		})
	}
}

// Paths are stored losslessly: JSON would turn a byte that is not
// UTF-8 into U+FFFD, naming another file.
func TestEndToEndPathsLossless(t *testing.T) {
	h := newHarness(t)
	h.process(t, "8", "cat", false)
	odd := "/home/u\xff\\x41"
	cwd := filepath.Join(h.proc, "8", "cwd")
	os.Remove(cwd)
	os.Symlink(odd, cwd)
	h.crash(t, []byte("core"), "8", "1000", "100", "11", "1700000011", "-1", "box", "1")
	rec := h.record(t, "core.cat.1000."+testBoot+".8.1700000011000000")
	if rec.Cwd != `/home/u\xff\\x41` || coredump.Unescape(rec.Cwd) != odd {
		t.Fatalf("cwd stored as %q", rec.Cwd)
	}
}

func TestEndToEndNotStored(t *testing.T) {
	h := newHarness(t)
	h.process(t, "9", "sleep", false)

	// RLIMIT_CORE=0: recorded, not stored.
	line := h.crash(t, []byte("core"), "9", "1000", "100", "3", "1700000002", "0", "box")
	if !strings.Contains(line, "terminated abnormally with signal 3/QUIT; core not stored: RLIMIT_CORE is 0.") {
		t.Fatalf("log line %q", line)
	}
	rec := h.record(t, "core.sleep.1000."+testBoot+".9.1700000002000000")
	if rec.Filename != "" || rec.NotStored != "RLIMIT_CORE is 0" {
		t.Fatalf("record %+v", rec)
	}

	// Storage=none.
	os.WriteFile(h.conf, []byte("[Coredump]\nStorage=none\n"), 0o644)
	h.crash(t, []byte("core"), "9", "1000", "100", "3", "1700000003", "-1", "box")
	if rec := h.record(t, "core.sleep.1000."+testBoot+".9.1700000003000000"); rec.NotStored != "Storage=none" {
		t.Fatalf("record %+v", rec)
	}

	// Over ExternalSizeMax: read, discarded.
	os.WriteFile(h.conf, []byte("[Coredump]\nExternalSizeMax=1K\n"), 0o644)
	h.crash(t, bytes.Repeat([]byte("x"), 4096), "9", "1000", "100", "3", "1700000004", "-1", "box")
	if rec := h.record(t, "core.sleep.1000."+testBoot+".9.1700000004000000"); rec.Filename != "" ||
		!strings.Contains(rec.NotStored, "ExternalSizeMax") {
		t.Fatalf("record %+v", rec)
	}

	// Truncated at RLIMIT_CORE, kept.
	os.Remove(h.conf)
	h.crash(t, bytes.Repeat([]byte("x"), 10000), "9", "1000", "100", "3", "1700000005", "8192", "box")
	if rec := h.record(t, "core.sleep.1000."+testBoot+".9.1700000005000000"); rec.Filename == "" || !rec.Truncated {
		t.Fatalf("record %+v", rec)
	}

	for _, n := range dirNames(h.storage) {
		if strings.HasPrefix(n, tempPrefix) {
			t.Errorf("temp file %s left behind", n)
		}
	}
}

func TestEndToEndVanishedProcess(t *testing.T) {
	h := newHarness(t)
	// No /proc entry: the record still names what the kernel said.
	h.crash(t, []byte("core"), "31337", "1000", "100", "11", "1700000006", "-1", "box")
	rec := h.record(t, "core.unknown.1000."+testBoot+".31337.1700000006000000")
	if rec.PID != 31337 || rec.Exe != "" || rec.Filename == "" {
		t.Fatalf("record %+v", rec)
	}
}

func TestEndToEndUnsafeStorage(t *testing.T) {
	h := newHarness(t)
	h.process(t, "5", "cat", false)
	victim := filepath.Join(t.TempDir(), "victim")
	os.Mkdir(victim, 0o755)
	os.MkdirAll(filepath.Dir(h.storage), 0o755)
	os.Symlink(victim, h.storage)

	line := h.crash(t, []byte("core"), "5", "1000", "100", "11", "1700000007", "-1", "box")
	if !strings.Contains(line, "core not stored") {
		t.Fatalf("log line %q", line)
	}
	if n := dirNames(victim); len(n) != 0 {
		t.Fatalf("wrote through the symlink: %v", n)
	}
}

func dirNames(dir string) []string {
	ents, _ := os.ReadDir(dir)
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// A core that would leave less than KeepFree= free is not written, and
// nobody's cores are removed for it.
func TestEndToEndNoSpace(t *testing.T) {
	h := newHarness(t)
	h.process(t, "6", "cat", false)
	os.WriteFile(h.conf, []byte("[Coredump]\nKeepFree=1M\nMaxUse=0\n"), 0o644)
	fixedFS(t, 1<<40, 1<<20+1000)
	core := make([]byte, 64<<10)
	rand.Read(core) // incompressible
	h.crash(t, core, "6", "1000", "100", "11", "1700000012", "-1", "box", "1")
	rec := h.record(t, "core.cat.1000."+testBoot+".6.1700000012000000")
	if rec.Filename != "" || !strings.Contains(rec.NotStored, "not enough space") {
		t.Fatalf("record %+v", rec)
	}
	if n := dirNames(h.storage); len(n) != 1 {
		t.Fatalf("storage holds %v", n)
	}
}

// smallFS makes the storage directory a file system of its own with room
// for capacity bytes of files, as the tests see it.
func smallFS(t *testing.T, dir string, capacity uint64) {
	t.Helper()
	old := fsStat
	fsStat = func(int) (uint64, uint64, error) {
		var used uint64
		ents, err := os.ReadDir(dir)
		if err != nil {
			return 0, 0, err
		}
		for _, e := range ents {
			var st unix.Stat_t
			if unix.Lstat(filepath.Join(dir, e.Name()), &st) == nil {
				used += uint64(st.Blocks) * 512
			}
		}
		return capacity, capacity - min(used, capacity), nil
	}
	t.Cleanup(func() { fsStat = old })
}

// Old cores that fill the disk up to KeepFree=, or past it, make room for
// a new one: it is stored and the oldest go.
func TestEndToEndOldCoresMakeRoom(t *testing.T) {
	const mb = 1 << 20
	old := []string{"core.a.1000.b.1.1.gz", "core.a.1000.b.2.2.gz", "core.a.1000.b.3.3.gz", "core.a.1000.b.4.4.gz"}
	for _, tc := range []struct {
		name string
		free uint64 // with the old cores, 2M each, there
		left []string
	}{
		{"at KeepFree", 8 * mb, old[1:]},
		{"a little above", 8*mb + mb/4, old[1:]},
		{"far below", 3*mb + mb/4, old[3:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.process(t, "6", "cat", false)
			os.WriteFile(h.conf, []byte("[Coredump]\nKeepFree=8M\nMaxUse=0\n"), 0o644)
			os.MkdirAll(h.storage, 0o755)
			for i, name := range old {
				put(t, h.storage, name, 2*mb, time.Duration(5-i)*time.Hour)
			}
			smallFS(t, h.storage, uint64(len(old))*2*mb+tc.free)

			core := make([]byte, mb)
			rand.Read(core) // incompressible
			h.crash(t, core, "6", "1000", "100", "11", "1700000012", "-1", "box", "1")
			stem := "core.cat.1000." + testBoot + ".6.1700000012000000"
			if rec := h.record(t, stem); rec.Filename == "" {
				t.Fatalf("the core was not stored: %s", rec.NotStored)
			}
			want := append(slices.Clone(tc.left), stem+".gz", stem+".json")
			if got := dirNames(h.storage); !slices.Equal(got, want) {
				t.Errorf("storage holds %v, want %v", got, want)
			}
		})
	}
}

// Half of KeepFree= stays free while a core is written, and one that old
// cores cannot make room for costs none of them.
func TestWriteBudget(t *testing.T) {
	for _, tc := range []struct{ free, stored, keep, want uint64 }{
		{100, 0, 40, 60},  // no old cores: down to KeepFree=
		{100, 30, 40, 80}, // half of KeepFree= is the floor
		{40, 10, 40, 10},  // at KeepFree=: what the old cores take
		{30, 5, 40, 0},    // removing them all would not do
		{10, 100, 40, 0},  // below the floor already
		{100, 30, 0, 100}, // KeepFree=0: all there is
	} {
		if got := writeBudget(tc.free, tc.stored, tc.keep); got != tc.want {
			t.Errorf("writeBudget(%d, %d, %d) = %d, want %d", tc.free, tc.stored, tc.keep, got, tc.want)
		}
	}
}
