package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

func TestParseACL(t *testing.T) {
	s, err := parseACL("u::rwx,g:0:r-x,m::rx,o::---,d:g:0:rwX,default:o::r")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.access) != 4 || len(s.def) != 2 {
		t.Fatalf("access %d default %d", len(s.access), len(s.def))
	}
	if s.access[1].tag != aclGroup || s.access[1].id != 0 || s.access[1].perm != 5 {
		t.Errorf("g:0:r-x parsed as %+v", s.access[1])
	}
	if !s.def[0].execIfDir || s.def[0].perm != 6 {
		t.Errorf("rwX parsed as %+v", s.def[0])
	}
	for _, bad := range []string{"", "q::rwx", "u::rwz", "m:root:rwx", "u:x"} {
		if _, err := parseACL(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The base entries come from the mode, a named entry brings a mask, X
// executes on a directory only, and the xattr round-trips.
func TestCompleteACL(t *testing.T) {
	es := completeACL(nil, []aclEntry{{tag: aclGroup, perm: 4, id: 7}, {tag: aclUser, perm: 7, id: 5, execIfDir: true}}, unix.S_IFREG|0o640, false, nil)
	got := map[uint16]uint16{}
	for _, e := range es {
		got[e.tag] = e.perm
	}
	if got[aclUserObj] != 6 || got[aclGroupObj] != 4 || got[aclOther] != 0 || got[aclMask] != 7 {
		t.Errorf("completed ACL %+v", es)
	}
	back, err := decodeACL(encodeACL(es))
	if err != nil || len(back) != len(es) {
		t.Errorf("round trip: %v %v", back, err)
	}
}

// a+ on a real file: the named group appears with a mask, the owner's
// entry is kept; a (set) replaces a previous named entry.
func TestApplyACL(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f")
	os.WriteFile(f, nil, 0o640)
	gid := strconv.Itoa(os.Getgid())
	err := apply(entry{kind: "a", plus: true, path: f, arg: "g:" + gid + ":r--"})
	var skip errSkipped
	if err != nil && asSkip(err, &skip) {
		t.Skip("no ACLs on this file system")
	}
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 256)
	n, err := unix.Getxattr(f, xattrACLAccess, buf)
	if err != nil {
		t.Fatal(err)
	}
	es, _ := decodeACL(buf[:n])
	var named, mask bool
	for _, e := range es {
		named = named || e.tag == aclGroup && strconv.Itoa(int(e.id)) == gid && e.perm == 4
		mask = mask || e.tag == aclMask
	}
	if !named || !mask {
		t.Errorf("ACL after a+: %+v", es)
	}
	if err := apply(entry{kind: "a", path: f, arg: "u::rw-,g::r--,o::---"}); err != nil {
		t.Fatal(err)
	}
	// A minimal ACL is the mode: the kernel keeps no xattr for it.
	if n, err = unix.Getxattr(f, xattrACLAccess, buf); err != nil {
		if err != unix.ENODATA {
			t.Fatal(err)
		}
		n = 0
	}
	es, _ = decodeACL(buf[:n])
	for _, e := range es {
		if e.tag == aclGroup {
			t.Errorf("a (set) kept the named entry: %+v", es)
		}
	}
}

// t sets user.* attributes (tmpfs and xfs take them), a quoted value
// keeping its space and escapes resolved; bad arguments fail.
func TestApplyXattrs(t *testing.T) {
	f := filepath.Join(t.TempDir(), "f")
	os.WriteFile(f, nil, 0o644)
	e, err := parseLine("t " + f + ` - - - - user.slinit=yes "user.comment=hello world" user.tab=a\tb`)
	if err != nil {
		t.Fatal(err)
	}
	err = apply(e)
	var skip errSkipped
	if err != nil && asSkip(err, &skip) {
		t.Skip("no user xattrs here")
	}
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"user.slinit": "yes", "user.comment": "hello world", "user.tab": "a\tb"} {
		buf := make([]byte, 32)
		if n, err := unix.Getxattr(f, name, buf); err != nil || string(buf[:n]) != want {
			t.Errorf("%s = %q, %v; want %q", name, buf[:n], err, want)
		}
	}
	for _, bad := range []string{"", "noeq", "nonamespace=1"} {
		e, err := parseLine("t " + f + " - - - - " + bad)
		if err == nil {
			err = apply(e)
		}
		if err == nil {
			t.Errorf("t %q accepted", bad)
		}
	}
}

// a+ keeps a mask the line gives or the file has (systemd computes one
// only when none exists), and keeps a large existing ACL whole.
func TestACLModifyKeepsMaskAndBigACLs(t *testing.T) {
	f := filepath.Join(t.TempDir(), "f")
	os.WriteFile(f, nil, 0o640)
	uid := strconv.Itoa(os.Getuid())
	err := apply(entry{kind: "a", plus: true, path: f, arg: "u:" + uid + ":rwx,m::r--"})
	var skip errSkipped
	if err != nil && asSkip(err, &skip) {
		t.Skip("no ACLs here")
	}
	if err != nil {
		t.Fatal(err)
	}
	mask := func() uint16 {
		b, err := getxattrAll(f, xattrACLAccess)
		if err != nil {
			t.Fatal(err)
		}
		es, _ := decodeACL(b)
		for _, e := range es {
			if e.tag == aclMask {
				return e.perm
			}
		}
		return 99
	}
	if m := mask(); m != 4 {
		t.Errorf("explicit m::r-- became %o", m)
	}
	if err := apply(entry{kind: "a", plus: true, path: f, arg: "g:" + strconv.Itoa(os.Getgid()) + ":rw"}); err != nil {
		t.Fatal(err)
	}
	if m := mask(); m != 4 {
		t.Errorf("an existing mask r-- was widened to %o", m)
	}

	// 600 named entries: more than a 4 KiB read holds.
	big := filepath.Join(t.TempDir(), "big")
	os.WriteFile(big, nil, 0o640)
	es := aclFromMode(0o640)
	for i := 0; i < 600; i++ {
		es = append(es, aclEntry{tag: aclUser, perm: 4, id: uint32(20000 + i)})
	}
	es = append(es, aclEntry{tag: aclMask, perm: 4, id: aclNoID})
	if err := unix.Setxattr(big, xattrACLAccess, encodeACL(es), 0); err != nil {
		t.Skipf("cannot store a large ACL here: %v", err)
	}
	if err := apply(entry{kind: "a", plus: true, path: big, arg: "u:" + uid + ":rw"}); err != nil {
		t.Fatal(err)
	}
	b, _ := getxattrAll(big, xattrACLAccess)
	after, _ := decodeACL(b)
	if len(after) < 600 {
		t.Errorf("a+ left %d entries of a 604-entry ACL", len(after))
	}
}
