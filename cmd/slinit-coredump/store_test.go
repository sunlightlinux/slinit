package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestEscapeComm(t *testing.T) {
	for in, want := range map[string]string{
		"cat":                   "cat",
		"":                      "unknown",
		"../../etc":             `\x2e\x2e\x2f\x2e\x2e\x2fetc`,
		".hidden":               `\x2ehidden`,
		"a b\\c":                `a\x20b\x5cc`,
		"tab\there":             `tab\x09here`,
		"\xffbin":               `\xffbin`,
		"averyveryverylongname": "averyveryverylo",
	} {
		got := escapeComm(in)
		if got != want {
			t.Errorf("escapeComm(%q) = %q, want %q", in, got, want)
		}
		if strings.ContainsAny(got, "/. \n") || strings.HasPrefix(got, ".") {
			t.Errorf("escapeComm(%q) = %q is not file-name safe", in, got)
		}
	}
	if got := coreName("a.b", 1000, "abc", 42, 7); got != `core.a\x2eb.1000.abc.42.7` {
		t.Errorf("coreName = %q", got)
	}
}

func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWriteCoreLimits(t *testing.T) {
	core := bytes.Repeat([]byte("0123456789"), 100) // 1000 bytes
	cases := []struct {
		name               string
		limit, externalMax uint64
		size               uint64
		truncated, tooBig  bool
	}{
		{"fits", 1 << 20, 1 << 20, 1000, false, false},
		{"exactly the limit", 1000, 1 << 20, 1000, false, false},
		{"rlimit cuts it", 600, 1 << 20, 600, true, false},
		{"over ExternalSizeMax", 1 << 20, 999, 1000, false, true},
		{"exactly ExternalSizeMax", 1 << 20, 1000, 1000, false, false},
		{"unlimited", 1<<64 - 1, 1<<64 - 1, 1000, false, false},
	}
	for _, c := range cases {
		var out bytes.Buffer
		res, err := writeCore(&out, bytes.NewReader(core), c.limit, c.externalMax)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if res.Truncated != c.truncated || res.TooLarge != c.tooBig {
			t.Errorf("%s: got %+v", c.name, res)
		}
		if c.tooBig {
			continue
		}
		if res.Size != c.size {
			t.Errorf("%s: size %d, want %d", c.name, res.Size, c.size)
		}
		if got := gunzip(t, out.Bytes()); !bytes.Equal(got, core[:c.size]) {
			t.Errorf("%s: stored %d bytes, want the first %d", c.name, len(got), c.size)
		}
	}
}

func TestUserReadACL(t *testing.T) {
	b := userReadACL(1234)
	if len(b) != 4+5*8 || binary.LittleEndian.Uint32(b) != 2 {
		t.Fatalf("header/length wrong: % x", b)
	}
	// ACL_USER entry: tag 2, read, the uid.
	e := b[4+8:]
	if binary.LittleEndian.Uint16(e) != 2 || binary.LittleEndian.Uint16(e[2:]) != 4 ||
		binary.LittleEndian.Uint32(e[4:]) != 1234 {
		t.Fatalf("user entry wrong: % x", e[:8])
	}
	// Others get nothing.
	if o := b[4+4*8:]; binary.LittleEndian.Uint16(o) != 0x20 || binary.LittleEndian.Uint16(o[2:]) != 0 {
		t.Fatalf("other entry wrong: % x", o)
	}
}

// fakeStorage makes a storage directory and returns it with an open fd.
func fakeStorage(t *testing.T) (string, int) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "coredump")
	fd, err := openStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	return dir, fd
}

func put(t *testing.T, dir, name string, size int, age time.Duration) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, bytes.Repeat([]byte{1}, size), 0o640); err != nil {
		t.Fatal(err)
	}
	mt := time.Now().Add(-age)
	if err := os.Chtimes(p, mt, mt); err != nil {
		t.Fatal(err)
	}
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func fixedFS(t *testing.T, size, free uint64) {
	old := fsStat
	fsStat = func(int) (uint64, uint64, error) { return size, free, nil }
	t.Cleanup(func() { fsStat = old })
}

func TestVacuumHeaviestUserOldestFirst(t *testing.T) {
	dir, fd := fakeStorage(t)
	fixedFS(t, 1<<40, 1<<40)
	const kb = 8192
	// uid 1000 holds 3 cores, uid 2000 one older core.
	put(t, dir, "core.a.2000.b.1.1.gz", kb, 5*time.Hour)
	put(t, dir, "core.a.1000.b.2.2.gz", kb, 4*time.Hour)
	put(t, dir, "core.a.1000.b.3.3.gz", kb, 3*time.Hour)
	put(t, dir, "core.a.1000.b.4.4.gz", kb, 2*time.Hour)
	put(t, dir, "core.a.1000.b.5.5.gz", kb, 0) // the one just written
	put(t, dir, "core.a.1000.b.2.2.json", 10, 4*time.Hour)
	put(t, dir, "unrelated", kb, 9*time.Hour)

	cfg := defaultConfig()
	cfg.MaxUse, cfg.KeepFree = 3*kb, 0
	if _, err := vacuum(fd, "core.a.1000.b.5.5.gz", cfg); err != nil {
		t.Fatal(err)
	}
	// Five cores, room for three: uid 1000's two oldest go, uid 2000's
	// older core stays, the new one stays, the record stays.
	want := []string{"core.a.1000.b.2.2.json", "core.a.1000.b.4.4.gz", "core.a.1000.b.5.5.gz",
		"core.a.2000.b.1.1.gz", "unrelated"}
	if got := listDir(t, dir); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("left %q\nwant %q", got, want)
	}
}

func TestVacuumKeepFree(t *testing.T) {
	dir, fd := fakeStorage(t)
	const kb = 8192
	fixedFS(t, 1<<40, kb)
	put(t, dir, "core.a.1.b.1.1.gz", kb, 3*time.Hour)
	put(t, dir, "core.a.2.b.2.2.gz", kb, 2*time.Hour)
	put(t, dir, "core.a.3.b.3.3.gz", kb, time.Hour)
	cfg := defaultConfig()
	cfg.MaxUse, cfg.KeepFree = 0, 3*kb
	if _, err := vacuum(fd, "", cfg); err != nil {
		t.Fatal(err)
	}
	// Free goes 8K -> 16K -> 24K, which is KeepFree: the two oldest go.
	if got := listDir(t, dir); fmt.Sprint(got) != "[core.a.3.b.3.3.gz]" {
		t.Fatalf("left %q", got)
	}
}

func TestVacuumDefaultsAndLimitsOff(t *testing.T) {
	dir, fd := fakeStorage(t)
	const kb = 8192
	// 100 MiB file system: MaxUse defaults to 10 MiB, KeepFree to 15 MiB.
	fixedFS(t, 100<<20, 50<<20)
	for i := 0; i < 3; i++ {
		put(t, dir, fmt.Sprintf("core.a.1.b.%d.%d.gz", i, i), kb, time.Duration(3-i)*time.Hour)
	}
	if _, err := vacuum(fd, "", defaultConfig()); err != nil {
		t.Fatal(err)
	}
	if n := len(listDir(t, dir)); n != 3 {
		t.Fatalf("within defaults, %d left", n)
	}
	// Free space below the default KeepFree: everything goes.
	fixedFS(t, 100<<20, 1<<20)
	if _, err := vacuum(fd, "", defaultConfig()); err != nil {
		t.Fatal(err)
	}
	if n := len(listDir(t, dir)); n != 0 {
		t.Fatalf("under KeepFree, %d left", n)
	}
	// 0 turns a limit off.
	put(t, dir, "core.a.1.b.9.9.gz", kb, 0)
	cfg := defaultConfig()
	cfg.MaxUse, cfg.KeepFree = 0, 0
	if _, err := vacuum(fd, "", cfg); err != nil {
		t.Fatal(err)
	}
	if n := len(listDir(t, dir)); n != 1 {
		t.Fatalf("limits off, %d left", n)
	}
}

func TestVacuumTempsAndRecordCap(t *testing.T) {
	dir, fd := fakeStorage(t)
	fixedFS(t, 1<<40, 1<<40)
	put(t, dir, tempPrefix+"old", 10, 2*time.Hour)
	put(t, dir, tempPrefix+"inflight", 10, time.Minute)
	for i := 0; i < maxRecords+5; i++ {
		put(t, dir, fmt.Sprintf("core.a.1.b.%d.%d.json", i, i), 10, time.Duration(maxRecords+10-i)*time.Minute)
	}
	if err := os.Symlink("/etc/shadow", filepath.Join(dir, "core.a.1.b.x.x.gz")); err != nil {
		t.Fatal(err)
	}
	if _, err := vacuum(fd, "", defaultConfig()); err != nil {
		t.Fatal(err)
	}
	got := listDir(t, dir)
	has := func(n string) bool {
		i := sort.SearchStrings(got, n)
		return i < len(got) && got[i] == n
	}
	if has(tempPrefix+"old") || !has(tempPrefix+"inflight") {
		t.Errorf("temps: %v", got[len(got)-2:])
	}
	if has("core.a.1.b.0.0.json") || has("core.a.1.b.5.5.json") || !has("core.a.1.b.6.6.json") {
		t.Error("the oldest records should go first")
	}
	// maxRecords-1 records plus a link and a temp: room for the new record.
	if len(got) != maxRecords-1+2 {
		t.Errorf("%d entries left", len(got))
	}
	if !has("core.a.1.b.x.x.gz") {
		t.Error("vacuum should leave a non-regular entry alone, not follow or count it")
	}
}

func TestOpenStorageRefusesUnsafe(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	os.Mkdir(real, 0o755)
	link := filepath.Join(base, "link")
	os.Symlink(real, link)
	if fd, err := openStorage(link); err == nil {
		unix.Close(fd)
		t.Error("a symlinked storage directory was opened")
	}
	open := filepath.Join(base, "open")
	os.Mkdir(open, 0o777)
	os.Chmod(open, 0o777)
	if fd, err := openStorage(open); err == nil {
		unix.Close(fd)
		t.Error("a world-writable storage directory was opened")
	}
	made := filepath.Join(base, "a", "b")
	fd, err := openStorage(made)
	if err != nil {
		t.Fatal(err)
	}
	unix.Close(fd)
	if st, _ := os.Stat(made); st.Mode().Perm() != 0o755 {
		t.Errorf("created with mode %v", st.Mode().Perm())
	}
}

// A new core larger than the rest of the budget used to make vacuum
// delete every other user's cores, root's included: it counted toward
// the sum but could not itself be removed.
func TestVacuumNewCoreDoesNotEvictOthers(t *testing.T) {
	dir, fd := fakeStorage(t)
	fixedFS(t, 1<<40, 1<<40)
	const kb = 8192
	put(t, dir, "core.sshd.0.b.1.1.gz", kb, 3*time.Hour)
	put(t, dir, "core.cron.0.b.2.2.gz", kb, 2*time.Hour)
	put(t, dir, "core.big.1000.b.3.3.gz", 4*kb, 0)
	cfg := defaultConfig()
	cfg.MaxUse, cfg.KeepFree = 5*kb, 0
	removed, err := vacuum(fd, "core.big.1000.b.3.3.gz", cfg)
	if err != nil {
		t.Fatal(err)
	}
	// uid 1000's 32K is the heaviest, and the new core is all it has.
	if !removed {
		t.Error("the new core should have gone")
	}
	if got := listDir(t, dir); fmt.Sprint(got) != "[core.cron.0.b.2.2.gz core.sshd.0.b.1.1.gz]" {
		t.Fatalf("left %q", got)
	}
}

func TestVacuumNewCoreAloneOverBudget(t *testing.T) {
	dir, fd := fakeStorage(t)
	const kb = 8192
	put(t, dir, "core.a.0.b.1.1.gz", 4*kb, time.Hour) // root is the heaviest
	put(t, dir, "core.b.1000.b.2.2.gz", 2*kb, 0)
	cfg := defaultConfig()

	// Larger than MaxUse by itself.
	fixedFS(t, 1<<40, 1<<40)
	cfg.MaxUse, cfg.KeepFree = kb, 0
	removed, err := vacuum(fd, "core.b.1000.b.2.2.gz", cfg)
	if err != nil || !removed {
		t.Fatalf("removed %v, %v", removed, err)
	}
	// MaxUse still exceeded by root's own core: that is root's to lose.
	if n := listDir(t, dir); len(n) != 0 {
		t.Fatalf("left %q", n)
	}

	// More than removing everything else would free for KeepFree.
	put(t, dir, "core.a.0.b.1.1.gz", kb, time.Hour)
	put(t, dir, "core.b.1000.b.2.2.gz", 2*kb, 0)
	fixedFS(t, 1<<40, kb)
	cfg.MaxUse, cfg.KeepFree = 0, 3*kb
	removed, err = vacuum(fd, "core.b.1000.b.2.2.gz", cfg)
	if err != nil || !removed {
		t.Fatalf("removed %v, %v", removed, err)
	}
	if got := listDir(t, dir); fmt.Sprint(got) != "[core.a.0.b.1.1.gz]" {
		t.Fatalf("left %q", got)
	}
}

func TestVacuumCountsInflightTemps(t *testing.T) {
	dir, fd := fakeStorage(t)
	fixedFS(t, 1<<40, 1<<40)
	const kb = 8192
	put(t, dir, tempPrefix+"other", 2*kb, time.Minute)
	put(t, dir, "core.a.1.b.1.1.gz", kb, time.Hour)
	cfg := defaultConfig()
	cfg.MaxUse, cfg.KeepFree = 2*kb, 0
	if _, err := vacuum(fd, "", cfg); err != nil {
		t.Fatal(err)
	}
	if got := listDir(t, dir); fmt.Sprint(got) != "["+tempPrefix+"other]" {
		t.Fatalf("left %q", got)
	}
}

// A crash loop of one user used to push everyone's records out, oldest
// first.
func TestVacuumRecordsHeaviestUserFirst(t *testing.T) {
	dir, fd := fakeStorage(t)
	fixedFS(t, 1<<40, 1<<40)
	put(t, dir, "core.sshd.0.b.1.1.json", 10, 48*time.Hour)
	for i := 0; i < maxRecords+5; i++ {
		put(t, dir, fmt.Sprintf("core.loop.1000.b.%d.%d.json", i+10, i+10), 10, time.Duration(maxRecords+10-i)*time.Minute)
	}
	if _, err := vacuum(fd, "", defaultConfig()); err != nil {
		t.Fatal(err)
	}
	got := listDir(t, dir)
	if len(got) != maxRecords-1 {
		t.Fatalf("%d records left", len(got))
	}
	i := sort.SearchStrings(got, "core.sshd.0.b.1.1.json")
	if i >= len(got) || got[i] != "core.sshd.0.b.1.1.json" {
		t.Fatal("root's record was removed for another user's crash loop")
	}
}

func TestSpaceWriter(t *testing.T) {
	var buf bytes.Buffer
	budgets := []uint64{100, 5}
	calls := 0
	w, err := newSpaceWriter(&buf, func() (uint64, error) {
		b := budgets[min(calls, len(budgets)-1)]
		calls++
		return b, nil
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(make([]byte, 90)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(make([]byte, 11)); err != errNoSpace {
		t.Fatalf("past the budget: %v", err)
	}
	// After spaceRecheck bytes the budget is read again.
	w, _ = newSpaceWriter(io.Discard, func() (uint64, error) { calls++; return spaceRecheck * 4, nil }, spaceRecheck+10)
	calls = 0
	w.Write(make([]byte, spaceRecheck))
	if _, err := w.Write(make([]byte, 5)); err != nil || calls != 1 {
		t.Fatalf("recheck: %v, %d calls", err, calls)
	}
	if _, err := w.Write(make([]byte, 6)); err != errNoSpace {
		t.Fatalf("past maxTotal: %v", err)
	}
}

// Other helpers' unfinished files alone over MaxUse: deleting stored
// cores cannot fix it, so none is deleted; and a small new core is not
// blamed for a large one being written beside it.
func TestVacuumPendingAloneOverBudget(t *testing.T) {
	dir, fd := fakeStorage(t)
	fixedFS(t, 1<<40, 1<<40)
	const kb = 8192
	put(t, dir, tempPrefix+"big", 4*kb, time.Minute)
	put(t, dir, "core.a.0.b.1.1.gz", kb, time.Hour)
	put(t, dir, "core.b.1000.b.2.2.gz", kb, time.Second)
	cfg := defaultConfig()
	cfg.MaxUse, cfg.KeepFree = 2*kb, 0
	removed, err := vacuum(fd, "core.b.1000.b.2.2.gz", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if removed {
		t.Error("the small new core was removed for another helper's large one")
	}
	if got := listDir(t, dir); len(got) != 3 {
		t.Errorf("left %q, want everything kept", got)
	}
}
