package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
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
	got := importCredentials(explicit, []string{"*"})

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
	got := importCredentials(nil, []string{"*"})
	if len(got) != 1 || got[0].Name != "x" {
		t.Errorf("with SYSTEM_CREDSTORE=%s: %+v, want only x", one, got)
	}
	// No globs: the explicit list comes back as it was.
	explicit := []process.CredentialSource{{Name: "a", Value: "1"}}
	if got := importCredentials(explicit, nil); len(got) != 1 || got[0].Name != "a" {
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

	got := importCredentials(nil, []string{"tty.console.agetty.*:agetty.", "my.original.cred:my.renamed.cred", "tty.console.login.*"})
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
	got = importCredentials(nil, []string{"p.*:x.", "q.*:x."})
	if len(got) != 1 || got[0].Name != "x.one" || filepath.Base(got[0].Path) != "p.one" {
		t.Errorf("a name taken twice after renaming: %+v", got)
	}
	// A renamed name that is no credential name is skipped.
	got = importCredentials(nil, []string{"p.*:a/"})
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
		got := importCredentials(nil, []string{pat})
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
