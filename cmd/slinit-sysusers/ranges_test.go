package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseLineTrailingAndSpecifiers(t *testing.T) {
	if _, err := parseLine(`u web - Web server /var/www /sbin/nologin`); err == nil {
		t.Error("an unquoted GECOS shifting the columns was accepted")
	}
	if _, err := parseLine(`u web - "Web server" /var/www /sbin/nologin extra`); err == nil {
		t.Error("a word after the shell column was accepted")
	}
	e, err := parseLine(`u web - "100%% web" /var/www /sbin/nologin`)
	if err != nil || e.gecos != "100% web" {
		t.Errorf("%%%% : %+v, %v", e, err)
	}
	e, err = parseLine(`u web - "tmp %T" %V/w /sbin/nologin`)
	if err != nil || e.gecos != "tmp /tmp" || e.home != "/var/tmp/w" {
		t.Errorf("%%T %%V: %+v, %v", e, err)
	}
	if _, err := parseLine(`u web - "bad %z"`); err == nil {
		t.Error("an unknown specifier was accepted")
	}
	dir := t.TempDir()
	old := machineIDPath
	machineIDPath = filepath.Join(dir, "machine-id")
	defer func() { machineIDPath = old }()
	os.WriteFile(machineIDPath, []byte("0123456789abcdef0123456789abcdef\n"), 0o444)
	if e, err := parseLine(`u web - "id %m"`); err != nil || e.gecos != "id 0123456789abcdef0123456789abcdef" {
		t.Errorf("%%m: %+v, %v", e, err)
	}
}

func TestParseLineRange(t *testing.T) {
	for _, ok := range []string{"r - 500-900", "r - 600"} {
		if _, err := parseLine(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"r - 900-500", "r - abc", "r - -", "r foo 500-900", "r! - 500-900",
		"r - 500-900 gecos", "r - 1-4294967295"} {
		if _, err := parseLine(bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

func TestAllocIDFromPool(t *testing.T) {
	dir := t.TempDir()
	oldP, oldG, oldN, oldPool, oldClaimed := passwdFile, groupFile, nssLookup, idPool, claimedIDs
	defer func() { passwdFile, groupFile, nssLookup, idPool, claimedIDs = oldP, oldG, oldN, oldPool, oldClaimed }()
	passwdFile, groupFile = filepath.Join(dir, "passwd"), filepath.Join(dir, "group")
	os.WriteFile(passwdFile, []byte("a:x:700:700::/:/bin/false\nb:x:699:1::/:/bin/false\n"), 0o644)
	os.WriteFile(groupFile, []byte("g:x:698:\n"), 0o644)
	nssLookup = func(db, name string) bool { return db == "group" && name == "697" }
	claimedIDs = map[string]bool{}
	idPool = []idRange{{600, 700}}

	// Highest free as a UID: 700 and 699 are taken.
	if id, err := allocID("u", false); err != nil || id != "698" {
		t.Fatalf("uid: %q, %v", id, err)
	}
	// As user and group, from scratch: 698 is a GID in the file, 697 an
	// NSS group, so 696.
	claimedIDs = map[string]bool{}
	if id, err := allocID("u", true); err != nil || id != "696" {
		t.Fatalf("uid+gid: %q, %v", id, err)
	}
	// An NSS user is skipped for a UID too.
	claimedIDs = map[string]bool{}
	nssLookup = func(db, name string) bool { return db == "passwd" && name == "698" }
	if id, err := allocID("u", false); err != nil || id != "697" {
		t.Fatalf("nss uid: %q, %v", id, err)
	}
	setPool([]idRange{{100, 200}, {600, 650}, {300, 400}})
	if idPool[0].hi != 650 || idPool[2].hi != 200 {
		t.Fatalf("pool not highest first: %v", idPool)
	}
	idPool = []idRange{{700, 700}}
	if _, err := allocID("g", false); err != nil && !strings.Contains(err.Error(), "no free") {
		t.Fatal(err)
	}
}
