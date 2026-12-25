package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestParseLineRejectsBadFields: names, GECOS, home and shell are checked
// as systemd-sysusers checks them (valid_user_group_name in its strict
// form, valid_gecos, valid_home, valid_shell) and a line that fails is
// refused. Nothing was checked: "u -D" ran "useradd ... -D", which
// useradd takes for its option printing or changing the defaults; a
// GECOS with ":" wrote a broken passwd line through useradd's refusal
// only, and a relative home was recorded as given.
func TestParseLineRejectsBadFields(t *testing.T) {
	bad := []string{
		"u -D",
		"u --badname",
		"u 1abc",
		"u 123",
		"u a.b",
		"u " + strings.Repeat("a", 32),
		"g -r",
		"m -G wheel",
		"m alice -G",
		"m alice 1x",
		"u foo 5:-x",
		"u foo - 'a:b'",
		"u foo - 'a\tb'",
		"u foo - 'caf\xff'", // no UTF-8; it was written as U+FFFD
		"u foo - - /var/\xff",
		"u foo - - var/lib/foo",
		"u foo - - /var/../etc",
		"u foo - - /var/lib:x",
		"u foo - - - bin/sh",
		"u foo - - - /bin/..",
	}
	for _, l := range bad {
		if _, err := parseLine(l); err == nil {
			t.Errorf("%q: accepted", l)
		}
	}
	good := []string{
		"u _foo",
		"u Foo-1_x",
		"u " + strings.Repeat("a", 31),
		"u foo 5:wheel 'Foo: no' /var//lib/./foo/",
		"u foo - - - /bin/sh",
		"g systemd-journal",
		"m alice wheel",
		"r - 500-900",
		"u foo 5:7",
	}
	for _, l := range good {
		if _, err := parseLine(l); err != nil && !strings.Contains(l, "Foo: no") {
			t.Errorf("%q: %v", l, err)
		}
	}
	// A GECOS with a colon is the one good-looking line refused.
	if _, err := parseLine("u foo 5:wheel 'Foo: no' /var//lib/./foo/"); err == nil {
		t.Error("a GECOS with ':' accepted")
	}
	if _, err := parseLine("u foo 5:wheel 'Foo no' /var//lib/./foo/"); err != nil {
		t.Errorf("a home simplified to /var/lib/foo refused: %v", err)
	}
}

// TestIDFromPathAvoidsAnotherGroupsGID: systemd-sysusers' uid_is_ok with
// check_with_gid. A UID read from a file is not used when a group of
// another name has that number as its GID, so that the user's own
// group can later get the same number; a group of the user's own name
// does not stop it.
func TestIDFromPathAvoidsAnotherGroupsGID(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "owned")
	os.WriteFile(f, nil, 0o644)
	me := strconv.Itoa(os.Getuid())
	if me == "0" {
		t.Skip("needs a file owned by a nonzero UID")
	}
	oldDefs, oldPw, oldGr, oldNss, oldNssGr := loginDefsPath, passwdFile, groupFile, nssLookup, nssGroupName
	t.Cleanup(func() {
		loginDefsPath, passwdFile, groupFile, nssLookup, nssGroupName = oldDefs, oldPw, oldGr, oldNss, oldNssGr
		claimedIDs = map[string]bool{}
	})
	loginDefsPath = filepath.Join(dir, "login.defs")
	passwdFile = filepath.Join(dir, "passwd")
	groupFile = filepath.Join(dir, "group")
	nssLookup = func(string, string) bool { return false }
	nssGroupName = func(string) string { return "" }
	os.WriteFile(loginDefsPath, []byte("SYS_UID_MAX 2000000000\n"), 0o644)
	os.WriteFile(passwdFile, nil, 0o644)

	os.WriteFile(groupFile, []byte("other:x:"+me+":\n"), 0o644)
	claimedIDs = map[string]bool{}
	if e, err := parseResolved("u svc " + f); err != nil || e.idOrGid != "" {
		t.Errorf("took UID %q, the GID of group other (err %v)", e.idOrGid, err)
	}
	os.WriteFile(groupFile, []byte("svc:x:"+me+":\n"), 0o644)
	claimedIDs = map[string]bool{}
	if e, _ := parseResolved("u svc " + f); e.idOrGid != me {
		t.Errorf("UID %q, want %s: the GID is svc's own group's", e.idOrGid, me)
	}
	os.WriteFile(groupFile, nil, 0o644)
	nssGroupName = func(gid string) string {
		if gid == me {
			return "ldapgroup"
		}
		return ""
	}
	claimedIDs = map[string]bool{}
	if e, _ := parseResolved("u svc " + f); e.idOrGid != "" {
		t.Errorf("took UID %q, the GID of NSS group ldapgroup", e.idOrGid)
	}
}
