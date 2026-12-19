package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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

// aclLines renders the access ACL like getfacl -E (no effective notes).
func aclLines(t *testing.T, f string) []string {
	t.Helper()
	b, err := getxattrAll(f, xattrACLAccess)
	if err == unix.ENODATA {
		st, _ := os.Stat(f)
		m := uint32(st.Mode().Perm())
		return []string{"user::" + rwx(uint16(m>>6)&7), "group::" + rwx(uint16(m>>3)&7), "other::" + rwx(uint16(m)&7)}
	}
	if err != nil {
		t.Fatal(err)
	}
	es, err := decodeACL(b)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		q := ""
		if e.id != aclNoID {
			q = strconv.Itoa(int(e.id))
		}
		kind := map[uint16]string{aclUserObj: "user", aclUser: "user", aclGroupObj: "group", aclGroup: "group", aclMask: "mask", aclOther: "other"}[e.tag]
		out = append(out, kind+":"+q+":"+rwx(e.perm))
	}
	return out
}

func rwx(p uint16) string {
	s := []byte("---")
	if p&4 != 0 {
		s[0] = 'r'
	}
	if p&2 != 0 {
		s[1] = 'w'
	}
	if p&1 != 0 {
		s[2] = 'x'
	}
	return string(s)
}

// newACLFile makes a file with mode and, when initial is not empty, the
// access ACL that setfacl -m initial would make (a mask is calculated
// unless the text has one).
func newACLFile(t *testing.T, mode os.FileMode, initial string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f, mode); err != nil {
		t.Fatal(err)
	}
	if initial == "" {
		return f
	}
	spec, err := parseACL(initial)
	if err != nil {
		t.Fatal(err)
	}
	es := completeACL(aclFromMode(uint32(mode)), spec.access, uint32(mode), false, nil)
	if err := unix.Setxattr(f, xattrACLAccess, encodeACL(es), 0); err != nil {
		t.Skipf("no ACLs here: %v", err)
	}
	return f
}

// The sequences of systemd's c10163b7fd: X follows the effective
// permissions, entries with X are left out of that check, and a second
// run of the same line changes nothing. R is the user 100 and 101 is N;
// group 100 stands for the group "root".
func TestACLCondExecSequences(t *testing.T) {
	const R, N = "100", "101"
	type step struct {
		plus bool
		line string
	}
	cases := []struct {
		name    string
		mode    os.FileMode
		initial string
		steps   []step
		repeat  int
		want    []string
	}{
		{"owner-x-not-needed", 0o644, "", []step{{false, "u:" + R + ":Xwr"}}, 1, []string{"user:" + R + ":rw-"}},
		{"mode-exec", 0o755, "", []step{{true, "u:" + R + ":Xwr,g:" + R + ":rX"}}, 1, []string{"user:" + R + ":rwx", "group:" + R + ":r-x"}},
		{"mask-bound-x-masked-out", 0o600, "g::--x,m::rw-", []step{{true, "u:" + R + ":rwX"}}, 1, []string{"user:" + R + ":rw-", "mask::rw-"}},
		{"replace-group-x-masked", 0o600, "g::--x,m::rw-", []step{{false, "u:" + R + ":rwX"}}, 2, []string{"user:" + R + ":rw-", "group::---", "mask::rw-"}},
		{"replace-group-rx-mask-none", 0o600, "g::r-x,m::---", []step{{false, "u:" + R + ":rwX"}}, 2, []string{"group::---", "user:" + R + ":rw-", "mask::rw-"}},
		{"explicit-x-gives-x", 0o600, "u:" + R + ":rw-,m::rw-", []step{{false, "u:" + R + ":rwx,u:" + N + ":rwX"}}, 2, []string{"user:" + N + ":rwx", "mask::rwx"}},
		{"line-mask-removes-x", 0o600, "u:" + R + ":rwx,m::rwx", []step{{true, "m::rw-,u:" + N + ":rwX"}}, 1, []string{"user:" + N + ":rw-", "mask::rw-"}},
		{"line-entry-drops-x", 0o600, "u:" + R + ":rwx,m::rwx", []step{{true, "u:" + R + ":rw-,u:" + N + ":rwX"}}, 1, []string{"user:" + N + ":rw-"}},
		{"replace-no-x-anywhere", 0o600, "", []step{{false, "u:" + R + ":rwx,m::rw-,g:" + R + ":rwX"}}, 1, []string{"user:" + R + ":rwx", "group:" + R + ":rw-", "mask::rw-"}},
		{"plus-x-and-mask", 0o600, "u:" + R + ":rw-,m::rw-", []step{{true, "u:" + R + ":rwx,m::rwx,g:" + R + ":rwX"}}, 1, []string{"user:" + R + ":rwx", "group:" + R + ":rwx", "mask::rwx"}},
		{"plus-x-entry-mask-rw", 0o600, "u:" + R + ":rw-,m::rw-", []step{{true, "u:" + R + ":rwx,g:" + R + ":rwX"}}, 1, []string{"user:" + R + ":rwx", "group:" + R + ":rw-", "mask::rw-"}},
		{"mask-only-x", 0o600, "", []step{{false, "m::--x,g:" + R + ":rwX"}}, 1, []string{"group:" + R + ":rw-", "mask::--x"}},
		{"owner-x-only-mask-rw", 0o600, "", []step{{false, "u::--x,m::rw-,g:" + R + ":rwX"}}, 1, []string{"user::--x", "group:" + R + ":rwx", "mask::rw-"}},
		{"all-x", 0o600, "", []step{{false, "u:" + R + ":rwx,m::rwx,g:" + R + ":rwX"}}, 1, []string{"user:" + R + ":rwx", "group:" + R + ":rwx", "mask::rwx"}},
		{"owner-x-conditional-0670", 0o670, "", []step{{false, "u:" + R + ":rw-,u::rwX"}}, 3, []string{"user::rwx", "group::rwx", "mask::rwx"}},
		{"group-x-conditional-0670", 0o670, "", []step{{false, "u:" + R + ":rw-,g::rwX"}}, 3, []string{"user:" + R + ":rw-", "group::rwx", "mask::rwx"}},
		{"group-r-wide-mask", 0o640, "g::r--,m::rwx", []step{{false, "u:" + R + ":rwX"}}, 3, []string{"group::r--", "user:" + R + ":rw-"}},
		// The old ACL decides, not the X entry that replaces it.
		{"plus-keeps-x-it-has", 0o600, "u:" + R + ":rwx,m::rwx", []step{{true, "u:" + R + ":rwX"}}, 3, []string{"user:" + R + ":rwx"}},
		{"replace-owner-x-from-old", 0o700, "", []step{{false, "u::rwX"}}, 2, []string{"user::rwx"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newACLFile(t, c.mode, c.initial)
			var first []string
			for i := 0; i < c.repeat; i++ {
				for _, s := range c.steps {
					if err := apply(entry{kind: "a", plus: s.plus, path: f, arg: s.line}); err != nil {
						t.Fatal(err)
					}
				}
				got := aclLines(t, f)
				if i == 0 {
					first = got
				}
				if strings.Join(got, " ") != strings.Join(first, " ") {
					t.Errorf("run %d changed the ACL: %v then %v", i+1, first, got)
				}
				for _, w := range c.want {
					if !slices.Contains(got, w) {
						t.Errorf("run %d: %q missing from %v", i+1, w, got)
					}
				}
			}
		})
	}
}

// The ACL a file gets does not depend on whether the X entry says x or X
// when nothing may execute: the same output for both spellings.
func TestACLCondExecSameAsPlainRW(t *testing.T) {
	for _, group := range []string{"--x", "r-x"} {
		var expected []string
		for _, perm := range []string{"rw-", "rwX"} {
			f := newACLFile(t, 0o600, "g::"+group+",m::rw-")
			for i := 0; i < 2; i++ {
				if err := apply(entry{kind: "a", path: f, arg: "u:100:" + perm}); err != nil {
					t.Fatal(err)
				}
				got := aclLines(t, f)
				if expected == nil {
					expected = got
				}
				if strings.Join(got, " ") != strings.Join(expected, " ") {
					t.Errorf("g::%s %s run %d: %v, want %v", group, perm, i+1, got, expected)
				}
				if !slices.Contains(got, "user:100:rw-") || !slices.Contains(got, "group::"+group[:2]+"-") {
					t.Errorf("g::%s %s: %v", group, perm, got)
				}
			}
		}
	}
}

// X on a directory always executes, for a and a+.
func TestACLCondExecDirectory(t *testing.T) {
	for _, plus := range []bool{false, true} {
		d := t.TempDir()
		if err := os.Chmod(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := apply(entry{kind: "a", plus: plus, path: d, arg: "u:100:rwX"}); err != nil {
			var skip errSkipped
			if asSkip(err, &skip) {
				t.Skip("no ACLs here")
			}
			t.Fatal(err)
		}
		if got := aclLines(t, d); !slices.Contains(got, "user:100:rwx") {
			t.Errorf("plus=%v: %v", plus, got)
		}
	}
}
