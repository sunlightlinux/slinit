package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func writeCred(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(dir), 0o400); err != nil {
		t.Fatal(err)
	}
	return p
}

// import-credential searches the same stores condition-credential does,
// in systemd's order, the first store with a name wins, and an import
// never replaces an explicit credential of the same name.
func TestImportCredentialsSearchOrderAndPrecedence(t *testing.T) {
	root := t.TempDir()
	etc, run, usr := filepath.Join(root, "etc"), filepath.Join(root, "run"), filepath.Join(root, "usr")
	saved := process.CredentialStores
	process.CredentialStores = []string{etc, run, usr}
	t.Cleanup(func() { process.CredentialStores = saved })
	t.Setenv("SYSTEM_CREDSTORE", "")
	own := filepath.Join(root, "own")
	t.Setenv("CREDENTIALS_DIRECTORY", own)

	writeCred(t, run, "db.token")          // only in /run: found (was missed)
	etcAPI := writeCred(t, etc, "api.key") // in /etc and /usr: /etc wins
	writeCred(t, usr, "api.key")
	ownBoot := writeCred(t, own, "boot.secret") // manager's own beats the stores
	writeCred(t, etc, "boot.secret")
	writeCred(t, etc, "explicit") // an explicit credential keeps its name

	explicit := []process.CredentialSource{{Name: "explicit", Value: "set-credential value"}}
	got := importCredentials(explicit, []string{"*"}, nil)

	byName := map[string]process.CredentialSource{}
	for _, c := range got {
		if _, dup := byName[c.Name]; dup {
			t.Errorf("credential %q appears twice: an import must not shadow or duplicate a name", c.Name)
		}
		byName[c.Name] = c
	}
	if c, ok := byName["db.token"]; !ok || filepath.Dir(c.Path) != run {
		t.Errorf("db.token in /run/credstore not imported: %+v", c)
	}
	if byName["api.key"].Path != etcAPI {
		t.Errorf("api.key = %s, want the /etc copy %s", byName["api.key"].Path, etcAPI)
	}
	if byName["boot.secret"].Path != ownBoot {
		t.Errorf("boot.secret = %s, want slinit's own %s", byName["boot.secret"].Path, ownBoot)
	}
	if c := byName["explicit"]; c.Value != "set-credential value" || c.Path != "" {
		t.Errorf("explicit credential replaced by an import: %+v", c)
	}
}

func TestImportCredentialsOverrideAndNoGlobs(t *testing.T) {
	root := t.TempDir()
	one := filepath.Join(root, "one")
	writeCred(t, one, "x")
	writeCred(t, filepath.Join(root, "other"), "y")
	saved := process.CredentialStores
	process.CredentialStores = []string{filepath.Join(root, "other")}
	t.Cleanup(func() { process.CredentialStores = saved })
	t.Setenv("CREDENTIALS_DIRECTORY", "")

	// $SYSTEM_CREDSTORE replaces the store list with one directory.
	t.Setenv("SYSTEM_CREDSTORE", one)
	got := importCredentials(nil, []string{"*"}, nil)
	if len(got) != 1 || got[0].Name != "x" {
		t.Errorf("with SYSTEM_CREDSTORE=%s: %+v, want only x", one, got)
	}
	// No globs: the explicit list comes back as it was.
	explicit := []process.CredentialSource{{Name: "a", Value: "1"}}
	if got := importCredentials(explicit, nil, nil); len(got) != 1 || got[0].Name != "a" {
		t.Errorf("no import-credential: %+v", got)
	}
}

// import-credential = GLOB:NEW renames what it imports as systemd's
// ImportCredential=GLOB:NEW does: a name becomes NEW, and a glob with a
// trailing * has the part before the * replaced by NEW. The first of a
// name, after renaming, is kept.
func TestImportCredentialsRename(t *testing.T) {
	root := t.TempDir()
	etc := filepath.Join(root, "etc")
	saved := process.CredentialStores
	process.CredentialStores = []string{etc}
	t.Cleanup(func() { process.CredentialStores = saved })
	t.Setenv("SYSTEM_CREDSTORE", "")
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	a1 := writeCred(t, etc, "tty.console.agetty.autologin")
	a2 := writeCred(t, etc, "tty.console.agetty.noclear")
	writeCred(t, etc, "tty.console.login.x")
	one := writeCred(t, etc, "my.original.cred")

	got := importCredentials(nil, []string{"tty.console.agetty.*:agetty.", "my.original.cred:my.renamed.cred", "tty.console.login.*"}, nil)
	byName := map[string]string{}
	for _, c := range got {
		byName[c.Name] = c.Path
	}
	want := map[string]string{
		"agetty.autologin": a1, "agetty.noclear": a2, "my.renamed.cred": one,
		"tty.console.login.x": filepath.Join(etc, "tty.console.login.x"),
	}
	if len(byName) != len(want) {
		t.Errorf("credentials %v, want %v", byName, want)
	}
	for n, p := range want {
		if byName[n] != p {
			t.Errorf("%s = %q, want %q (all: %v)", n, byName[n], p, byName)
		}
	}
	// Two renamed to one name: the first is kept.
	writeCred(t, etc, "p.one")
	writeCred(t, etc, "q.one")
	got = importCredentials(nil, []string{"p.*:x.", "q.*:x."}, nil)
	if len(got) != 1 || got[0].Name != "x.one" || filepath.Base(got[0].Path) != "p.one" {
		t.Errorf("a name taken twice after renaming: %+v", got)
	}
	// A renamed name that is no credential name is skipped.
	got = importCredentials(nil, []string{"p.*:a/"}, nil)
	if len(got) != 0 {
		t.Errorf("an invalid credential name imported: %+v", got)
	}
}

// A backslash is part of a credential's name, as in systemd's
// ImportCredential=; filepath.Glob took it for an escape and matched
// nothing. A pattern only slinit has (a ? or a [ ]) stays a glob.
func TestImportCredentialsBackslash(t *testing.T) {
	etc := filepath.Join(t.TempDir(), "etc")
	saved := process.CredentialStores
	process.CredentialStores = []string{etc}
	t.Cleanup(func() { process.CredentialStores = saved })
	t.Setenv("SYSTEM_CREDSTORE", "")
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	writeCred(t, etc, `net\x2d.one`)
	writeCred(t, etc, "plain1")
	for pat, want := range map[string]string{
		`net\x2d.*`:     `net\x2d.one`,
		`net\x2d.one`:   `net\x2d.one`,
		`net\x2d.*:n.`:  "n.one",
		`net\x2d.one:n`: "n",
		"plain?":        "plain1",
		"plai[n]1":      "plain1",
		"plain":         "",
	} {
		got := importCredentials(nil, []string{pat}, nil)
		switch {
		case want == "" && len(got) != 0:
			t.Errorf("%s imported %+v", pat, got)
		case want != "" && (len(got) != 1 || got[0].Name != want):
			t.Errorf("%s: %+v, want %s", pat, got, want)
		}
	}
	// And the converter passes one on (systemd's ":" words read \\ as \).
	unit := filepath.Join(t.TempDir(), "svc.service")
	writeFile(t, unit, "[Service]\nExecStart=/bin/true\nImportCredential=net\\\\x2d.*\n")
	cfg, warns, err := ConvertSystemdUnit(unit)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	EmitSlinitFile(&b, cfg)
	if !strings.Contains(b.String(), `net\x2d.*`) {
		t.Errorf("not carried over: %v\n%s", warns, b.String())
	}
}

func TestImportCredentialParse(t *testing.T) {
	hdr := "type = process\ncommand = /bin/true\n"
	// A value with a colon that is no rename loaded before, as a pattern
	// that matched nothing (no credential name holds a colon in systemd),
	// so it is warned about and left out, never a load error.
	var ignored []string
	old := OnIgnoredSetting
	OnIgnoredSetting = func(svc, setting, value, reason string) { ignored = append(ignored, setting+"="+value) }
	defer func() { OnIgnoredSetting = old }()
	for _, tc := range []struct {
		src  string
		want []string
		bad  bool // warned about and left out
	}{
		{"import-credential = a.*\n", []string{"a.*"}, false},
		{"import-credential = a.*:b.\nimport-credential += c:d\n", []string{"a.*:b.", "c:d"}, false},
		{"import-credential = a?c:b\n", nil, true},   // a rename takes a name or one trailing *
		{"import-credential = a[b]:c\n", nil, true},  //
		{"import-credential = a*b:c\n", nil, true},   //
		{"import-credential = :b\n", nil, true},      // no glob
		{"import-credential = a.*:b/c\n", nil, true}, // not a credential name
		{"import-credential = a.*\nimport-credential += x?:y\n", []string{"a.*"}, true},
	} {
		ignored = nil
		d, err := Parse(strings.NewReader(hdr+tc.src), "x", "x")
		if err != nil || !slices.Equal(d.ImportCredentials, tc.want) {
			t.Errorf("%q: %v %q, want %q and no error", tc.src, err, d.ImportCredentials, tc.want)
		}
		if tc.bad != (len(ignored) > 0) {
			t.Errorf("%q: warned %v, want %v", tc.src, ignored, tc.bad)
		}
	}
}

// A store that cannot be read is named when the service is loaded; the
// service went without its credential and nothing said so. One that is not
// there, or that a user's own slinit may not read, is as before.
func TestImportCredentialUnreadableStore(t *testing.T) {
	root := t.TempDir()
	bad, good := filepath.Join(root, "bad"), filepath.Join(root, "good")
	writeCred(t, bad, "api.key")
	writeCred(t, good, "db.key")
	saved := process.CredentialStores
	process.CredentialStores = []string{bad, filepath.Join(root, "absent"), good}
	errOpen := error(syscall.EMFILE)
	readCredDir = func(dir string) ([]os.DirEntry, error) {
		if dir == bad {
			return nil, &os.PathError{Op: "open", Path: dir, Err: errOpen}
		}
		return os.ReadDir(dir)
	}
	var got []string
	oldWarn := OnServiceWarning
	OnServiceWarning = func(svc, msg string) { got = append(got, svc+": "+msg) }
	t.Cleanup(func() {
		process.CredentialStores, readCredDir, OnServiceWarning = saved, os.ReadDir, oldWarn
	})
	t.Setenv("SYSTEM_CREDSTORE", "")
	t.Setenv("CREDENTIALS_DIRECTORY", "")

	load := func(name string) {
		t.Helper()
		got = nil
		dir := t.TempDir()
		writeServiceFile(t, dir, name, "type = process\ncommand = /bin/true\n"+
			"import-credential = api.*\nimport-credential += db.*\nimport-credential += [a-z]zz\n")
		ss := service.NewServiceSet(&testReloadLogger{})
		loader := NewDirLoader(ss, []string{dir})
		ss.SetLoader(loader)
		if _, err := loader.LoadService(name); err != nil {
			t.Fatal(err)
		}
	}
	load("svc")
	if len(got) != 1 || !strings.HasPrefix(got[0], "svc: import-credential: ") || !strings.Contains(got[0], bad) {
		t.Errorf("warnings %q, want one, naming %s", got, bad)
	}
	errOpen = syscall.EACCES
	load("user")
	if want := os.Geteuid() == 0; (len(got) == 1) != want {
		t.Errorf("no permission: warnings %q, want one: %v", got, want)
	}
	// Either kind of pattern notices.
	errOpen, got = syscall.EIO, nil
	for _, pat := range []string{"api.*", "[a-z]zz"} {
		importCredentials(nil, []string{pat}, func(string, error) { got = append(got, pat) })
	}
	if len(got) != 2 {
		t.Errorf("unreadable for %q only", got)
	}
	creds := importCredentials(nil, []string{"db.*"}, func(string, error) {})
	if len(creds) != 1 || creds[0].Name != "db.key" {
		t.Errorf("the store that can be read gave %+v", creds)
	}
}
