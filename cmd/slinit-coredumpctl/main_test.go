package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/coredump"
	"golang.org/x/sys/unix"
)

// base is a fixed crash time; records are base + n minutes.
var base = time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)

type fixture struct {
	dir string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{dir: t.TempDir()}
	oldDir, oldNow, oldTTY := storageDir, now, stdoutTTY
	storageDir = f.dir
	now = func() time.Time { return base.Add(time.Hour) }
	stdoutTTY = func() bool { return false }
	t.Cleanup(func() { storageDir, now, stdoutTTY = oldDir, oldNow, oldTTY })
	return f
}

// add writes a record, and a gzip core holding core unless core is nil.
func (f *fixture) add(t *testing.T, minute, pid int, comm, exe string, core []byte) *coredump.Record {
	t.Helper()
	ts := uint64(base.Add(time.Duration(minute) * time.Minute).UnixMicro())
	stem := fmt.Sprintf("core.%s.1000.b.%d.%d", comm, pid, ts)
	r := &coredump.Record{MessageID: coredump.MessageID, PID: pid, UID: 1000, GID: 100, Signal: 11,
		SignalName: "SIGSEGV", Timestamp: ts, Comm: comm, Exe: exe, RLimit: 1<<64 - 1,
		Message: "Process dumped core."}
	if core != nil {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		zw.Write(core)
		zw.Close()
		r.Filename = "/var/lib/systemd/coredump/" + stem + ".gz"
		if err := os.WriteFile(filepath.Join(f.dir, stem+".gz"), buf.Bytes(), 0o640); err != nil {
			t.Fatal(err)
		}
	} else {
		r.NotStored = "RLIMIT_CORE is 0"
	}
	b, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(f.dir, stem+".json"), b, 0o640); err != nil {
		t.Fatal(err)
	}
	return r
}

func runCtl(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestParseArgsInterspersed(t *testing.T) {
	newFixture(t)
	o, pos, err := parseArgs([]string{"dump", "firefox", "-o", "core.out", "-1"})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(pos) != "[dump firefox]" || o.output != "core.out" || !o.one {
		t.Fatalf("got %+v %q", o, pos)
	}
	o, pos, err = parseArgs([]string{"--reverse", "--no-legend", "--since", "-1h", "list"})
	if err != nil {
		t.Fatal(err)
	}
	if !o.reverse || !o.noLegend || !o.since.Equal(base) || fmt.Sprint(pos) != "[list]" {
		t.Fatalf("got %+v %q", o, pos)
	}
	if _, _, err := parseArgs([]string{"--bogus"}); err == nil {
		t.Fatal("unknown option accepted")
	}
}

func TestParseSince(t *testing.T) {
	n := base.Add(90 * time.Minute)
	for in, want := range map[string]time.Time{
		"now":                 n,
		"today":               time.Date(2026, 11, 29, 0, 0, 0, 0, time.Local),
		"yesterday":           time.Date(2026, 11, 28, 0, 0, 0, 0, time.Local),
		"-30min":              base.Add(time.Hour),
		"2026-11-29 10:15":    base.Add(15 * time.Minute),
		"2026-11-29 10:15:30": base.Add(15*time.Minute + 30*time.Second),
		"2026-11-01":          time.Date(2026, 11, 1, 0, 0, 0, 0, time.Local),
	} {
		got, err := parseSince(in, n)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := parseSince("last tuesday", n); err == nil {
		t.Error("garbage accepted")
	}
	// The forms journalctl takes (pkg/sdtime): they were refused.
	for in, want := range map[string]time.Time{
		"1 hour ago":       n.Add(-time.Hour),
		"-1h30min":         n.Add(-90 * time.Minute),
		"@1700000000":      time.Unix(1700000000, 0),
		"10:15":            base.Add(15 * time.Minute),
		"2026-11-29T10:15": base.Add(15 * time.Minute),
	} {
		got, err := parseSince(in, n)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"Mon 2026-11-29", "-1H", "2300-01-01"} {
		if _, err := parseSince(in, n); err == nil {
			t.Errorf("parseSince(%q) accepted", in)
		}
	}
}

func TestFilterAndMatch(t *testing.T) {
	recs := []*coredump.Record{
		{PID: 10, Comm: "cat", Exe: "/usr/bin/cat", Timestamp: uint64(base.UnixMicro())},
		{PID: 20, Comm: "vim", Exe: "/usr/bin/vim", Timestamp: uint64(base.Add(time.Minute).UnixMicro())},
		{PID: 30, Comm: "cat", Exe: "/opt/cat", Timestamp: uint64(base.Add(2 * time.Minute).UnixMicro())},
	}
	pids := func(rs []*coredump.Record) string {
		var s []string
		for _, r := range rs {
			s = append(s, fmt.Sprint(r.PID))
		}
		return strings.Join(s, ",")
	}
	for _, c := range []struct {
		matches []string
		since   time.Time
		want    string
	}{
		{nil, time.Time{}, "10,20,30"},
		{[]string{"cat"}, time.Time{}, "10,30"},
		{[]string{"/usr/bin/cat"}, time.Time{}, "10"},
		{[]string{"20"}, time.Time{}, "20"},
		{[]string{"20", "/opt/cat"}, time.Time{}, "20,30"},
		{[]string{"usr/bin/cat"}, time.Time{}, ""}, // a path matches whole
		{[]string{"cat"}, base.Add(time.Minute), "30"},
		{nil, base.Add(time.Minute), "20,30"},
	} {
		if got := pids(filter(recs, c.matches, c.since, time.Time{})); got != c.want {
			t.Errorf("filter(%q, %v) = %s, want %s", c.matches, c.since, got, c.want)
		}
	}
}

func TestListStatesAndOrder(t *testing.T) {
	f := newFixture(t)
	f.add(t, 2, 300, "vim", "/usr/bin/vim", []byte("core"))
	f.add(t, 0, 100, "cat", "/usr/bin/cat", nil)
	gone := f.add(t, 1, 200, "sed", "/usr/bin/sed", []byte("core"))
	os.Remove(filepath.Join(f.dir, filepath.Base(gone.Filename)))

	code, out, _ := runCtl()
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "TIME") {
		t.Fatalf("output:\n%s", out)
	}
	// TIME is four fields (day, date, time, zone), then PID UID GID SIG
	// COREFILE EXE.
	for i, want := range []string{"100 1000 100 SEGV none /usr/bin/cat",
		"200 1000 100 SEGV missing /usr/bin/sed", "300 1000 100 SEGV present /usr/bin/vim"} {
		if got := strings.Join(strings.Fields(lines[i+1])[4:], " "); got != want {
			t.Errorf("line %d: %q, want %q", i+1, got, want)
		}
	}

	_, out, _ = runCtl("list", "-r", "--no-legend")
	lines = strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "/usr/bin/vim") || !strings.Contains(lines[2], "/usr/bin/cat") {
		t.Fatalf("reversed, no legend:\n%s", out)
	}

	_, out, _ = runCtl("-1", "--no-legend")
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, "/usr/bin/vim") {
		t.Fatalf("-1:\n%s", out)
	}

	_, out, _ = runCtl("list", "cat", "sed", "--no-legend")
	if strings.Count(out, "\n") != 2 || strings.Contains(out, "vim") {
		t.Fatalf("match:\n%s", out)
	}

	code, _, errs := runCtl("list", "nosuch")
	if code != 1 || !strings.Contains(errs, "No match found.") {
		t.Fatalf("no match: %d %q", code, errs)
	}
}

func TestEmptyStore(t *testing.T) {
	f := newFixture(t)
	storageDir = filepath.Join(f.dir, "absent")
	code, _, errs := runCtl()
	if code != 1 || !strings.Contains(errs, "No coredumps found.") {
		t.Fatalf("%d %q", code, errs)
	}
}

func TestInfo(t *testing.T) {
	f := newFixture(t)
	f.add(t, 0, 100, "cat", "/usr/bin/cat", nil)
	_, out, _ := runCtl("info", "100")
	for _, want := range []string{"PID: 100 (cat)", "Signal: 11 (SEGV)", "Executable: /usr/bin/cat",
		"Storage: none (RLIMIT_CORE is 0)", "RLIMIT_CORE: infinity", "(1h0m0s ago)"} {
		if !strings.Contains(out, want) {
			t.Errorf("info lacks %q:\n%s", want, out)
		}
	}
}

func TestDump(t *testing.T) {
	f := newFixture(t)
	f.add(t, 0, 100, "cat", "/usr/bin/cat", []byte("old core"))
	f.add(t, 1, 101, "cat", "/usr/bin/cat", []byte("new core"))
	f.add(t, 2, 102, "vim", "/usr/bin/vim", nil)

	// The most recent match, to stdout.
	code, out, errs := runCtl("dump", "cat")
	if code != 0 || out != "new core" {
		t.Fatalf("dump: %d %q %q", code, out, errs)
	}
	// To a file, the option after the match.
	dst := filepath.Join(t.TempDir(), "core")
	if code, _, errs := runCtl("dump", "100", "-o", dst); code != 0 {
		t.Fatalf("dump -o: %d %q", code, errs)
	}
	if b, _ := os.ReadFile(dst); string(b) != "old core" {
		t.Fatalf("file holds %q", b)
	}
	// No stored core.
	if code, _, errs := runCtl("dump", "vim"); code != 1 || !strings.Contains(errs, "no stored core") {
		t.Fatalf("no core: %d %q", code, errs)
	}
	// Never to a terminal.
	stdoutTTY = func() bool { return true }
	if code, out, errs := runCtl("dump", "cat"); code != 1 || out != "" || !strings.Contains(errs, "terminal") {
		t.Fatalf("tty: %d %q %q", code, out, errs)
	}
}

func TestPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	f := newFixture(t)
	r := f.add(t, 0, 100, "cat", "/usr/bin/cat", []byte("core"))
	other := f.add(t, 1, 200, "su", "/usr/bin/su", []byte("core"))
	os.Chmod(filepath.Join(f.dir, filepath.Base(r.Filename)), 0)
	os.Chmod(filepath.Join(f.dir, strings.TrimSuffix(filepath.Base(other.Filename), ".gz")+".json"), 0)

	code, out, errs := runCtl("--no-legend")
	if code != 0 || !strings.Contains(out, "inaccessible") || strings.Contains(out, "/usr/bin/su") {
		t.Fatalf("list: %d %q", code, out)
	}
	if !strings.Contains(errs, "1 crash record(s)") || !strings.Contains(errs, "permission denied") {
		t.Fatalf("no note about the unreadable record: %q", errs)
	}
	code, _, errs = runCtl("dump", "cat")
	if code != 1 || !strings.Contains(errs, "permission denied") {
		t.Fatalf("dump: %d %q", code, errs)
	}
}

// The list does not call present what dump refuses to open.
func TestListShowsWhatIsNotARegularCore(t *testing.T) {
	f := newFixture(t)
	for i, tc := range []struct {
		put  func(p string) error
		want string
	}{
		{func(p string) error { return os.Rename(p, p+".real") }, "missing"},
		{func(p string) error {
			os.Rename(p, p+".real")
			return os.Symlink(p+".real", p)
		}, "symlink"},
		{func(p string) error {
			os.Remove(p)
			return os.Symlink(p+".gone", p)
		}, "symlink"},
		{func(p string) error {
			os.Remove(p)
			return os.Mkdir(p, 0o755)
		}, "error"},
		{func(string) error { return nil }, "present"},
	} {
		pid := 100 + i
		r := f.add(t, i, pid, "cat", "/usr/bin/cat", []byte("core"))
		if err := tc.put(filepath.Join(f.dir, filepath.Base(r.Filename))); err != nil {
			t.Fatal(err)
		}
		if got := coreState(r); got != tc.want {
			t.Errorf("state %q, want %q", got, tc.want)
		}
		code, _, errs := runCtl("dump", strconv.Itoa(pid))
		if (code == 0) != (tc.want == "present") {
			t.Errorf("%s: dump exits %d: %s", tc.want, code, errs)
		}
	}
}

func TestDebugRunsDebuggerOnDecompressedCore(t *testing.T) {
	f := newFixture(t)
	f.add(t, 0, 100, "cat", "/usr/bin/cat (deleted)", []byte("the core"))
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	script := filepath.Join(dir, "gdb") // named gdb: it gets auto-load turned off
	os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s|' \"$1\" \"$2\" \"$3\" \"$4\" > "+log+"\ncat \"$5\" >> "+log+"\nexit 3\n"), 0o755)
	old := debugger
	debugger = script
	t.Cleanup(func() { debugger = old })
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	code, _, errs := runCtl("debug", "cat")
	if code != 3 {
		t.Fatalf("exit %d, want the debugger's 3 (%q)", code, errs)
	}
	b, _ := os.ReadFile(log)
	if string(b) != "-iex|set auto-load off|/usr/bin/cat|-c|the core" {
		t.Fatalf("debugger saw %q", b)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("decompressed core left behind: %v", left)
	}
}

// A record's strings come from the crashing process: printed raw they
// could drive root's terminal or forge list rows.
func TestOutputEscapesControlCharacters(t *testing.T) {
	f := newFixture(t)
	f.add(t, 0, 100, "cat", "/tmp/x\x1b]0;pwned\x07\n"+strings.Repeat(" ", 3)+"Sun 2026 1 0 0 SEGV present /bin/ok\xc2\x9b", nil)
	_, out, _ := runCtl("--no-legend")
	if strings.ContainsAny(out, "\x1b\x07") || strings.Contains(out, "\xc2\x9b") || strings.Count(out, "\n") != 1 {
		t.Fatalf("raw control characters in list output: %q", out)
	}
	if !strings.Contains(out, `/tmp/x\x1b]0;pwned\x07\x0a`) {
		t.Fatalf("escape form missing: %q", out)
	}
	_, out, _ = runCtl("info")
	if strings.ContainsAny(out, "\x1b\x07") {
		t.Fatalf("raw control characters in info output: %q", out)
	}
}

// A path that is not UTF-8 is stored escaped and matched unescaped.
func TestMatchEscapedExe(t *testing.T) {
	f := newFixture(t)
	f.add(t, 0, 100, "cat", coredump.Escape("/opt/\xff/cat"), nil)
	if code, out, errs := runCtl("--no-legend", "list", "/opt/\xff/cat"); code != 0 || !strings.Contains(out, `/opt/\xff/cat`) {
		t.Fatalf("%d %q %q", code, out, errs)
	}
}

// The decompressed core may not outgrow the recorded size: a small gzip
// stream can expand without bound.
func TestDumpCapsDecompression(t *testing.T) {
	f := newFixture(t)
	r := f.add(t, 0, 100, "cat", "/usr/bin/cat", bytes.Repeat([]byte("z"), 1<<20))
	r.Size = 1000
	b, _ := json.Marshal(r)
	os.WriteFile(filepath.Join(f.dir, strings.TrimSuffix(filepath.Base(r.Filename), ".gz")+".json"), b, 0o640)
	code, out, errs := runCtl("dump", "cat")
	if code != 1 || !strings.Contains(errs, "more than 1000 bytes") || len(out) > 1001 {
		t.Fatalf("%d, %d bytes out, %q", code, len(out), errs)
	}
}

// --debugger picks another debugger, which gets coredumpctl's call
// (ARGS EXE -c CORE) without gdb's auto-load option; -A puts arguments
// first; $SYSTEMD_DEBUGGER is the default.
func TestDebuggerOption(t *testing.T) {
	f := newFixture(t)
	f.add(t, 0, 100, "cat", "/usr/bin/cat", []byte("core"))
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	script := filepath.Join(dir, "lldb")
	os.WriteFile(script, []byte("#!/bin/sh\necho \"$@\" > "+log+"\n"), 0o755)
	t.Setenv("TMPDIR", t.TempDir())

	if code, _, errs := runCtl("--debugger", script, "-A", "-b -x", "debug", "cat"); code != 0 {
		t.Fatalf("exit %d (%q)", code, errs)
	}
	b, _ := os.ReadFile(log)
	if got := strings.TrimSpace(string(b)); !strings.HasPrefix(got, "-b -x /usr/bin/cat -c ") {
		t.Errorf("debugger saw %q", got)
	}
	os.Remove(log)
	t.Setenv("SYSTEMD_DEBUGGER", script)
	if code, _, errs := runCtl("debug"); code != 0 {
		t.Fatalf("SYSTEMD_DEBUGGER: exit %d (%q)", code, errs)
	}
	if _, err := os.Stat(log); err != nil {
		t.Error("$SYSTEMD_DEBUGGER was not used")
	}
}

// -U, -n, -F, --json and -q.
func TestListOptions(t *testing.T) {
	f := newFixture(t)
	f.add(t, 0, 100, "cat", "/usr/bin/cat", []byte("a"))
	f.add(t, 0, 200, "dog", "/usr/bin/dog", []byte("b"))
	f.add(t, 5, 300, "cat", "/usr/bin/cat", []byte("c"))

	_, out, _ := runCtl("-F", "COREDUMP_EXE")
	if out != "/usr/bin/cat\n/usr/bin/dog\n" {
		t.Errorf("-F COREDUMP_EXE: %q", out)
	}
	if code, _, _ := runCtl("info", "-F", "COREDUMP_EXE"); code == 0 {
		t.Error("-F accepted with info")
	}
	_, out, _ = runCtl("-n", "1", "--json=short")
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 1 || rows[0]["pid"] != float64(300) {
		t.Errorf("-n 1 --json=short: %q (%v)", out, err)
	}
	if code, _, errs := runCtl("-q", "list", "nomatch"); code != 1 || errs != "" {
		t.Errorf("-q with no match: %d %q", code, errs)
	}
	// -U: two records are at base, the third five minutes later.
	_, out, _ = runCtl("--no-legend", "-U", base.Format("2006-01-02 15:04:05"))
	if n := strings.Count(out, "\n"); n != 2 {
		t.Errorf("-U base: %d rows, want the 2 at base", n)
	}
	if code, _, _ := runCtl("--json=yaml"); code == 0 {
		t.Error("--json=yaml accepted")
	}
}

// FIELD=VALUE matches: values of one field are alternatives, different
// fields must all hold, and a path with an = in it is still a path.
func TestFieldMatches(t *testing.T) {
	f := newFixture(t)
	f.add(t, 1, 100, "alpha", "/usr/bin/alpha", nil)
	f.add(t, 2, 200, "beta", "/usr/bin/beta", nil)
	f.add(t, 3, 300, "gamma", "/opt/a=b/gamma", nil)
	rs, _, err := load(os.Stderr)
	if err != nil || len(rs) != 3 {
		t.Fatalf("load: %d, %v", len(rs), err)
	}
	for _, c := range []struct {
		m    []string
		want string
	}{
		{[]string{"COREDUMP_COMM=alpha"}, "100"},
		{[]string{"COREDUMP_COMM=alpha", "COREDUMP_COMM=beta"}, "100 200"},
		{[]string{"COREDUMP_COMM=alpha", "COREDUMP_PID=200"}, ""},
		{[]string{"COREDUMP_UID=1000", "COREDUMP_PID=300"}, "300"},
		{[]string{"COREDUMP_SIGNAL=11"}, "100 200 300"},
		{[]string{"COREDUMP_EXE=/usr/bin/beta"}, "200"},
		{[]string{"COREDUMP_NOPE=1"}, ""},
		{[]string{"/opt/a=b/gamma"}, "300"},
		{[]string{"alpha", "COREDUMP_UID=1000"}, "100"},
		{[]string{"alpha", "COREDUMP_UID=1001"}, ""},
	} {
		var got []string
		for _, r := range filter(rs, c.m, time.Time{}, time.Time{}) {
			got = append(got, fmt.Sprint(r.PID))
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%q: %v, want %q", c.m, got, c.want)
		}
	}
}

// --file reads the named records, and the core beside the first.
func TestFileOption(t *testing.T) {
	f := newFixture(t)
	f.add(t, 1, 100, "alpha", "/usr/bin/alpha", []byte("CORE1"))
	f.add(t, 2, 200, "beta", "/usr/bin/beta", nil)
	names, _ := filepath.Glob(filepath.Join(f.dir, "core.alpha.*.json"))
	if len(names) != 1 {
		t.Fatal(names)
	}
	storageDir = t.TempDir() // the records are not found there
	var out, errb bytes.Buffer
	if code := run([]string{"--file", names[0], "dump"}, &out, &errb); code != 0 || out.String() != "CORE1" {
		t.Fatalf("code %d out %q err %q", code, out.String(), errb.String())
	}
	out.Reset()
	if code := run([]string{"--file", names[0], "list", "--no-legend"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "alpha") || strings.Contains(out.String(), "beta") {
		t.Fatalf("list: code %d %q", code, out.String())
	}
	out.Reset()
	errb.Reset()
	if code := run([]string{"--file", filepath.Join(f.dir, "nothere.json"), "list"}, &out, &errb); code == 0 {
		t.Fatal("a missing record file succeeded")
	}
	if code := run([]string{"--file", f.dir, "list"}, &out, &errb); code == 0 {
		t.Fatal("a directory was taken for a record")
	}
}

// The core named by a record is read from the record's directory only,
// as a regular file and never through a link, whatever the record says:
// with --file that directory may belong to a user and root reads it.
func TestCoreNeverThroughLinkOrFIFO(t *testing.T) {
	f := newFixture(t)
	secret := filepath.Join(t.TempDir(), "secret")
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("SECRET"))
	zw.Close()
	os.WriteFile(secret, gz.Bytes(), 0o600) // a valid core, so only the link stops it
	good := f.add(t, 1, 100, "alpha", "/usr/bin/alpha", []byte("CORE"))
	core := filepath.Join(f.dir, filepath.Base(good.Filename))

	run1 := func() (int, string, string) {
		names, _ := filepath.Glob(filepath.Join(f.dir, "core.alpha.*.json"))
		var out, errb bytes.Buffer
		code := run([]string{"--file", names[0], "dump"}, &out, &errb)
		return code, out.String(), errb.String()
	}
	if code, out, _ := run1(); code != 0 || out != "CORE" {
		t.Fatalf("plain core: %d %q", code, out)
	}
	// A symbolic link in place of the core.
	os.Remove(core)
	os.Symlink(secret, core)
	if code, out, _ := run1(); code == 0 || strings.Contains(out, "SECRET") {
		t.Errorf("a linked core was read: %d %q", code, out)
	}
	// A FIFO in its place must not block.
	os.Remove(core)
	if err := unix.Mkfifo(core, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, msg := run1(); code == 0 || !strings.Contains(msg, "not a regular file") {
		t.Errorf("a FIFO was read as a core: %d %q", code, msg)
	}
	// A record naming the core with ../ is looked up by its base name
	// beside the record, never above it.
	os.Remove(core)
	os.WriteFile(filepath.Join(filepath.Dir(f.dir), filepath.Base(good.Filename)), []byte("ABOVE"), 0o600)
	names, _ := filepath.Glob(filepath.Join(f.dir, "core.alpha.*.json"))
	rec, _ := coredump.ReadRecord(names[0])
	rec.Filename = "../" + filepath.Base(good.Filename)
	b, _ := json.Marshal(rec)
	os.WriteFile(names[0], b, 0o640)
	if code, out, _ := run1(); code == 0 || strings.Contains(out, "ABOVE") {
		t.Errorf("a core above the record's directory was read: %d %q", code, out)
	}
	// A directory as the core: Filename ".." .
	rec.Filename = ".."
	b, _ = json.Marshal(rec)
	os.WriteFile(names[0], b, 0o640)
	if code, _, msg := run1(); code == 0 || !strings.Contains(msg, "not a regular file") {
		t.Errorf("a directory was read as a core: %d %q", code, msg)
	}
}

func TestFieldNameShape(t *testing.T) {
	for _, m := range []string{"9A=b", "a=b", "A-B=c", "=x", "/p=q"} {
		if _, _, ok := fieldMatch(m); ok {
			t.Errorf("%q taken for a field match", m)
		}
	}
	if f, v, ok := fieldMatch("COREDUMP_X9=a=b"); !ok || f != "COREDUMP_X9" || v != "a=b" {
		t.Errorf("good field: %q %q %v", f, v, ok)
	}
}

func TestFilesInTwoDirectories(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for _, d := range []string{a, b} {
		os.WriteFile(filepath.Join(d, "r.json"), []byte("{}"), 0o600)
	}
	if _, err := loadFiles([]string{filepath.Join(a, "r.json"), filepath.Join(b, "r.json")}); err == nil || !strings.Contains(err.Error(), "one directory") {
		t.Errorf("records of two directories: %v", err)
	}
}

// Numbers are matched and printed as written, whatever their size.
func TestFieldLargeNumbers(t *testing.T) {
	f := newFixture(t)
	f.add(t, 1, 1234567, "alpha", "/usr/bin/alpha", nil)
	for _, args := range [][]string{{"-F", "COREDUMP_PID"}, {"-F", "COREDUMP_PID", "list", "COREDUMP_PID=1234567"}} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 0 || out.String() != "1234567\n" {
			t.Errorf("%q: %d %q %q", args, code, out.String(), errb.String())
		}
	}
}

// A file name is printed with its control characters escaped.
func TestFileErrorIsClean(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"--file", t.TempDir() + "/a\x1b[2Jb"}, &out, &errb); code != 1 {
		t.Errorf("exit %d", code)
	}
	if msg := errb.String(); strings.Contains(msg, "\x1b") || !strings.Contains(msg, `\x1b[2J`) {
		t.Errorf("message %q", msg)
	}
}

// TestDebugHelper is the slinit-coredumpctl that TestDebugSignalled
// signals, not a test of its own.
func TestDebugHelper(t *testing.T) {
	dir := os.Getenv("COREDUMPCTL_TEST_DIR")
	if dir == "" {
		t.Skip("run by TestDebugSignalled")
	}
	storageDir = dir
	os.Exit(run([]string{"--debugger", os.Getenv("COREDUMPCTL_TEST_DEBUGGER"), "debug", "cat"}, os.Stdout, os.Stderr))
}

// Terminated, or hung up with its terminal, while the debugger runs, the
// program ends the debugger and takes the decompressed core with it.
func TestDebugSignalled(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			f := newFixture(t)
			f.add(t, 0, 100, "cat", "/usr/bin/cat", []byte("the core"))
			dir, tmp := t.TempDir(), t.TempDir()
			started := filepath.Join(dir, "started")
			script := filepath.Join(dir, "dbg")
			os.WriteFile(script, []byte("#!/bin/sh\necho > "+started+"\nread x\n"), 0o755)

			cmd := exec.Command(os.Args[0], "-test.run=^TestDebugHelper$")
			cmd.Env = append(os.Environ(), "COREDUMPCTL_TEST_DIR="+f.dir,
				"COREDUMPCTL_TEST_DEBUGGER="+script, "TMPDIR="+tmp)
			stdin, err := cmd.StdinPipe() // keeps the debugger waiting
			if err != nil {
				t.Fatal(err)
			}
			defer stdin.Close()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan struct{})
			go func() { cmd.Wait(); close(exited) }()
			deadline := time.Now().Add(time.Minute)
			for {
				if _, err := os.Stat(started); err == nil {
					break
				}
				if time.Now().After(deadline) {
					cmd.Process.Kill()
					t.Fatal("the debugger did not start")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if left, _ := os.ReadDir(tmp); len(left) != 1 {
				t.Fatalf("%d temporary files while debugging, want 1", len(left))
			}
			cmd.Process.Signal(sig)
			select {
			case <-exited:
			case <-time.After(time.Minute):
				cmd.Process.Kill()
				t.Fatalf("still running after %v", sig)
			}
			if left, _ := os.ReadDir(tmp); len(left) != 0 {
				t.Errorf("the decompressed core was left behind: %v", left)
			}
		})
	}
}

// Ctrl-C while the core is still being decompressed stops the copy.
func TestStopWriter(t *testing.T) {
	sigs := make(chan os.Signal, 1)
	var b bytes.Buffer
	w := stopWriter{&b, sigs}
	if _, err := w.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	sigs <- syscall.SIGINT
	if _, err := w.Write([]byte("b")); err == nil || !strings.Contains(err.Error(), "interrupt") {
		t.Errorf("write after a signal: %v", err)
	}
	if b.String() != "a" {
		t.Errorf("wrote %q", b.String())
	}
}

// A file system can report at close that the data did not fit; dump must
// not call that core written.
func TestDumpReportsCloseError(t *testing.T) {
	f := newFixture(t)
	f.add(t, 1, 100, "alpha", "/usr/bin/alpha", []byte("CORE1"))
	old := createOutput
	defer func() { createOutput = old }()
	createOutput = func(path string) (io.WriteCloser, error) {
		w, err := old(path)
		return closeFails{w}, err
	}
	var out, errb bytes.Buffer
	code := run([]string{"dump", "-o", filepath.Join(t.TempDir(), "core"), "100"}, &out, &errb)
	if code == 0 || !strings.Contains(errb.String(), "disk quota exceeded") {
		t.Errorf("code %d, stderr %q; want a failure that names the error of close", code, errb.String())
	}
}

type closeFails struct{ io.WriteCloser }

func (c closeFails) Close() error {
	c.WriteCloser.Close()
	return syscall.EDQUOT
}

// A stored core that is shorter than the size its record gives is
// reported, not handed over as a complete dump.
func TestDumpReportsShortCore(t *testing.T) {
	f := newFixture(t)
	r := f.add(t, 0, 100, "cat", "/usr/bin/cat", []byte("0123456789"))
	r.Size = 1000
	b, _ := json.Marshal(r)
	os.WriteFile(filepath.Join(f.dir, strings.TrimSuffix(filepath.Base(r.Filename), ".gz")+".json"), b, 0o640)
	code, _, errs := runCtl("dump", "cat")
	if code != 1 || !strings.Contains(errs, "incomplete") {
		t.Fatalf("%d %q", code, errs)
	}
	// The exact size is fine.
	r.Size = 10
	b, _ = json.Marshal(r)
	os.WriteFile(filepath.Join(f.dir, strings.TrimSuffix(filepath.Base(r.Filename), ".gz")+".json"), b, 0o640)
	if code, out, errs := runCtl("dump", "cat"); code != 0 || out != "0123456789" {
		t.Fatalf("%d %q %q", code, out, errs)
	}
}
