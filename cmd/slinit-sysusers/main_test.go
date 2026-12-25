package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/internal/confdir"
)

func TestParseLineUser(t *testing.T) {
	e, err := parseLine(`u httpd 400 "Web server user" /var/www /sbin/nologin`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if e.kind != "u" || e.name != "httpd" || e.idOrGid != "400" {
		t.Errorf("got kind=%q name=%q id=%q, want u httpd 400", e.kind, e.name, e.idOrGid)
	}
	if e.gecos != "Web server user" {
		t.Errorf("gecos: got %q, want 'Web server user'", e.gecos)
	}
	if e.home != "/var/www" || e.shell != "/sbin/nologin" {
		t.Errorf("home/shell: got %q %q", e.home, e.shell)
	}
}

func TestParseLineGroup(t *testing.T) {
	e, err := parseLine(`g wheel 10`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if e.kind != "g" || e.name != "wheel" || e.idOrGid != "10" {
		t.Errorf("got kind=%q name=%q id=%q, want g wheel 10", e.kind, e.name, e.idOrGid)
	}
}

func TestParseLineMembership(t *testing.T) {
	e, err := parseLine(`m alice wheel`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if e.kind != "m" || e.name != "alice" || e.arg != "wheel" {
		t.Errorf("got kind=%q name=%q arg=%q, want m alice wheel", e.kind, e.name, e.arg)
	}
}

func TestParseLineDefaults(t *testing.T) {
	e, err := parseLine(`u nobody - - - -`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if e.idOrGid != "" || e.gecos != "" || e.home != "" || e.shell != "" {
		t.Errorf("all-dash line must leave optional fields empty: %+v", e)
	}
}

func TestParseLineRejectsShort(t *testing.T) {
	if _, err := parseLine("u"); err == nil {
		t.Error("single-field line must be rejected")
	}
}

func TestParseLineUserUIDGID(t *testing.T) {
	for _, tc := range []struct{ in, uid, gid string }{
		{`u httpd 400:401`, "400", "401"},
		{`u httpd 400:web`, "400", "web"},
		{`u httpd 400`, "400", ""},
	} {
		e, err := parseLine(tc.in)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.in, err)
		}
		if e.idOrGid != tc.uid || e.gid != tc.gid {
			t.Errorf("parse %q: got uid=%q gid=%q, want %q %q", tc.in, e.idOrGid, e.gid, tc.uid, tc.gid)
		}
	}
	// g lines keep their ID untouched.
	if e, _ := parseLine(`g web 401`); e.idOrGid != "401" || e.gid != "" {
		t.Errorf("g line: got id=%q gid=%q", e.idOrGid, e.gid)
	}
}

func TestUserAddArgs(t *testing.T) {
	e, _ := parseLine(`u httpd 400:web "Web" /var/www /bin/sh`)
	got := strings.Join(userAddArgs(e), " ")
	want := "--system --uid 400 --gid web --comment Web --home-dir /var/www --no-create-home --shell /bin/sh httpd"
	if got != want {
		t.Errorf("useradd args:\n got %q\nwant %q", got, want)
	}
	e, _ = parseLine(`u nobody -`)
	got = strings.Join(userAddArgs(e), " ")
	want = "--system --gid nobody --home-dir / --no-create-home --shell /sbin/nologin nobody"
	if got != want {
		t.Errorf("useradd args:\n got %q\nwant %q", got, want)
	}
}

// TestCollectPrecedence: for the same file name /etc beats /run beats
// /usr/lib (systemd order), and files are merged and sorted by name.
func TestCollectPrecedence(t *testing.T) {
	root := t.TempDir()
	dirs := make([]string, len(defaultDirs))
	for i, d := range defaultDirs {
		dirs[i] = filepath.Join(root, d)
		if err := os.MkdirAll(dirs[i], 0755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(dir, name string) {
		if err := os.WriteFile(filepath.Join(root, dir, name), nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("/usr/lib/sysusers.d", "all.conf")
	write("/run/sysusers.d", "all.conf")
	write("/etc/sysusers.d", "all.conf")
	write("/usr/lib/sysusers.d", "run-usr.conf")
	write("/run/sysusers.d", "run-usr.conf")

	got := collect(dirs)
	if p := filepath.Join(root, "/etc/sysusers.d/all.conf"); got["all.conf"] != p {
		t.Errorf("all.conf: got %q, want %q", got["all.conf"], p)
	}
	if p := filepath.Join(root, "/run/sysusers.d/run-usr.conf"); got["run-usr.conf"] != p {
		t.Errorf("run-usr.conf: got %q, want %q", got["run-usr.conf"], p)
	}
}

// fakeShadow stands in for useradd/groupadd/gpasswd over a scratch
// passwd/group pair, refusing what the real tools refuse: a --gid or
// gpasswd group that does not exist, a gpasswd user that does not.
type fakeShadow struct {
	t        *testing.T
	argv     []string
	locked   []string // the accounts given an expiry date
	noExpiry bool     // usermod --expiredate fails
}

func (f *fakeShadow) has(file, name string) bool {
	b, err := os.ReadFile(file)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		fields := strings.Split(l, ":")
		if len(fields) >= 3 && (fields[0] == name || fields[2] == name) {
			return true
		}
	}
	return false
}

func (f *fakeShadow) appendLine(file, line string) {
	fh, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteString(line + "\n"); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeShadow) run(bin string, args ...string) error {
	f.argv = append(f.argv, bin+" "+strings.Join(args, " "))
	name := args[len(args)-1]
	opt := func(o string) string {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == o {
				return args[i+1]
			}
		}
		return ""
	}
	switch bin {
	case "groupadd":
		id := opt("--gid")
		for n := 999; id == ""; n-- {
			if !f.has(groupFile, strconv.Itoa(n)) {
				id = strconv.Itoa(n)
			}
		}
		f.appendLine(groupFile, name+":x:"+id+":")
	case "useradd":
		g := opt("--gid")
		if g != "" && !f.has(groupFile, g) {
			return fmt.Errorf("useradd: group '%s' does not exist", g)
		}
		// As with USERGROUPS_ENAB no: no group, or the shared default one.
		if g == "" {
			g = "100"
		}
		uid := opt("--uid")
		if uid == "" {
			uid = "998"
		}
		if n := groupGID(g); n != "" {
			g = n
		}
		f.appendLine(passwdFile, name+":x:"+uid+":"+g+":"+opt("--comment")+":/:"+opt("--shell"))
	case "usermod":
		if slices.Contains(args, "--expiredate") {
			if f.noExpiry {
				return errors.New("usermod: failed")
			}
			f.locked = append(f.locked, name)
		}
		if slices.Contains(args, "--comment") {
			b, _ := os.ReadFile(passwdFile)
			lines := strings.Split(string(b), "\n")
			for i, l := range lines {
				if p := strings.Split(l, ":"); p[0] == name {
					p[4], p[6] = opt("--comment"), opt("--shell")
					lines[i] = strings.Join(p, ":")
				}
			}
			os.WriteFile(passwdFile, []byte(strings.Join(lines, "\n")), 0o644)
		}
	case "gpasswd":
		if !f.has(passwdFile, args[1]) {
			return fmt.Errorf("gpasswd: user '%s' does not exist", args[1])
		}
		if !f.has(groupFile, args[2]) {
			return fmt.Errorf("gpasswd: group '%s' does not exist", args[2])
		}
	}
	return nil
}

// runConfs writes confs (basename -> content) into a scratch
// sysusers.d, points the tool at a scratch passwd/group and a fake
// runner, and runs it. Returns the exit code, the commands run in
// order, and stderr.
func runConfs(t *testing.T, confs map[string]string) (int, []string, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "sysusers.d")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for n, c := range confs {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0644); err != nil {
			t.Fatal(err)
		}
	}
	oldP, oldG, oldL, oldR, oldN := passwdFile, groupFile, lookPath, runCmd, nssLookup
	t.Cleanup(func() { passwdFile, groupFile, lookPath, runCmd, nssLookup = oldP, oldG, oldL, oldR, oldN })
	nssLookup = func(db, name string) bool { return nssAccounts[db+":"+name] }
	passwdFile = filepath.Join(root, "passwd")
	groupFile = filepath.Join(root, "group")
	for _, f := range []string{passwdFile, groupFile} {
		if err := os.WriteFile(f, []byte("root:x:0:0::/root:/bin/sh\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	fs := &fakeShadow{t: t}
	lookPath = func(string) (string, error) { return "/fake", nil }
	runCmd = fs.run
	var out, errb bytes.Buffer
	rc := run([]string{dir}, false, &out, &errb)
	return rc, fs.argv, errb.String()
}

func checkCmds(t *testing.T, rc int, got []string, stderr string, want ...string) {
	t.Helper()
	if rc != 0 {
		t.Errorf("exit %d, want 0; stderr:\n%s", rc, stderr)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("commands:\n got %q\nwant %q", got, want)
	}
}

// TestGroupInLaterFile: `u foo -:bar` and `m foo bar` in a.conf, the
// `g bar 777` they need in b.conf. Applying in file order ran useradd
// and gpasswd before groupadd, both failed; systemd-sysusers creates
// all groups first.
func TestGroupInLaterFile(t *testing.T) {
	rc, cmds, stderr := runConfs(t, map[string]string{
		"a-foo.conf": "u svcfoo -:svcbar \"Foo daemon\"\nm svcfoo svcbar\n",
		"b-bar.conf": "g svcbar 777\n",
	})
	checkCmds(t, rc, cmds, stderr,
		"groupadd --system --gid 777 svcbar",
		"useradd --system --gid svcbar --comment Foo daemon --home-dir / --no-create-home --shell /sbin/nologin svcfoo",
		"gpasswd -a svcfoo svcbar")
}

// TestGroupAfterSameNameUser: `g bar 777` after `u bar` must still
// give group bar GID 777, not one useradd picks for its user group.
func TestGroupAfterSameNameUser(t *testing.T) {
	rc, cmds, stderr := runConfs(t, map[string]string{
		"x.conf": "u bar -\ng bar 777\n",
	})
	checkCmds(t, rc, cmds, stderr,
		"groupadd --system --gid 777 bar",
		"useradd --system --uid 777 --gid bar --home-dir / --no-create-home --shell /sbin/nologin bar")
}

// TestMemberImplicit: an m line whose user and group nobody declares
// creates both (systemd-sysusers add_implicit), group first.
func TestMemberImplicit(t *testing.T) {
	rc, cmds, stderr := runConfs(t, map[string]string{
		"x.conf": "m alice wheelx\n",
	})
	checkCmds(t, rc, cmds, stderr,
		"groupadd --system wheelx",
		"groupadd --system alice",
		"useradd --system --uid 998 --gid alice --home-dir / --no-create-home --shell /sbin/nologin alice",
		"gpasswd -a alice wheelx")
}

// TestMemberOfUserGroup: m into a group that a u line creates (as the
// user's own group) adds no implicit g line.
func TestMemberOfUserGroup(t *testing.T) {
	rc, cmds, stderr := runConfs(t, map[string]string{
		"x.conf": "m alice svc\nu svc -\nu alice -\n",
	})
	checkCmds(t, rc, cmds, stderr,
		"groupadd --system svc",
		"useradd --system --uid 999 --gid svc --home-dir / --no-create-home --shell /sbin/nologin svc",
		"groupadd --system alice",
		"useradd --system --uid 998 --gid alice --home-dir / --no-create-home --shell /sbin/nologin alice",
		"gpasswd -a alice svc")
}

// TestUserGroupOfLaterUser: `u foo -:bar` with only `u bar` (later)
// declaring bar: bar's useradd creates the group, so it goes first.
func TestUserGroupOfLaterUser(t *testing.T) {
	rc, cmds, stderr := runConfs(t, map[string]string{
		"x.conf": "u foo -:bar\nu bar -\n",
	})
	checkCmds(t, rc, cmds, stderr,
		"groupadd --system bar",
		"useradd --system --uid 999 --gid bar --home-dir / --no-create-home --shell /sbin/nologin bar",
		"useradd --system --gid bar --home-dir / --no-create-home --shell /sbin/nologin foo")
}

// TestDuplicateFirstWins: a second, different declaration of the same
// group is ignored with a warning; an identical one silently. Neither
// fails the run.
func TestDuplicateFirstWins(t *testing.T) {
	rc, cmds, stderr := runConfs(t, map[string]string{
		"a.conf": "g grp 100\n",
		"b.conf": "g grp 100\ng grp 200\nm u1 grp\nm u1 grp\n",
	})
	checkCmds(t, rc, cmds, stderr,
		"groupadd --system --gid 100 grp",
		"groupadd --system u1",
		"useradd --system --uid 999 --gid u1 --home-dir / --no-create-home --shell /sbin/nologin u1",
		"gpasswd -a u1 grp")
	if n := strings.Count(stderr, "conflict with earlier configuration for group 'grp'"); n != 1 {
		t.Errorf("want one conflict warning, got %d:\n%s", n, stderr)
	}
	if !strings.Contains(stderr, "b.conf:2") {
		t.Errorf("warning should name b.conf:2:\n%s", stderr)
	}
}

// TestFailuresStillCounted: an unknown type and a failing command
// still give exit 1 while the rest is applied.
func TestFailuresStillCounted(t *testing.T) {
	rc, cmds, stderr := runConfs(t, map[string]string{
		"x.conf": "q what\nu foo -:nosuch\ng ok 5\n",
	})
	if rc != 1 {
		t.Errorf("exit %d, want 1", rc)
	}
	if len(cmds) != 2 || cmds[0] != "groupadd --system --gid 5 ok" {
		t.Errorf("commands: %q", cmds)
	}
	for _, w := range []string{"u foo: useradd: group 'nosuch'", "q what: unsupported type", "1 applied, 2 failed"} {
		if !strings.Contains(stderr, w) {
			t.Errorf("stderr lacks %q:\n%s", w, stderr)
		}
	}
}

// nssAccounts are the accounts the stubbed name service knows beyond
// the scratch files, as "passwd:NAME" / "group:NAME".
var nssAccounts = map[string]bool{}

// TestMemberOfNSSOnlyUser: an m line for a user and a group that exist
// only through NSS (LDAP, sssd) creates neither locally; a local
// system account would shadow the network one.
func TestMemberOfNSSOnlyUser(t *testing.T) {
	nssAccounts = map[string]bool{"passwd:alice": true, "group:ldapgrp": true}
	t.Cleanup(func() { nssAccounts = map[string]bool{} })
	// The fake gpasswd only knows the scratch files, so it refuses
	// the membership; what matters is that nothing was created.
	_, cmds, _ := runConfs(t, map[string]string{
		"x.conf": "m alice ldapgrp\n",
	})
	if want := "gpasswd -a alice ldapgrp"; strings.Join(cmds, "\n") != want {
		t.Errorf("commands:\n got %q\nwant %q", cmds, []string{want})
	}
}

// u! is a u line for a locked account; it used to be an unknown type.
func TestLockedUser(t *testing.T) {
	e, err := parseLine(`u! pcscd - "PC/SC Smart Card Daemon"`)
	if err != nil || e.kind != "u" || !e.locked {
		t.Fatalf("parsed %+v, %v", e, err)
	}
	// A u! line and an m line for the same user plan one user.
	p := newPlan()
	p.add(e, io.Discard)
	m, _ := parseLine("m pcscd scard")
	p.add(m, io.Discard)
	p.addImplicit()
	if len(p.users) != 1 || !p.users[0].locked {
		t.Errorf("users planned: %+v", p.users)
	}
}

// An ID that is a path takes the file's owner when that is a free system
// ID; root, an ID above the system range or one in use is allocated
// instead, as systemd-sysusers does.
func TestIDFromPath(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "authd")
	os.WriteFile(f, nil, 0o755)
	me := strconv.Itoa(os.Getuid())
	oldDefs, oldPw, oldGr, oldNss, oldNssGr := loginDefsPath, passwdFile, groupFile, nssLookup, nssGroupName
	t.Cleanup(func() {
		loginDefsPath, passwdFile, groupFile, nssLookup, nssGroupName = oldDefs, oldPw, oldGr, oldNss, oldNssGr
	})
	loginDefsPath = filepath.Join(dir, "login.defs")
	passwdFile = filepath.Join(dir, "passwd")
	groupFile = filepath.Join(dir, "group") // no group has the file's ID as GID
	nssLookup = func(string, string) bool { return false }
	nssGroupName = func(string) string { return "" }
	os.WriteFile(loginDefsPath, []byte("SYS_UID_MAX 2000000000\n"), 0o644)
	os.WriteFile(passwdFile, nil, 0o644)

	e, err := parseResolved("u! _authd " + f + ` "Authorization user"`)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getuid() != 0 && e.idOrGid != me {
		t.Errorf("uid %q, want the file's %s", e.idOrGid, me)
	}
	if e2, _ := parseResolved("u _other " + f); e2.idOrGid != "" {
		t.Errorf("a second line took the same path ID %q", e2.idOrGid)
	}
	claimedIDs = map[string]bool{}
	os.WriteFile(passwdFile, []byte("someone:x:"+me+":"+me+"::/:/bin/sh\n"), 0o644)
	if e, _ := parseResolved("u x " + f); e.idOrGid != "" {
		t.Errorf("an ID in use was taken: %q", e.idOrGid)
	}
	os.WriteFile(loginDefsPath, []byte("SYS_UID_MAX 999\n"), 0o644)
	os.WriteFile(passwdFile, nil, 0o644)
	if e, _ := parseResolved("u x " + f); os.Getuid() > 999 && e.idOrGid != "" {
		t.Errorf("an ID above the system range was taken: %q", e.idOrGid)
	}
	if e, _ := parseResolved("u x /"); e.idOrGid != "" {
		t.Errorf("root's ID was taken: %q", e.idOrGid)
	}
	if e, _ := parseResolved("u x /nonexistent/file"); e.idOrGid != "" {
		t.Errorf("missing file gave id %q", e.idOrGid)
	}
	if e, _ := parseResolved("u x /nonexistent/a:grp"); e.gid != "" {
		t.Errorf("a path with a colon was split: gid %q (systemd takes the path whole)", e.gid)
	}
	os.WriteFile(loginDefsPath, []byte("SYS_UID_MAX 2000000000 # comment\n"), 0o644)
	if loginDefsID("SYS_UID_MAX", 999) != 2000000000 {
		t.Error("a login.defs comment broke the value")
	}
}

// systemd-sysusers' arguments: --inline lines, "-" for stdin, a path or
// a known basename; an unknown basename fails; temporaries are removed.
func TestNamedConfs(t *testing.T) {
	dir := t.TempDir()
	known := map[string]string{"a.conf": filepath.Join(dir, "a.conf")}
	c, cleanup, err := namedConfs([]string{"u x -", "g y -"}, true, known, nil)
	if err != nil || len(c) != 1 {
		t.Fatalf("inline: %v %v", c, err)
	}
	b, _ := os.ReadFile(c["inline"])
	if string(b) != "u x -\ng y -\n" {
		t.Errorf("inline file %q", b)
	}
	cleanup()
	if _, err := os.Stat(c["inline"]); err == nil {
		t.Error("cleanup left the temporary file")
	}
	c, cleanup, err = namedConfs([]string{"-", "/etc/b.conf", "a.conf"}, false, known, strings.NewReader("u z -\n"))
	defer cleanup()
	if err != nil || c["0001-b.conf"] != "/etc/b.conf" || c["0002-a.conf"] != known["a.conf"] || c["0000-stdin"] == "" {
		t.Errorf("named: %v %v", c, err)
	}
	// Two paths with one basename both count, in argument order.
	c, cleanup2, _ := namedConfs([]string{"/a/x.conf", "/b/x.conf"}, false, known, nil)
	defer cleanup2()
	if len(c) != 2 {
		t.Errorf("same basename: %v", c)
	}
	if _, _, err := namedConfs([]string{"nope.conf"}, false, known, nil); err == nil {
		t.Error("an unknown basename was accepted")
	}
}

// --replace gives way to an administrator's file of the same name in a
// directory of higher precedence, as systemd's insert_replacement.
func TestReplaceConf(t *testing.T) {
	dirs := []string{"/usr/lib/sysusers.d", "/run/sysusers.d", "/etc/sysusers.d"}
	given := map[string]string{"stdin": "/tmp/x"}
	all := map[string]string{"foo.conf": "/usr/lib/sysusers.d/foo.conf", "bar.conf": "/usr/lib/sysusers.d/bar.conf"}
	got := confdir.Replace(all, dirs, "/usr/lib/sysusers.d/foo.conf", given)
	if got["foo.conf"] != "/tmp/x" || got["bar.conf"] == "" {
		t.Errorf("replacement: %v", got)
	}
	all = map[string]string{"foo.conf": "/etc/sysusers.d/foo.conf"}
	got = confdir.Replace(all, dirs, "/usr/lib/sysusers.d/foo.conf", given)
	if got["foo.conf"] != "/etc/sysusers.d/foo.conf" {
		t.Errorf("the /etc override lost to the replacement: %v", got)
	}
}

// TestParseLineQuotes: systemd-sysusers splits a line as
// extract_many_words(EXTRACT_UNQUOTE) does — single quotes as well as
// double, and a backslash taking the next character literally. Four
// packages on a stock system (avahi, dbus-broker, mariadb,
// NetworkManager-openconnect) single-quote the GECOS; each word of it
// became a column, useradd refused "invalid home directory" and the
// account was never created.
func TestParseLineQuotes(t *testing.T) {
	for _, tc := range []struct{ in, gecos, home, shell string }{
		{`u avahi 70 'Avahi mDNS/DNS-SD Stack' /var/run/avahi-daemon -`, "Avahi mDNS/DNS-SD Stack", "/var/run/avahi-daemon", ""},
		{`u dbus 81 'System Message Bus' - -`, "System Message Bus", "", ""},
		{`u x - "it's \"quoted\"" /h /s`, `it's "quoted"`, "/h", "/s"},
		{`u x - 'say "hi"' /h`, `say "hi"`, "/h", ""},
		{`u x - two\ words /h`, "two words", "/h", ""},
		{`u x - a"b c"d /h`, "ab cd", "/h", ""},
	} {
		e, err := parseLine(tc.in)
		if err != nil {
			t.Errorf("parse %q: %v", tc.in, err)
			continue
		}
		if e.gecos != tc.gecos || e.home != tc.home || e.shell != tc.shell {
			t.Errorf("parse %q: got gecos=%q home=%q shell=%q, want %q %q %q",
				tc.in, e.gecos, e.home, e.shell, tc.gecos, tc.home, tc.shell)
		}
	}
	for _, bad := range []string{`u x - "unterminated`, `u x - 'open /h`, `u x - trailing\`} {
		if _, err := parseLine(bad); err == nil {
			t.Errorf("parse %q: accepted, want an error as systemd-sysusers gives", bad)
		}
	}
}

// TestParseFileBadLineKeepsRest: systemd-sysusers logs a line it cannot
// parse and goes on with the file; the whole file used to be dropped, so
// one typo cost every account the file declared.
func TestParseFileBadLineKeepsRest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.conf")
	os.WriteFile(path, []byte("g one -\nu bad - \"unterminated\nu two -\n"), 0o644)
	var out, warn bytes.Buffer
	rc := runNamed(map[string]string{"x.conf": path}, true, &out, &warn)
	if got := out.String(); got != "would g one\nwould u two\n" {
		t.Errorf("planned %q, want g one and u two", got)
	}
	if rc != 1 || !strings.Contains(warn.String(), "x.conf:2:") {
		t.Errorf("rc = %d, warning %q, want 1 and one naming line 2", rc, warn.String())
	}
}

// TestUserAddArgsHome: sysusers.d(5) — a u line without a home directory
// gets "/", and one with a home directory has it simplified
// (path_simplify) and never created. useradd defaulted the first to
// /home/NAME, a directory that does not exist, for nobody, tss, tcpdump
// and the other home-less system accounts.
func TestUserAddArgsHome(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`u tss 59 "TPM" -`, "--home-dir / --no-create-home"},
		{`u sssd - "SSSD" /run/sssd/`, "--home-dir /run/sssd --no-create-home"},
		{`u x - - //var/./lib//x/.`, "--home-dir /var/lib/x --no-create-home"},
		{`u x - - /`, "--home-dir / --no-create-home"},
	} {
		e, err := parseLine(tc.in)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.in, err)
		}
		if got := strings.Join(userAddArgs(e), " "); !strings.Contains(got, tc.want) {
			t.Errorf("%q: useradd %s, want %s in it", tc.in, got, tc.want)
		}
	}
}

// TestDefaultDirsAsSystemd: systemd's CONF_PATHS("sysusers.d") is /etc,
// /run, /usr/local/lib, /usr/lib, highest precedence first;
// /usr/local/lib/sysusers.d was not read.
func TestDefaultDirsAsSystemd(t *testing.T) {
	want := []string{"/usr/lib/sysusers.d", "/usr/local/lib/sysusers.d", "/run/sysusers.d", "/etc/sysusers.d"}
	if strings.Join(defaultDirs, " ") != strings.Join(want, " ") {
		t.Errorf("defaultDirs = %v, want %v (lowest precedence first)", defaultDirs, want)
	}
}

// TestCredentialExtraLines: systemd-sysusers reads the credential
// sysusers.extra as one more configuration file, after the others.
func TestCredentialExtraLines(t *testing.T) {
	creds, dir := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(creds, "sysusers.extra"), []byte("g fromcred -\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "a.conf"), []byte("g fromfile -\n"), 0o644)
	t.Setenv("CREDENTIALS_DIRECTORY", creds)
	var out, warn bytes.Buffer
	runNamed(map[string]string{"a.conf": filepath.Join(dir, "a.conf")}, true, &out, &warn)
	if got := out.String(); got != "would g fromfile\nwould g fromcred\n" {
		t.Errorf("planned %q, want fromfile then fromcred (%s)", got, warn.String())
	}
}

// TestSuggestedIDAlreadyUsed: a u or g line's numeric ID is a
// suggestion. systemd-sysusers checks it (uid_is_ok, gid_is_ok) and,
// when another account already has it, says so and allocates one;
// useradd --uid and groupadd --gid failed "not unique" instead and the
// account was never created. Packages written for one distribution
// carry fixed IDs (avahi 70, tss 59) another may have given out.
func TestSuggestedIDAlreadyUsed(t *testing.T) {
	nssAccounts = map[string]bool{"group:59": true}
	t.Cleanup(func() { nssAccounts = map[string]bool{} })
	rc, cmds, stderr := runConfs(t, map[string]string{
		"a.conf": "u first 70 'First'\nu avahi 70 'Avahi'\ng tss 59\ng free 60\nu root2 0\n",
	})
	checkCmds(t, rc, cmds, stderr,
		"groupadd --system tss",
		"groupadd --system --gid 60 free",
		"groupadd --system --gid 70 first",
		"useradd --system --uid 70 --gid first --comment First --home-dir / --no-create-home --shell /sbin/nologin first",
		"groupadd --system avahi",
		"useradd --system --uid 998 --gid avahi --comment Avahi --home-dir / --no-create-home --shell /sbin/nologin avahi",
		"groupadd --system root2",
		"useradd --system --uid 997 --gid root2 --home-dir / --no-create-home --shell /sbin/nologin root2")
	for _, want := range []string{
		"Suggested group ID 59 for tss already used",
		"Suggested user ID 70 for avahi already used",
		"Suggested user ID 0 for root2 already used",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q lacks %q", stderr, want)
		}
	}
}

// A user with a fixed ID and no group gets a group of the same number,
// as systemd-sysusers gives it: "u nobody 65534" is 65534:65534. useradd
// --system numbered the group from the system range.
func TestOwnGroupHasTheUsersNumber(t *testing.T) {
	const tail = " --home-dir / --no-create-home --shell /sbin/nologin "
	rc, cmds, stderr := runConfs(t, map[string]string{
		"a.conf": "g taken 70\ng own 81\nu nobody 65534\nu clash 70\nu own 80\nu auto -\ng same 105\nu same -\n",
	})
	if !strings.Contains(stderr, "Suggested user ID 70 for clash already used") {
		t.Errorf("stderr: %s", stderr)
	}
	checkCmds(t, rc, cmds, stderr,
		"groupadd --system --gid 70 taken",
		"groupadd --system --gid 81 own",
		"groupadd --system --gid 105 same",
		"groupadd --system --gid 65534 nobody",
		"useradd --system --uid 65534 --gid nobody"+tail+"nobody",
		"groupadd --system clash",
		"useradd --system --uid 999 --gid clash"+tail+"clash",
		"useradd --system --uid 80 --gid own"+tail+"own",
		"groupadd --system auto",
		"useradd --system --uid 998 --gid auto"+tail+"auto",
		"useradd --system --uid 105 --gid same"+tail+"same")
}

// useradd makes the user's own group only where login.defs says so, or
// when told to. Elsewhere all accounts without a group of their name got
// useradd's default group, and shared what it may read and write.
func TestUserAlwaysGetsOwnGroup(t *testing.T) {
	resetIDs(t)
	rc, cmds, stderr := runConfs(t, map[string]string{"a.conf": "g other 70\nu one -\nu two 70\n"})
	if rc != 0 {
		t.Errorf("exit %d: %s", rc, stderr)
	}
	for _, name := range []string{"one", "two"} {
		if !fileHasName(groupFile, name) {
			t.Errorf("no group %s was made; commands: %q", name, cmds)
		}
	}
}

// The ID of a u line may be a path: the user takes that file's UID, and its
// group the file's GID, as in systemd-sysusers. The group got the UID's
// number, and the file was in a group nobody had.
func TestGroupOfThePath(t *testing.T) {
	f := filepath.Join(t.TempDir(), "f")
	os.WriteFile(f, nil, 0o644)
	oldDefs := loginDefsPath
	defer func() { loginDefsPath = oldDefs }()
	loginDefsPath = filepath.Join(t.TempDir(), "login.defs")
	os.WriteFile(loginDefsPath, []byte("SYS_GID_MAX 2000000000\n"), 0o644)
	resetIDs(t)
	want := strconv.Itoa(os.Getgid())
	if want == "0" {
		want = "" // root's group is no system one to take
	}
	if e, err := parseResolved("u svc " + f); err != nil || e.pathGID != want {
		t.Errorf("GID %q from the path (%v), want %q", e.pathGID, err, want)
	}
	os.WriteFile(loginDefsPath, []byte("SYS_GID_MAX 0\n"), 0o644)
	if e, _ := parseResolved("u svc " + f); e.pathGID != "" {
		t.Errorf("GID %q is above the range", e.pathGID)
	}

	runConfs(t, map[string]string{"a.conf": "g taken 601\n"})
	for _, c := range []struct{ name, uid, pathGID, want string }{
		{"both", "500", "600", "500:600"},
		{"notaken", "501", "601", "501:501"},
		{"onlygid", "", "602", "602:602"},
		{"another", "", "500", "999:999"}, // a UID already
	} {
		if err := applyUser(entry{kind: "u", name: c.name, idOrGid: c.uid, pathGID: c.pathGID}, io.Discard); err != nil {
			t.Fatal(err)
		}
		uid, gid, _, _ := fileUser(c.name)
		if got := uid + ":" + gid; got != c.want || groupGID(c.name) != gid {
			t.Errorf("%s: %s, group %s, want %s", c.name, got, groupGID(c.name), c.want)
		}
	}
}

// useradd writes the user before the group: on a full disk the user was
// there and the group was not, and no later run made it. A group left alone
// is the user's at the next run.
func TestGroupIsMadeBeforeItsUser(t *testing.T) {
	resetIDs(t)
	runConfs(t, nil)
	dir := filepath.Join(filepath.Dir(passwdFile), "sysusers.d")
	os.WriteFile(filepath.Join(dir, "a.conf"), []byte("u one -\nu two 70\nu! three -\n"), 0o644)
	fs := &fakeShadow{t: t}
	full := true
	runCmd = func(bin string, args ...string) error {
		if name := args[len(args)-1]; bin == "useradd" && !fileHasName(groupFile, name) {
			t.Errorf("useradd runs for %s before its group is there", name)
		}
		if bin == "useradd" && full {
			return errors.New("useradd: failure while writing changes to /etc/passwd")
		}
		return fs.run(bin, args...)
	}
	var out, errb bytes.Buffer
	if rc := run([]string{dir}, false, &out, &errb); rc != 1 {
		t.Errorf("exit %d, want 1", rc)
	}
	full = false
	if rc := run([]string{dir}, false, &out, &errb); rc != 0 {
		t.Errorf("exit %d: %s", rc, errb.String())
	}
	for _, name := range []string{"one", "two", "three"} {
		uid, gid, _, _ := fileUser(name)
		if uid == "" || gid != uid || groupGID(name) != gid {
			t.Errorf("%s: uid %q, gid %q, its group %q", name, uid, gid, groupGID(name))
		}
	}
}

// useradd --system ignores --expiredate, so a u! account was not locked:
// an SSH key still let it in.
func TestLockedUserExpires(t *testing.T) {
	const tail = " --home-dir / --no-create-home --shell /sbin/nologin "
	rc, cmds, stderr := runConfs(t, map[string]string{"a.conf": "u! svc -\n"})
	checkCmds(t, rc, cmds, stderr,
		"groupadd --system svc",
		"useradd --system --uid 999 --gid svc --comment "+unfinishedGECOS+tail+"svc",
		"usermod --expiredate 1 svc",
		"usermod --comment  --shell /sbin/nologin svc")
}

// A u! account whose lock failed, or was cut short, was taken for one that
// exists already by every later run, which left it open and said all was
// well. Until it is locked it has no login shell either.
func TestUnlockedAccountIsFinishedLater(t *testing.T) {
	runConfs(t, nil) // the scratch tree
	dir := filepath.Join(filepath.Dir(passwdFile), "sysusers.d")
	os.WriteFile(filepath.Join(dir, "a.conf"), []byte("u! svc 0 'A daemon' /srv /bin/sh\nu! other 0\nu! admins -\nu! remark -\n"), 0o644)
	fs := &fakeShadow{t: t, noExpiry: true}
	const others = "admins:x:500:500:Unlocked on purpose:/:/bin/sh\nremark:x:501:501:" + unfinishedGECOS + ":/:/bin/sh"
	fs.appendLine(passwdFile, others)
	runCmd = fs.run
	again := func(want int) {
		t.Helper()
		fs.argv = nil
		var out, errb bytes.Buffer
		if rc := run([]string{dir}, false, &out, &errb); rc != want {
			t.Errorf("exit %d, want %d; commands %q, stderr %s", rc, want, fs.argv, errb.String())
		}
	}
	again(1)
	if b, _ := os.ReadFile(passwdFile); strings.Count(string(b), unfinishedGECOS+":/:/sbin/nologin\n") != 2 {
		t.Errorf("a login shell on an account not locked yet:\n%s", b)
	}
	again(1)
	// useradd's order: on a full disk a user could be there without its
	// group and the shadow files.
	os.WriteFile(groupFile, []byte("root:x:0:\nnewer:x:998:\n"), 0o644)
	os.Remove(filepath.Join(filepath.Dir(passwdFile), "shadow"))
	fs.noExpiry = false
	again(0)
	if groupGID("svc") != "999" || groupGID("other") == "" || !slices.Contains(fs.argv, "usermod --gid other other") {
		t.Errorf("the groups were not made again: %q", fs.argv)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(passwdFile), "shadow")); err != nil {
		t.Error(err)
	}
	if !slices.Equal(fs.locked, []string{"svc", "other"}) {
		t.Errorf("locked %q, want svc and other", fs.locked)
	}
	b, _ := os.ReadFile(passwdFile)
	for _, want := range []string{":A daemon:/:/bin/sh\n", "other:x:998:998::/:/sbin/nologin\n", others + "\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("passwd lacks %q:\n%s", want, b)
		}
	}
	again(0)
	if len(fs.argv) != 0 {
		t.Errorf("a finished account was touched again: %q", fs.argv)
	}
}

// Its group may be there with another number, and its GID be another's.
func TestResumedAccountGetsItsGroup(t *testing.T) {
	runConfs(t, nil)
	dir := filepath.Join(filepath.Dir(passwdFile), "sysusers.d")
	os.WriteFile(filepath.Join(dir, "a.conf"), []byte("u! svc -\n"), 0o644)
	fs := &fakeShadow{t: t, noExpiry: true}
	runCmd = fs.run
	run([]string{dir}, false, io.Discard, io.Discard)
	os.WriteFile(groupFile, []byte("root:x:0:\nnewer:x:999:\nsvc:x:300:\n"), 0o644)
	fs.noExpiry, fs.argv = false, nil
	var errb bytes.Buffer
	if rc := run([]string{dir}, false, io.Discard, &errb); rc != 0 || !slices.Contains(fs.argv, "usermod --gid svc svc") {
		t.Errorf("exit %d, commands %q: %s", rc, fs.argv, errb.String())
	}
}

// With an empty /etc there is no shadow file: useradd kept the password
// field in passwd, and usermod refused to set an expiry date.
func TestShadowFilesAreMade(t *testing.T) {
	mode := func(name string) string {
		st, err := os.Stat(filepath.Join(filepath.Dir(passwdFile), name))
		if err != nil {
			return "missing"
		}
		return st.Mode().Perm().String()
	}
	const none = "----------"
	for _, c := range []struct{ conf, shadow, gshadow string }{
		{"u root -\n", "missing", "missing"}, // nothing to make
		{"g grp -\n", "missing", none},
		{"u svc -\n", none, none},
		{"u svc 70\n", none, none},
	} {
		runConfs(t, map[string]string{"a.conf": c.conf})
		if s, g := mode("shadow"), mode("gshadow"); s != c.shadow || g != c.gshadow {
			t.Errorf("%q: shadow %s, gshadow %s, want %s %s", c.conf, s, g, c.shadow, c.gshadow)
		}
	}
	// One that is there stays as it is.
	runConfs(t, nil)
	p := filepath.Join(filepath.Dir(passwdFile), "shadow")
	os.WriteFile(p, []byte("root:*:1::::::\n"), 0o640)
	if err := ensureShadow("shadow"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); len(b) == 0 || mode("shadow") != "-rw-r-----" {
		t.Errorf("the shadow file was changed: %q %s", b, mode("shadow"))
	}
}

// A user without an ID gets the number of the group of its name only when
// no other user has it, or, given a pool, is to get it.
func TestGroupsNumberAlreadyAUsers(t *testing.T) {
	const tail = " --home-dir / --no-create-home --shell /sbin/nologin "
	const group, other = "groupadd --system --gid 105 same", "useradd --system --uid 105 --gid same" + tail + "other"
	const free, taken = "useradd --system --uid 105 --gid same" + tail + "same", "useradd --system --gid same" + tail + "same"
	for _, c := range []struct {
		name, conf string
		nss        bool
		claimed    map[string]bool
		want       []string
	}{
		{"free", "g same 105\nu same -\n", false, nil, []string{group, free}},
		{"a user before it", "g same 105\nu other 105:same\nu same -\n", false, nil, []string{group, other, taken}},
		// First come, first served, as in systemd; an r line's pool is there
		// for the one without an ID.
		{"a user after it", "g same 105\nu same -\nu other 105\n", false, nil, []string{group, free, "groupadd --system other", "useradd --system --uid 999 --gid other" + tail + "other"}},
		{"a user after it and a pool", "r - 800-804\ng same 105\nu same -\nu other 105:same\n", false, nil,
			[]string{group, "useradd --system --uid 804 --gid same" + tail + "same", other}},
		{"an account elsewhere", "g same 105\nu same -\n", true, nil, []string{group, taken}},
		{"a path line", "g same 105\nu same -\n", false, map[string]bool{"u105": true}, []string{group, taken}},
	} {
		t.Run(c.name, func(t *testing.T) {
			resetIDs(t)
			if c.claimed != nil {
				claimedIDs = c.claimed
			}
			if c.nss {
				nssAccounts["passwd:105"] = true
				defer delete(nssAccounts, "passwd:105")
			}
			rc, cmds, stderr := runConfs(t, map[string]string{"a.conf": c.conf})
			checkCmds(t, rc, cmds, stderr, c.want...)
		})
	}
}

// A line over 64 KiB (bufio.Scanner's limit) in a sysusers.d file used
// to end the read, and with its error the whole file was dropped.
func TestParseFileLongLineKeepsRest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.conf")
	long := "# " + strings.Repeat("x", 100<<10) + "\n"
	os.WriteFile(path, []byte("g one -\n"+long+"g two -\n"), 0o644)
	var out, warn bytes.Buffer
	rc := runNamed(map[string]string{"x.conf": path}, true, &out, &warn)
	if got := out.String(); got != "would g one\nwould g two\n" || rc != 0 {
		t.Errorf("planned %q rc %d (%q), want g one and g two", got, rc, warn.String())
	}
}

// A group with very many members is a line over 64 KiB; the groups
// after it must still be found.
func TestFileHasNameAfterLongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "group")
	os.WriteFile(path, []byte("big:x:1:"+strings.Repeat("u,", 50<<10)+"\nlater:x:2:\n"), 0o644)
	if !fileHasName(path, "later") {
		t.Error("a group after a line over 64 KiB was not found")
	}
}

// A u line for UID 0 with no shell gets a login shell, as in
// systemd-sysusers (pick_shell); it used to get /sbin/nologin, which
// locked out the root account the line created.
func TestUserAddArgsRootShell(t *testing.T) {
	old := defaultRootShell
	defaultRootShell = func() string { return "/bin/sh" }
	defer func() { defaultRootShell = old }()
	e, _ := parseLine(`u root 0:0 "Super User" /root`)
	got := strings.Join(userAddArgs(e), " ")
	want := "--system --uid 0 --gid 0 --comment Super User --home-dir /root --no-create-home --shell /bin/sh root"
	if got != want {
		t.Errorf("useradd args:\n got %q\nwant %q", got, want)
	}
	// Another UID, and an explicit shell, are unchanged.
	e, _ = parseLine(`u svc 5`)
	if got := strings.Join(userAddArgs(e), " "); !strings.Contains(got, "--shell /sbin/nologin") {
		t.Errorf("useradd args: %q", got)
	}
	e, _ = parseLine(`u root 0 - - /bin/zsh`)
	if got := strings.Join(userAddArgs(e), " "); !strings.Contains(got, "--shell /bin/zsh") {
		t.Errorf("useradd args: %q", got)
	}
}

// With --root the shadow-utils get --root first, the files are the
// tree's, NSS is not asked, and a link in the tree does not leave it.
func TestRootTree(t *testing.T) {
	host := t.TempDir()
	root := filepath.Join(host, "tree")
	for _, d := range []string{"etc/sysusers.d", "usr/lib/sysusers.d", "srv"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, c string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "etc/passwd"), "root:x:0:0::/root:/bin/sh\n")
	write(filepath.Join(root, "etc/group"), "root:x:0:\n")
	write(filepath.Join(root, "etc/login.defs"), "SYS_UID_MAX 500\n")
	// A file outside the tree that a link inside it names absolutely.
	write(filepath.Join(host, "outside.conf"), "g leaked 1\n")
	write(filepath.Join(root, "usr/lib/sysusers.d/a.conf"), "g tree 400\n")
	if err := os.Symlink(filepath.Join(host, "outside.conf"), filepath.Join(root, "etc/sysusers.d/b.conf")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(root, "usr/lib/sysusers.d/c.conf"), "u svc - - /srv\ng %o 402\n")
	// os-release of the tree is a link with an absolute target.
	write(filepath.Join(root, "usr/lib/os-release"), "ID=treeos\n")
	if err := os.Symlink("/usr/lib/os-release", filepath.Join(root, "etc/os-release")); err != nil {
		t.Fatal(err)
	}

	oldP, oldG, oldL, oldD, oldLook, oldRun := passwdFile, groupFile, loginDefsPath, rootDir, lookPath, runCmd
	oldM, oldO := machineIDPath, osReleasePath
	t.Cleanup(func() {
		passwdFile, groupFile, loginDefsPath, rootDir, lookPath, runCmd = oldP, oldG, oldL, oldD, oldLook, oldRun
		machineIDPath, osReleasePath = oldM, oldO
	})
	if err := setRoot(root); err != nil {
		t.Fatal(err)
	}
	if passwdFile != filepath.Join(root, "etc/passwd") || loginDefsPath != filepath.Join(root, "etc/login.defs") {
		t.Fatalf("files: %s %s", passwdFile, loginDefsPath)
	}
	if got := withRoot([]string{"--system", "x"}); strings.Join(got, " ") != "--root "+root+" --system x" {
		t.Errorf("withRoot = %q", got)
	}
	if nssLookup("passwd", "root") {
		t.Error("NSS was asked under --root")
	}
	var seen []string
	lookPath = func(string) (string, error) { return "/fake", nil }
	runCmd = func(bin string, args ...string) error {
		seen = append(seen, bin+" "+strings.Join(args, " "))
		return nil
	}
	var out, errb bytes.Buffer
	rc := run(prefixDirs(rootDir, defaultDirs), false, &out, &errb)
	// The link to the host's file dangles inside the tree: one failure,
	// the rest applies.
	if rc != 1 || !strings.Contains(errb.String(), "b.conf") {
		t.Fatalf("rc=%d: %s", rc, errb.String())
	}
	joined := strings.Join(seen, "\n")
	if strings.Contains(joined, "leaked") {
		t.Errorf("a link led out of the root:\n%s", joined)
	}
	if !strings.Contains(joined, "groupadd --system --gid 402 treeos") {
		t.Errorf("%%o is not the tree's:\n%s", joined)
	}
	if !strings.Contains(joined, "groupadd --system --gid 400 tree") {
		t.Errorf("the tree's own file was not read:\n%s", joined)
	}
	// An ID given as a path is the owner of that path in the tree.
	write(filepath.Join(host, "owner"), "")
	if err := os.Symlink(filepath.Join(host, "owner"), filepath.Join(root, "srv/link")); err != nil {
		t.Fatal(err)
	}
	var st syscall.Stat_t
	if err := statInRoot("/srv/link", &st); err == nil {
		t.Error("statInRoot followed a link out of the tree")
	}
	if err := statInRoot("/srv", &st); err != nil {
		t.Errorf("statInRoot /srv: %v", err)
	}
}

// An ID that is no number is refused when the line is read, as
// systemd-sysusers does (its test unhappy-1), not left to useradd.
func TestParseLineRefusesBadID(t *testing.T) {
	for _, l := range []string{
		"u u1 9999999999 - -", "u u1 abc", "u u1 65535", "u u1 4294967295", "u u1 -5",
		"g g1 99999999999", "g g1 xyz", "u u1 100:65535", "u u1 100:-7",
	} {
		if _, err := parseLine(l); err == nil || !strings.Contains(err.Error(), "failed to parse") {
			t.Errorf("%q: %v, want a parse failure", l, err)
		}
	}
	for _, l := range []string{"u u1 100", "u u1 -", "u u1 100:wheel", "u u1 -:7", "g g1 0", "u u1 /nonexistent/path"} {
		if _, err := parseLine(l); err != nil {
			t.Errorf("%q: %v", l, err)
		}
	}
}

// One bad ID costs its line, not the file.
func TestBadIDKeepsTheRest(t *testing.T) {
	rc, cmds, stderr := runConfs(t, map[string]string{"a.conf": "u u1 9999999999\ng good 77\n"})
	if rc != 1 || !strings.Contains(stderr, "a.conf:1: failed to parse UID") {
		t.Errorf("rc=%d stderr=%s", rc, stderr)
	}
	if strings.Join(cmds, "|") != "groupadd --system --gid 77 good" {
		t.Errorf("cmds=%q", cmds)
	}
}

// A membership that is there runs no gpasswd: it writes the files anew also
// then, and so failed at every boot on a read-only /etc.
func TestMembershipAlreadyThere(t *testing.T) {
	oldG, oldL, oldR := groupFile, lookPath, runCmd
	t.Cleanup(func() { groupFile, lookPath, runCmd = oldG, oldL, oldR })
	groupFile = filepath.Join(t.TempDir(), "group")
	if err := os.WriteFile(groupFile, []byte("a:x:1:\naudio:x:2:mpd,alice\nsvc\nlast:x:3:bob\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lookPath = func(string) (string, error) { return "/fake", nil }
	for _, c := range []struct {
		user, group string
		run         bool
	}{{"mpd", "audio", false}, {"alice", "audio", false}, {"bob", "last", false},
		{"ali", "audio", true}, {"mpd", "a", true}, {"mpd", "svc", true}, {"mpd", "none", true}} {
		ran := false
		runCmd = func(string, ...string) error { ran = true; return nil }
		if err := applyMembership(entry{kind: "m", name: c.user, arg: c.group}); err != nil {
			t.Error(err)
		}
		if ran != c.run {
			t.Errorf("%s in %s: gpasswd run: %v, want %v", c.user, c.group, ran, c.run)
		}
	}
}

// parseResolved is parseLine with the path of an ID looked up.
func parseResolved(line string) (entry, error) {
	e, err := parseLine(line)
	resolvePath(&e)
	return e, err
}

// The ID of a file is taken only from where an ID could be allocated: the r
// lines, in whatever file they are, or else the system range, which has a
// lower end too.
func TestPathIDRange(t *testing.T) {
	f := filepath.Join(t.TempDir(), "f")
	os.WriteFile(f, nil, 0o644)
	uid, gid := os.Getuid(), os.Getgid()
	if uid < 2 || gid < 2 {
		t.Skip("needs a file of an ordinary user")
	}
	oldDefs := loginDefsPath
	defer func() { loginDefsPath = oldDefs }()
	loginDefsPath = filepath.Join(t.TempDir(), "login.defs")
	resetIDs(t)
	id := func(n, m int) string { return strconv.Itoa(n) + ":" + strconv.Itoa(m) }
	for _, c := range []struct {
		name, defs, ranges, want string
	}{
		{"system range", "SYS_UID_MAX 2000000000\nSYS_GID_MAX 2000000000\n", "", id(uid, gid)},
		{"below it", fmt.Sprintf("SYS_UID_MIN %d\nSYS_GID_MIN %d\nSYS_UID_MAX 2000000000\nSYS_GID_MAX 2000000000\n", uid+1, gid+1), "", ":"},
		{"r lines without it", "SYS_UID_MAX 2000000000\nSYS_GID_MAX 2000000000\n", "r - 400-410\n", "410:410"},
		{"r lines with it", "SYS_UID_MAX 0\nSYS_GID_MAX 0\n", fmt.Sprintf("r - 400-410\nr - %d\nr - %d\n", uid, gid), id(uid, gid)},
	} {
		claimedIDs, reservedIDs, idPool = map[string]bool{}, map[string]bool{}, nil
		os.WriteFile(loginDefsPath, []byte(c.defs), 0o644)
		if c.want == ":" {
			if e, _ := parseResolved("u svc " + f); e.idOrGid != "" || e.pathGID != "" {
				t.Errorf("%s: %q, %q", c.name, e.idOrGid, e.pathGID)
			}
			continue
		}
		runConfs(t, map[string]string{"a.conf": "u svc " + f + "\n", "z.conf": c.ranges})
		if u, g, _, _ := fileUser("svc"); u+":"+g != c.want {
			t.Errorf("%s: %s:%s, want %s", c.name, u, g, c.want)
		}
	}
}
