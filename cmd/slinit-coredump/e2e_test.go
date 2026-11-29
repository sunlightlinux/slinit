package main

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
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
	os.MkdirAll(filepath.Dir(h.exe), 0o755)
	os.WriteFile(h.exe, []byte("\x7fELF\x02\x01\x01rest-of-binary"), 0o755)

	sock := filepath.Join(base, "log")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	h.log = l
	t.Cleanup(func() { l.Close() })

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
	files := map[string]string{
		"comm":    comm + "\n",
		"cmdline": "crasher\x00--flag\x00",
		"cgroup":  "0::/system/crasher\n",
		"status":  "Name:\tcrasher\nUid:\t1000\t" + euid + "\t" + euid + "\t" + euid + "\nGid:\t100\t100\t100\t100\n",
		"auxv":    string(auxv64(6, 4096, 23, secure, 0, 0)),
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	os.Symlink(h.exe, filepath.Join(d, "exe"))
	os.Symlink("/home/user", filepath.Join(d, "cwd"))
	os.Symlink("/", filepath.Join(d, "root"))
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

	line := h.crash(t, core, "4242", "1000", "100", "11", "1700000000", "18446744073709551615", "box")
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
		Cwd: "/home/user", Root: "/", BootID: testBoot, Filename: corePath,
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

	// The user was granted read access through an ACL, where the file
	// system has them.
	switch _, err := unix.Getxattr(corePath, "system.posix_acl_access", make([]byte, 64)); {
	case err == nil, errors.Is(err, unix.EOPNOTSUPP):
	case errors.Is(err, unix.ENODATA):
		t.Error("the file system supports ACLs but none was set for the crashing user")
	default:
		t.Errorf("getxattr: %v", err)
	}
}

func TestEndToEndSetuidGetsNoACL(t *testing.T) {
	h := newHarness(t)
	h.process(t, "77", "passwd", true)
	h.crash(t, []byte("core"), "77", "1000", "100", "6", "1700000001", "-1", "box")
	stem := "core.passwd.1000." + testBoot + ".77.1700000001000000"
	for _, name := range []string{stem + ".gz", stem + ".json"} {
		p := filepath.Join(h.storage, name)
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode() != 0o640 {
			t.Errorf("%s mode %v", name, st.Mode())
		}
		if _, err := unix.Getxattr(p, "system.posix_acl_access", make([]byte, 64)); err == nil {
			t.Errorf("%s of a setuid process carries an ACL", name)
		}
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
