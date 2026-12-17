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
	for _, ok := range []string{"r - 500-900", "r - 600", "r - 500-900 - - -", "r - 500-900 '' \"\" -", "r - 0-5", "r - 60000-70000"} {
		if _, err := parseLine(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"r - 900-500", "r - abc", "r - -", "r foo 500-900", "r! - 500-900",
		"r - 500-900 gecos", "r - 500-900 - /home", "r - 500-900 - - /bin/sh",
		"r - 1-4294967295", "r - 65000-65535", "r - 65535-65536", "r - 65535", "r - 500-"} {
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
	// 698 is the only group of the pool's range left, and taken.
	idPool = []idRange{{698, 698}}
	if id, err := allocID("g", false); err == nil || !strings.Contains(err.Error(), "no free") {
		t.Fatalf("exhausted pool: %q, %v", id, err)
	}
	// 0 and 65535 are never handed out.
	for _, r := range []idRange{{0, 0}, {65535, 65535}} {
		idPool = []idRange{r}
		if id, err := allocID("g", false); err == nil {
			t.Fatalf("%v: handed out %s", r, id)
		}
	}
	// An ID claimed as a GID stays claimed when it is taken as a UID.
	idPool = []idRange{{650, 650}}
	claimedIDs = map[string]bool{"g650": true}
	if id, err := allocID("u", false); err != nil || id != "650" {
		t.Fatalf("uid: %q, %v", id, err)
	}
	if id, err := allocID("g", false); err == nil {
		t.Fatalf("%s given to a second group", id)
	}
}

// resetIDs gives a run an empty record of claimed and reserved IDs.
func resetIDs(t *testing.T) {
	oldPool, oldC, oldR := idPool, claimedIDs, reservedIDs
	t.Cleanup(func() { idPool, claimedIDs, reservedIDs = oldPool, oldC, oldR })
	idPool, claimedIDs, reservedIDs = nil, map[string]bool{}, map[string]bool{}
}

// The whole run with r lines: IDs come from the pool, from the top, and
// one a later line names is left to it.
func TestPoolRun(t *testing.T) {
	resetIDs(t)
	rc, cmds, stderr := runConfs(t, map[string]string{
		"a.conf": "r - 800-804 - - -\nu za -\nu zb 803\nu zc -\ng zg -\ng zh 804\n",
	})
	const tail = " --home-dir / --no-create-home --shell /sbin/nologin "
	checkCmds(t, rc, cmds, stderr,
		"groupadd --system --gid 802 zg",
		"groupadd --system --gid 804 zh",
		"groupadd --system --gid 801 za",
		"useradd --system --uid 801 --gid za"+tail+"za",
		"groupadd --system --gid 803 zb",
		"useradd --system --uid 803 --gid zb"+tail+"zb",
		"groupadd --system --gid 800 zc",
		"useradd --system --uid 800 --gid zc"+tail+"zc")
}

// An account that exists already does not keep the ID its line names.
func TestPoolReservesForNewAccountsOnly(t *testing.T) {
	resetIDs(t)
	rc, cmds, stderr := runConfs(t, map[string]string{
		"a.conf": "r - 800\ng root 800\ng zg -\n",
	})
	checkCmds(t, rc, cmds, stderr, "groupadd --system --gid 800 zg")

	resetIDs(t)
	rc, cmds, stderr = runConfs(t, map[string]string{
		"a.conf": "r - 800\nu root 800\nu zu -\n",
	})
	checkCmds(t, rc, cmds, stderr,
		"groupadd --system --gid 800 zu",
		"useradd --system --uid 800 --gid zu --home-dir / --no-create-home --shell /sbin/nologin zu")
}

// With nothing left in the pool the account is not created, and the run
// fails, as systemd-sysusers fails.
func TestPoolExhausted(t *testing.T) {
	resetIDs(t)
	rc, cmds, stderr := runConfs(t, map[string]string{"a.conf": "r - 800\ng za -\ng zb -\n"})
	if rc != 1 || len(cmds) != 1 || !strings.Contains(stderr, "no free ID") {
		t.Errorf("exit %d, %q, %s", rc, cmds, stderr)
	}
}
