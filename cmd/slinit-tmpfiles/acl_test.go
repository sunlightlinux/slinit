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
	es := completeACL([]aclEntry{{tag: aclGroup, perm: 4, id: 7}, {tag: aclUser, perm: 7, id: 5, execIfDir: true}}, unix.S_IFREG|0o640, false)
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

// t sets user.* attributes (tmpfs and xfs take them); bad arguments fail.
func TestApplyXattrs(t *testing.T) {
	f := filepath.Join(t.TempDir(), "f")
	os.WriteFile(f, nil, 0o644)
	err := apply(entry{kind: "t", path: f, arg: "user.slinit=yes user.n=2"})
	var skip errSkipped
	if err != nil && asSkip(err, &skip) {
		t.Skip("no user xattrs here")
	}
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	if n, err := unix.Getxattr(f, "user.slinit", buf); err != nil || string(buf[:n]) != "yes" {
		t.Errorf("user.slinit = %q, %v", buf[:n], err)
	}
	for _, bad := range []string{"", "noeq", "nonamespace=1"} {
		if err := apply(entry{kind: "t", path: f, arg: bad}); err == nil {
			t.Errorf("t %q accepted", bad)
		}
	}
}
