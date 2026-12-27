package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type presetRoot struct {
	*presetter
	t       *testing.T
	svc     string
	presets []string
}

// newPresetRoot has a boot service with a waits-for.d, a unit directory and
// two directories of preset files, all the test's.
func newPresetRoot(t *testing.T, units, presets map[string]string) *presetRoot {
	t.Helper()
	root := t.TempDir()
	r := &presetRoot{t: t, svc: filepath.Join(root, "slinit.d"),
		presets: []string{filepath.Join(root, "etc-preset"), filepath.Join(root, "usr-preset")}}
	unitDir := filepath.Join(root, "units")
	write := func(p, text string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(r.svc, "boot"), "type = internal\nwaits-for.d: boot.d\n")
	write(filepath.Join(unitDir, ".keep"), "")
	for n, text := range units {
		write(filepath.Join(unitDir, n), text)
	}
	for n, text := range presets {
		write(filepath.Join(root, n), text)
	}
	r.presetter = &presetter{svcDirs: []string{r.svc}, unitDirs: []string{unitDir}, mode: "full"}
	oldQuiet := quiet
	quiet = true
	t.Cleanup(func() { quiet = oldQuiet })
	return r
}

func (r *presetRoot) enable(svcs ...string) {
	for _, s := range svcs {
		if err := r.link("", s, true); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *presetRoot) want(what string, rc, wantRC int, want ...string) {
	r.t.Helper()
	var got []string
	entries, _ := os.ReadDir(filepath.Join(r.svc, "boot.d"))
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if rc != wantRC || !slices.Equal(got, want) {
		r.t.Errorf("%s: exit %d with %q enabled, want %d with %q", what, rc, got, wantRC, want)
	}
}

const presetUnit = "[Service]\nExecStart=/bin/true\n"
const presetInstall = presetUnit + "[Install]\nWantedBy=multi-user.target\n"

func TestPreset(t *testing.T) {
	units := map[string]string{
		"on.service": presetInstall, "off.service": presetInstall, "left.service": presetInstall, "other.service": presetInstall,
		"static.service": presetUnit, "nightly.service": presetUnit,
		"nightly.timer": "[Timer]\nOnCalendar=daily\n[Install]\nWantedBy=timers.target\n",
		"srv-x.mount":   "[Mount]\nWhat=tmpfs\n[Install]\nWantedBy=local-fs.target\n",
		"tty@.service":  presetInstall + "DefaultInstance=tty1\n",
		"in@.service":   presetInstall,
	}
	presets := map[string]string{
		"etc-preset/10-a.preset": "# mine\nenable on.service\nenable nightly.timer\n",
		"usr-preset/10-a.preset": "disable on.service\n",
		"usr-preset/50-b.preset": "; vendor\ndisable on.*\nignore left.service\nenable in@.service one two\nenable tty@.service\nenable srv-*.mount\nbogus line\nenable\n",
		"usr-preset/99-z.preset": "disable *\n",
		"usr-preset/99-z.conf":   "enable *\n",
	}
	r := newPresetRoot(t, units, presets)
	r.enable("off", "left")
	r.want("one name", r.run([]string{"on"}, false, r.presets), 0, "left", "off", "on")
	r.want("units by suffix", r.run([]string{"off.service", "left.service", "nightly.service", "nightly.timer", "on.socket", "x.target"}, false, r.presets), 0,
		"left", "nightly", "on")
	r.want("templates", r.run([]string{"tty@.service", "in@.service", "in@three.service"}, false, r.presets), 0,
		"in@one", "in@two", "left", "nightly", "on", "tty@tty1")
	r.want("a static unit and none", r.run([]string{"static", "nosuch"}, false, r.presets), 1,
		"in@one", "in@two", "left", "nightly", "on", "tty@tty1")

	r = newPresetRoot(t, units, presets)
	r.enable("off", "left", "other")
	r.want("all", r.run(nil, true, r.presets), 0, "in@one", "in@two", "left", "nightly", "on", "srv-x.mount", "tty@tty1")

	r = newPresetRoot(t, units, presets)
	r.enable("off")
	r.mode = "enable-only"
	r.want("enable-only", r.run([]string{"on", "off"}, false, r.presets), 0, "off", "on")
	r.mode = "disable-only"
	r.want("disable-only", r.run([]string{"tty@", "off"}, false, r.presets), 0, "on")
}

// Without a rule systemd enables, the one asked for; every unit there is
// only on somebody's word.
func TestPresetWithoutRules(t *testing.T) {
	r := newPresetRoot(t, map[string]string{"a.service": presetInstall, "b.service": presetInstall}, nil)
	r.want("one", r.run([]string{"a.service"}, false, r.presets), 0, "a")
	r.want("all", r.run(nil, true, r.presets), 1, "a")
}

// A service without [Install] is enabled for its timer or path unit, and
// "disable *" for its own name does not take that back, in whichever order
// the two come.
func TestPresetAllOfTriggeredServices(t *testing.T) {
	r := newPresetRoot(t, map[string]string{
		"p.service": presetUnit, "p.path": "[Path]\nPathExists=/x\n[Install]\nWantedBy=paths.target\n",
		"t.service": presetUnit, "t.timer": "[Timer]\nOnCalendar=daily\n[Install]\nWantedBy=timers.target\n",
	}, map[string]string{"usr-preset/a.preset": "enable p.path\nenable t.timer\ndisable *\n"})
	r.want("all", r.run(nil, true, r.presets), 0, "p", "t")
}

// What the administrator has put in the unit's place stays theirs.
func TestPresetNativeAndMasked(t *testing.T) {
	r := newPresetRoot(t, map[string]string{"n.service": presetInstall, "m.service": presetInstall, "u.service": ""},
		map[string]string{"usr-preset/a.preset": "enable m.service\nenable u.service\ndisable *\n"})
	if err := os.WriteFile(filepath.Join(r.svc, "n"), []byte("type = internal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(r.svc, "m")); err != nil {
		t.Fatal(err)
	}
	r.enable("n")
	r.want("all", r.run(nil, true, r.presets), 0, "n")
	r.want("a masked one", r.run([]string{"m"}, false, r.presets), 0, "n")
	r.want("a masked unit", r.run([]string{"u"}, false, r.presets), 1, "n")
	r.want("by name", r.run([]string{"n"}, false, r.presets), 0)
}

// The disable of a template is that of all its enabled instances.
func TestPresetDisablesInstances(t *testing.T) {
	units := map[string]string{"in@.service": presetInstall, "in@own.service": presetInstall, "in@-own.service": presetInstall, "inn@.service": presetInstall}
	r := newPresetRoot(t, units, map[string]string{"usr-preset/a.preset": "enable in@own.service\nenable in@-own.service\ndisable *\n"})
	for _, n := range []string{"in@one", "in@two", "in@native", "in@own", "inn@one"} {
		r.enable(n)
	}
	if err := os.Rename(filepath.Join(r.svc, "boot.d/in@two"), filepath.Join(r.svc, "boot.d/in@two.service")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.svc, "in@native"), []byte("type = internal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.want("one instance", r.run([]string{"in@one.service"}, false, r.presets), 0, "in@native", "in@own", "in@two.service", "inn@one")
	r.enable("in@one")
	// Each file has its own turn, in@-own's before the template's.
	r.want("all", r.run(nil, true, r.presets), 0, "in@-own", "in@native", "in@own")
	r.enable("in@one", "inn@one")
	r.mode = "enable-only"
	r.want("enable-only", r.run([]string{"in@.service"}, false, r.presets), 0, "in@-own", "in@native", "in@one", "in@own", "inn@one")
	r.mode = "full"
	r.want("the template by name", r.run([]string{"in@.service"}, false, r.presets), 0, "in@native", "inn@one")
}

func TestParsePresetArgs(t *testing.T) {
	for args, want := range map[string]string{
		"a b": "full a,b", "--preset-mode=enable-only a": "enable-only a", "a --preset-mode disable-only": "disable-only a",
		"--preset-mode=some a": "error", "--preset-mode": "error", "--now a": "error", "--bogus a": "error",
	} {
		mode, names, err := parsePresetArgs(strings.Fields(args))
		got := mode + " " + strings.Join(names, ",")
		if err != nil {
			got = "error"
		}
		if got != want {
			t.Errorf("%q: %q, want %q", args, got, want)
		}
	}
}

func TestWithDefaultInstance(t *testing.T) {
	r := newPresetRoot(t, map[string]string{"tty@.service": presetInstall + "DefaultInstance=tty1\n", "in@.service": presetInstall}, nil)
	old := isEnabledUnitDirs
	defer func() { isEnabledUnitDirs = old }()
	isEnabledUnitDirs = func() []string { return r.unitDirs }
	for name, want := range map[string]string{"tty@": "tty@tty1", "tty@.service": "tty@tty1", "tty@x": "tty@x", "in@": "in@", "none@": "none@", "tty": "tty"} {
		if got := withDefaultInstance(name); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}
