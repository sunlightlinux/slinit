package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"golang.org/x/sys/unix"
)

// The passes systemd-tmpfiles runs for each command line, and what each
// line does in them.
func TestPassesAndForPass(t *testing.T) {
	if got := passes(true, true, false, false); !reflect.DeepEqual(got, []pass{passRemove, passCreate}) {
		t.Fatalf("--create --remove: %v, want removal before creation", got)
	}
	if got := passes(false, false, false, false); !reflect.DeepEqual(got, []pass{passAll}) {
		t.Fatalf("bare: %v", got)
	}
	cases := []struct {
		kind       string
		p          pass
		ok         bool
		wantKind   string
		removePass bool
	}{
		{"r", passRemove, true, "r", false},
		{"R", passRemove, true, "R", true},
		{"D", passRemove, true, "D", true},
		{"d", passRemove, false, "d", false},
		{"f", passRemove, false, "f", false},
		{"z", passRemove, false, "z", false},
		{"r", passCreate, false, "r", false},
		{"R", passCreate, false, "R", false},
		{"D", passCreate, true, "d", false},
		{"d", passCreate, true, "d", false},
		{"D", passAll, true, "D", false},
		{"R", passAll, true, "R", false},
	}
	for _, c := range cases {
		e, ok := forPass(entry{kind: c.kind, path: "/x"}, c.p)
		if ok != c.ok || (ok && (e.kind != c.wantKind || e.removePass != c.removePass)) {
			t.Errorf("%s in pass %d: got kind %q removePass %v ok %v", c.kind, c.p, e.kind, e.removePass, ok)
		}
	}
}

// D in --remove's pass empties the directory and leaves the directory
// itself, its mode included; a missing one is not an error.
func TestEmptyDirKeepsTheDirectory(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "d")
	os.MkdirAll(filepath.Join(d, "sub", "deep"), 0o755)
	os.WriteFile(filepath.Join(d, "a"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(d, "sub", "deep", "b"), []byte("x"), 0o644)
	os.Chmod(d, 0o701)

	e, _ := forPass(entry{kind: "D", path: d, mode: 0o755, uid: -1, gid: -1}, passRemove)
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(d)
	if err != nil {
		t.Fatalf("the directory itself went: %v", err)
	}
	if st.Mode().Perm() != 0o701 {
		t.Errorf("mode %o: --remove re-moded the directory", st.Mode().Perm())
	}
	if left, _ := os.ReadDir(d); len(left) != 0 {
		t.Errorf("left in %s: %v", d, left)
	}

	file := filepath.Join(dir, "file")
	os.WriteFile(file, []byte("x"), 0o644)
	for _, p := range []string{file, filepath.Join(file, "below")} {
		nd, _ := forPass(entry{kind: "D", path: p}, passRemove)
		if err := apply(nd); err != nil {
			t.Errorf("D on %s (not a directory): %v, want nothing to do", p, err)
		}
	}

	gone, _ := forPass(entry{kind: "D", path: filepath.Join(dir, "missing")}, passRemove)
	if err := apply(gone); err != nil {
		t.Errorf("missing directory: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Errorf("--remove created the missing directory")
	}
}

// A symlink at a D path is refused, and a symlink inside the directory
// is removed, never what it names.
func TestEmptyDirDoesNotFollowLinks(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	os.Mkdir(victim, 0o755)
	keep := filepath.Join(victim, "keep")
	os.WriteFile(keep, []byte("x"), 0o644)

	link := filepath.Join(dir, "link")
	os.Symlink(victim, link)
	e, _ := forPass(entry{kind: "D", path: link}, passRemove)
	if err := apply(e); err == nil {
		t.Errorf("D on a symlink: no error")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("D followed the symlink at its path: %v", err)
	}

	d := filepath.Join(dir, "d")
	os.Mkdir(d, 0o755)
	os.Symlink(victim, filepath.Join(d, "in"))
	e, _ = forPass(entry{kind: "D", path: d}, passRemove)
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(d, "in")); !os.IsNotExist(err) {
		t.Errorf("the link inside was not removed")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("emptying followed a link inside the directory: %v", err)
	}
}

// Emptying a D directory leaves what another line names, literally or by
// a glob (x included), and what is below it, as systemd's dir_cleanup.
func TestEmptyDirKeepsOtherLines(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "d")
	for _, p := range []string{"state/inner", "keep-a/x", "gone/y"} {
		os.MkdirAll(filepath.Join(d, p), 0o755)
	}
	for _, f := range []string{"keep-file", "junk", ".keep-hidden"} {
		os.WriteFile(filepath.Join(d, f), []byte("x"), 0o644)
	}
	all := []entry{
		{kind: "D", path: d},
		{kind: "d", path: filepath.Join(d, "state")},
		{kind: "x", path: filepath.Join(d, "keep-*")},
	}
	e, _ := forPass(all[0], passRemove)
	e.keep = otherLines(all)
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"state/inner", "keep-a/x", "keep-file"} {
		if _, err := os.Lstat(filepath.Join(d, p)); err != nil {
			t.Errorf("%s went: %v", p, err)
		}
	}
	// junk is unnamed, gone/ too; .keep-hidden is not matched by keep-*
	// (a leading dot only literally, FNM_PERIOD).
	for _, p := range []string{"junk", "gone", ".keep-hidden"} {
		if _, err := os.Lstat(filepath.Join(d, p)); !os.IsNotExist(err) {
			t.Errorf("%s was kept", p)
		}
	}
}

func TestDuplicateLines(t *testing.T) {
	d := func(kind, path, age string) entry {
		return entry{kind: kind, path: path, age: age, mode: 0o755, uid: -1, gid: -1}
	}
	all := []entry{
		d("z", "/a", ""),      // 0: not an ownership type
		d("d", "/a/", "30d"),  // 1
		d("d", "/a", "1d"),    // 2: other Age: ignored
		d("D", "/a", "30d"),   // 3: same line but the type: kept, as systemd
		d("r", "/b", ""),      // 4: globs table
		d("D", "/b", "1d"),    // 5: items table: no conflict with r
		d("x", "/p", ""),      // 6
		d("e", "/p", "m:1d"),  // 7: Age differs from the x: ignored
		d("e", "/q", "m:30d"), // 8
		d("e", "/q", "m:1d"),  // 9: ignored
		{kind: "w", path: "/w", plus: true, arg: "a", uid: -1, gid: -1},
		{kind: "w", path: "/w", plus: true, arg: "b", uid: -1, gid: -1}, // 11: w+ lines coexist
	}
	got := duplicateLines(all)
	want := []int{-1, -1, 1, -1, -1, -1, -1, 6, -1, 8, -1, -1}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d (%s %s %s): %d, want %d", i, all[i].kind, all[i].path, all[i].age, got[i], want[i])
		}
	}
}

func TestGlobMatches(t *testing.T) {
	cases := []struct {
		pat, path string
		want      bool
	}{
		{"/run/app/keep-*", "/run/app/keep-1", true},
		{"/run/app/keep-*", "/run/app/keep-1/sub", false},
		{"/run/*/x", "/run/app/x", true},
		{"/run/*", "/run/.hidden", false},
		{"/run/.*", "/run/.hidden", true},
		{"/run/[!a]b", "/run/cb", true},
		{"/run/[!a]b", "/run/ab", false},
		{"/run/*", "/run/", false},
	}
	for _, c := range cases {
		if got := globMatches(c.pat, c.path); got != c.want {
			t.Errorf("globMatches(%q, %q) = %v", c.pat, c.path, got)
		}
	}
}

// Emptying stops at a mount point: what is mounted inside the directory
// is neither emptied nor unmounted. Needs CAP_SYS_ADMIN (run the test
// binary under unshare -rm); skipped otherwise.
func TestEmptyDirStopsAtMounts(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "d")
	src := filepath.Join(dir, "src")
	os.MkdirAll(filepath.Join(d, "m"), 0o755)
	os.Mkdir(src, 0o755)
	os.WriteFile(filepath.Join(src, "precious"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(d, "junk"), []byte("x"), 0o644)
	if err := unix.Mount(src, filepath.Join(d, "m"), "", unix.MS_BIND, ""); err != nil {
		t.Skipf("bind mount: %v (run under unshare -rm)", err)
	}
	defer unix.Unmount(filepath.Join(d, "m"), unix.MNT_DETACH)
	fd, err := unix.Open(d, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := newCleanup(nil).dir(fd, d, false, maxDepth, false, noTime, noTime); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(src, "precious")); err != nil {
		t.Errorf("emptying went into the mount: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(d, "junk")); !os.IsNotExist(err) {
		t.Errorf("junk was kept")
	}
}

// What systemd's dir_cleanup leaves: a sticky file, a live socket, a
// FIFO is not among them (removed), a file another process has flocked,
// a directory past the maximum depth. R removes the rest and keeps the
// directory when something stayed in it.
func TestCleanupKeepsWhatSystemdKeeps(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "d")
	os.Mkdir(d, 0o755)
	sticky := filepath.Join(d, "sticky")
	os.WriteFile(sticky, []byte("x"), 0o644)
	os.Chmod(sticky, 0o644|os.ModeSticky)
	locked := filepath.Join(d, "locked")
	os.WriteFile(locked, []byte("x"), 0o644)
	lf, _ := os.Open(locked)
	defer lf.Close()
	// flock locks are per open file description: this one is not the
	// cleanup's, so its LOCK_NB attempt fails as another process's would.
	if err := unix.Flock(int(lf.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(d, "s")
	sfd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(sfd)
	if err := unix.Bind(sfd, &unix.SockaddrUnix{Name: sock}); err != nil {
		t.Fatal(err)
	}
	dead := filepath.Join(d, "dead")
	dfd, _ := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	unix.Bind(dfd, &unix.SockaddrUnix{Name: dead})
	unix.Close(dfd)
	unix.Mkfifo(filepath.Join(d, "fifo"), 0o644)
	os.WriteFile(filepath.Join(d, "plain"), []byte("x"), 0o644)
	deep := d
	for i := 0; i < maxDepth+2; i++ {
		deep = filepath.Join(deep, "n")
	}
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Skipf("deep tree: %v", err)
	}

	e, _ := forPass(entry{kind: "R", path: d}, passRemove)
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{sticky, locked, sock} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s went: %v", filepath.Base(p), err)
		}
	}
	for _, p := range []string{"plain", "fifo", "dead"} {
		if _, err := os.Lstat(filepath.Join(d, p)); !os.IsNotExist(err) {
			t.Errorf("%s was kept", p)
		}
	}
	// The levels past maxDepth stay, and with them the chain above.
	if _, err := os.Stat(deep); err != nil {
		t.Errorf("past the maximum depth: %v", err)
	}
	if _, err := os.Stat(d); err != nil {
		t.Errorf("R removed the directory with things kept in it: %v", err)
	}

	// Once only what may go is left, R removes the directory too.
	e2 := filepath.Join(dir, "e")
	os.MkdirAll(filepath.Join(e2, "sub"), 0o755)
	os.WriteFile(filepath.Join(e2, "sub", "f"), []byte("x"), 0o644)
	r, _ := forPass(entry{kind: "R", path: e2}, passRemove)
	if err := apply(r); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(e2); !os.IsNotExist(err) {
		t.Errorf("R left %s", e2)
	}
}

func TestReadUnixSockets(t *testing.T) {
	f := filepath.Join(t.TempDir(), "unix")
	os.WriteFile(f, []byte("Num       RefCount Protocol Flags    Type St Inode Path\n"+
		"0000000000000000: 00000002 00000000 00010000 0001 01 25391 /run/x.sock\n"+
		"0000000000000000: 00000002 00000000 00010000 0001 01 25392 @abstract\n"+
		"0000000000000000: 00000003 00000000 00000000 0001 03 25393\n"+
		"0000000000000000: 00000002 00000000 00010000 0001 01 25394 /run/my app/ctl.sock\n"), 0o644)
	m := readUnixSockets(f)
	if !m["/run/x.sock"] || !m["/run/my app/ctl.sock"] || len(m) != 2 {
		t.Errorf("sockets: %v", m)
	}
	empty := filepath.Join(t.TempDir(), "empty")
	os.WriteFile(empty, nil, 0o644)
	if readUnixSockets(empty) != nil {
		t.Errorf("an empty listing must be unknown (nil)")
	}
	if readUnixSockets(filepath.Join(t.TempDir(), "missing")) != nil {
		t.Errorf("an unreadable listing must be unknown (nil)")
	}
}
