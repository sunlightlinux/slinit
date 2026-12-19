package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

// setACLFile writes a file with the given access ACL, skipping the test
// where the file system has no ACLs.
func setACLFile(t *testing.T, mode os.FileMode, es []aclEntry) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(f, nil, mode); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(f, xattrACLAccess, encodeACL(es), 0); err != nil {
		t.Skipf("no ACLs here: %v", err)
	}
	return f
}

func readACL(t *testing.T, f string) map[uint16]uint16 {
	t.Helper()
	b, err := getxattrAll(f, xattrACLAccess)
	if err != nil {
		t.Fatal(err)
	}
	es, err := decodeACL(b)
	if err != nil {
		t.Fatal(err)
	}
	m := map[uint16]uint16{}
	for _, e := range es {
		if e.tag == aclUser || e.tag == aclGroup {
			m[e.tag<<8|uint16(e.id&0xff)] = e.perm
			continue
		}
		m[e.tag] = e.perm
	}
	return m
}

// a (replace) on a file that already has an ACL keeps the owning group
// as the group's entry masked by the old mask, not the mask itself
// (systemd 4b0446a200): a wide mask must not widen the group.
func TestACLReplaceKeepsEffectiveGroup(t *testing.T) {
	uid := uint32(os.Getuid())
	f := setACLFile(t, 0o640, []aclEntry{
		{tag: aclUserObj, perm: 6, id: aclNoID},
		{tag: aclUser, perm: 7, id: 4242},
		{tag: aclGroupObj, perm: 4, id: aclNoID}, // r--
		{tag: aclMask, perm: 7, id: aclNoID},     // rwx
		{tag: aclOther, perm: 0, id: aclNoID},
	})
	if err := apply(entry{kind: "a", path: f, arg: "u:" + strconv.Itoa(int(uid)) + ":r--"}); err != nil {
		t.Fatal(err)
	}
	got := readACL(t, f)
	if got[aclGroupObj] != 4 {
		t.Errorf("owning group became %o after a, want 4 (r--): %v", got[aclGroupObj], got)
	}
}

// X on a file whose ACL carries a wide mask but where no entry the mask
// applies to has execute does not grant execute: the mask bit alone
// makes nothing executable.
func TestACLCondExecUsesMask(t *testing.T) {
	uid := os.Getuid()
	f := setACLFile(t, 0o640, []aclEntry{
		{tag: aclUserObj, perm: 6, id: aclNoID},
		{tag: aclUser, perm: 6, id: 4242},
		{tag: aclGroupObj, perm: 4, id: aclNoID},
		{tag: aclMask, perm: 7, id: aclNoID}, // rwx, nobody has x
		{tag: aclOther, perm: 0, id: aclNoID},
	})
	if err := apply(entry{kind: "a", plus: true, path: f, arg: "u:" + strconv.Itoa(uid) + ":r-X"}); err != nil {
		t.Fatal(err)
	}
	got := readACL(t, f)
	if p := got[aclUser<<8|uint16(uid&0xff)]; p&1 != 0 {
		t.Errorf("X granted execute from the mask bit alone: %o", p)
	}
}

// X after a masked-out execute: an entry has x but the mask removes it.
func TestACLCondExecMaskedOutEntry(t *testing.T) {
	uid := os.Getuid()
	f := setACLFile(t, 0o640, []aclEntry{
		{tag: aclUserObj, perm: 6, id: aclNoID},
		{tag: aclUser, perm: 7, id: 4242}, // rwx but masked
		{tag: aclGroupObj, perm: 4, id: aclNoID},
		{tag: aclMask, perm: 6, id: aclNoID}, // rw-
		{tag: aclOther, perm: 0, id: aclNoID},
	})
	if err := apply(entry{kind: "a", plus: true, path: f, arg: "u:" + strconv.Itoa(uid) + ":r-X"}); err != nil {
		t.Fatal(err)
	}
	got := readACL(t, f)
	if p := got[aclUser<<8|uint16(uid&0xff)]; p&1 != 0 {
		t.Errorf("X granted execute though the mask removes it everywhere: %o", p)
	}
}
