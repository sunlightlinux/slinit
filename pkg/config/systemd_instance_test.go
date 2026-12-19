package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// instanceLoader is a loader that reads only systemd units, from dirs.
func instanceLoader(t *testing.T, dirs ...string) *DirLoader {
	t.Helper()
	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{t.TempDir()})
	dl.SetSystemdDirs(dirs)
	set.SetLoader(dl)
	return dl
}

// foo@bar is foo@.service with bar as its instance, wherever systemd has
// the specifiers of one.
func TestSystemdTemplateInstance(t *testing.T) {
	etc, lib := t.TempDir(), t.TempDir()
	writeUnit(t, lib, "dep@.service", "[Service]\nExecStart=/bin/dep\n")
	writeUnit(t, lib, "get-ty@.service", "[Unit]\nAfter=dep@%i.service\nBindsTo=run-%j@%i.service\n"+
		"[Service]\nExecStart=/bin/t %i %I %p %P %j %J %n %N %f\nEnvironment=TTY=%I\nUser=u%i\n")
	for _, d := range []string{"get-ty@.service.d", "get-ty@tty1.service.d"} {
		if err := os.Mkdir(filepath.Join(etc, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeUnit(t, etc, "get-ty@.service.d/a.conf", "[Service]\nEnvironment=A=template\n")
	writeUnit(t, etc, "get-ty@tty1.service.d/b.conf", "[Service]\nEnvironment=A=instance\n")
	dl := instanceLoader(t, etc, lib)

	for _, name := range []string{"get-ty@tty1", "get-ty@tty1.service"} {
		desc, path, err := dl.Description(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if filepath.Base(path) != "get-ty@.service" {
			t.Errorf("%s read from %s, want the template", name, path)
		}
		want := []string{"/bin/t", "tty1", "tty1", "get-ty", "get/ty", "ty", "ty",
			"get-ty@tty1.service", "get-ty@tty1", "/tty1"}
		if !slices.Equal(desc.Command, want) {
			t.Errorf("%s: command %q, want %q", name, desc.Command, want)
		}
		if desc.RunAs != "utty1" {
			t.Errorf("%s: run-as %q, want utty1", name, desc.RunAs)
		}
		if !slices.Contains(desc.Environment, "TTY=tty1") || !slices.Contains(desc.Environment, "A=instance") {
			t.Errorf("%s: environment %q, want TTY=tty1 and the instance's drop-in over the template's", name, desc.Environment)
		}
		if !slices.Contains(desc.After, "dep@tty1") || !slices.Contains(desc.DependsOn, "run-ty@tty1") {
			t.Errorf("%s: after %q depends-on %q, want dep@tty1 and run-ty@tty1", name, desc.After, desc.DependsOn)
		}
	}
	if desc, _, err := dl.Description("get-ty@tty2"); err != nil || !slices.Contains(desc.Environment, "A=template") {
		t.Errorf("get-ty@tty2: %v, want only the template's drop-in", err)
	}
	if _, _, err := dl.Description("get-ty@"); err == nil {
		t.Error("the template itself was read as a service")
	}
	// Instances systemd would not take.
	for _, name := range []string{"get-ty", "get-ty@a b", "get-ty@a$b", "get-ty@a\nb"} {
		if _, _, err := dl.Description(name); !errors.Is(err, ErrServiceNotFound) {
			t.Errorf("%q: %v, want not found", name, err)
		}
	}
}

// What an instance escapes stays inside the setting it is used in.
func TestSystemdInstanceEscapes(t *testing.T) {
	lib := t.TempDir()
	writeUnit(t, lib, "e@.service", "[Service]\nType=oneshot\nExecStart=/bin/e %i %I\nEnvironment=\"V=%I\"\n")
	writeUnit(t, lib, "d@.service", "[Service]\nType=oneshot\nExecStart=/bin/d\nDescription=x\nWorkingDirectory=%I\n[Unit]\nDescription=on %I\n")
	writeUnit(t, lib, "u@.service", "[Service]\nExecStart=/bin/u\nUser=%I\n")
	dl := instanceLoader(t, lib)
	for _, c := range []struct{ inst, value string }{
		{`srv-data`, "srv/data"},
		{`a\x20b`, "a b"},
		{`a\x24HOME`, "a$HOME"},
		{`a\x22b\x27c\x5cd`, `a"b'c\d`},
	} {
		desc, _, err := dl.Description("e@" + c.inst)
		if err != nil {
			t.Errorf("%s: %v", c.inst, err)
			continue
		}
		if want := []string{"/bin/e", c.inst, c.value}; !slices.Equal(desc.Command, want) {
			t.Errorf("%s: command %q, want %q", c.inst, desc.Command, want)
		}
		if !slices.Contains(desc.Environment, "V="+c.value) {
			t.Errorf("%s: environment %q, want V=%s", c.inst, desc.Environment, c.value)
		}
	}
	// A newline makes no second setting.
	for _, u := range []string{"e", "d"} {
		desc, _, err := dl.Description(u + `@a\x0arun-as\x20=\x20nobody`)
		if err == nil && desc.RunAs != "" {
			t.Errorf("%s: run-as %q came out of the instance", u, desc.RunAs)
		}
	}
	if desc, _, err := dl.Description(`u@root\x3awheel`); err == nil {
		t.Errorf("User=root:wheel accepted, run-as %q", desc.RunAs)
	}
}

// Files of the instance's own name win over the template, a mask of
// either is a mask, and a link to another template is another name.
func TestSystemdInstanceFiles(t *testing.T) {
	etc, lib := t.TempDir(), t.TempDir()
	writeUnit(t, lib, "g@.service", "[Service]\nExecStart=/bin/g %i\n")
	writeUnit(t, lib, "g@own.service", "[Service]\nExecStart=/bin/own %i\n")
	writeUnit(t, lib, "m@.service", "[Service]\nExecStart=/bin/m\n")
	link := func(target, path string) {
		t.Helper()
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	link("/dev/null", filepath.Join(etc, "g@off.service"))
	link("/dev/null", filepath.Join(etc, "m@.service"))
	link("g@.service", filepath.Join(lib, "auto@.service"))
	link(filepath.Join(lib, "g@.service"), filepath.Join(etc, "g@linked.service"))
	dl := instanceLoader(t, etc, lib)

	for name, want := range map[string]string{"g@a": "/bin/g a", "g@own": "/bin/own own", "g@linked": "/bin/g linked"} {
		svc, err := dl.LoadService(name)
		if err != nil || svc.Name() != name {
			t.Errorf("%s: %v, %v", name, svc, err)
			continue
		}
		if desc, _, err := dl.Description(name); err != nil || strings.Join(desc.Command, " ") != want {
			t.Errorf("%s: %v, want %s", name, err, want)
		}
	}
	for name, want := range map[string]bool{"g@off": true, "m@x": true, "g@a": false, "g@own": false, "none@x": false} {
		if got := dl.MaskedOnDisk(name); got != want {
			t.Errorf("MaskedOnDisk(%s) = %v, want %v", name, got, want)
		}
	}
	for _, name := range []string{"g@off", "m@x"} {
		if _, err := dl.LoadService(name); err == nil {
			t.Errorf("%s loaded though masked", name)
		}
	}
	if svc, err := dl.LoadService("auto@tty3"); err != nil || svc.Name() != "g@tty3" {
		t.Errorf("auto@tty3: %v, %v, want g@tty3", svc, err)
	}
}

// An instance takes the socket unit of its template when it has none of
// its own name.
func TestSystemdInstanceSocket(t *testing.T) {
	lib := t.TempDir()
	writeUnit(t, lib, "db@.service", "[Service]\nExecStart=/bin/db\n")
	writeUnit(t, lib, "db@.socket", "[Socket]\nListenStream=/run/db-%i.sock\n")
	writeUnit(t, lib, "db@two.socket", "[Socket]\nListenStream=/run/second.sock\n")
	dl := instanceLoader(t, lib)
	for name, want := range map[string]string{"db@one": "/run/db-one.sock", "db@two": "/run/second.sock"} {
		desc, _, err := dl.Description(name)
		if err != nil || !slices.Equal(desc.SocketPaths, []string{want}) {
			t.Errorf("%s: %v %v, want %s", name, desc, err, want)
		}
	}
}

// Whatever directive an instance's value is used in, a newline in it
// starts no line of its own in what slinit reads.
func TestSystemdInstanceNewlineEverywhere(t *testing.T) {
	const instance = `a\x0adescription\x20\x3d\x20forged`
	dir := t.TempDir()
	loaded := 0
	for _, d := range systemdDirectives(t) {
		section, k := d[0], d[1]
		for _, v := range []string{"%I", "/x/%I", "x%I.service", "file:/%I", "/a:/%I", "A=%I"} {
			unit := "[Service]\nExecStart=/bin/x\n[" + section + "]\n" + k + "=" + v + "\n"
			path := filepath.Join(dir, "t@.service")
			if err := os.WriteFile(path, []byte(unit), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, _, err := ConvertSystemdInstanceFor(nil, path, "t@"+instance, []string{dir})
			if err != nil {
				continue
			}
			loaded++
			var buf strings.Builder
			EmitSlinitFile(&buf, cfg)
			for _, line := range strings.Split(buf.String(), "\n") {
				if strings.HasPrefix(line, "description = forged") {
					t.Errorf("%s=%s: a line of its own in\n%s", k, v, buf.String())
				}
			}
		}
	}
	if loaded == 0 {
		t.Error("no unit was converted")
	}
}

// A link to an instance that only its template describes leads nowhere, and
// names that instance all the same.
func TestSystemdInstanceLinkWithoutFile(t *testing.T) {
	etc, lib := t.TempDir(), t.TempDir()
	for _, n := range []string{"yu", "al"} {
		writeUnit(t, lib, n+"@.service", "[Service]\nExecStart=/bin/"+n+" %i\n")
	}
	for name, to := range map[string]string{
		"al@3":    "yu@3.service",
		"bare@3":  filepath.Join(lib, "yu@3.service"),
		"al@4":    "yu@5.service",              // another instance
		"al@6":    "none@6.service",            // no such template
		"al@7":    "/nonexistent/yu@7.service", // not in a unit directory
		"gone@8":  "none@8.service",
		"other@9": "yu@9.timer",
	} {
		if err := os.Symlink(to, filepath.Join(etc, name+".service")); err != nil {
			t.Fatal(err)
		}
	}
	dl := instanceLoader(t, etc, lib)
	for name, want := range map[string]string{
		"al@3": "yu@3", "bare@3": "yu@3", "al@4": "al@4", "al@6": "al@6", "al@7": "al@7", "gone@8": "", "other@9": "",
	} {
		if got := dl.DescriptionExists(name); got != (want != "") {
			t.Errorf("DescriptionExists(%s) = %v", name, got)
		}
		svc, err := dl.LoadService(name)
		switch {
		case want == "" && err == nil:
			t.Errorf("%s loaded as %s", name, svc.Name())
		case want != "" && (err != nil || svc.Name() != want):
			t.Errorf("%s: %v, %v, want %s", name, svc, err, want)
		}
	}
}
