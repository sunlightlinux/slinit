package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// What a target that the unit pulls in starts is named, and the unit's
// dependencies stay its own.
func TestSystemdTargetStartsNoted(t *testing.T) {
	dir := t.TempDir()
	const svc = "[Service]\nExecStart=/bin/true\n"
	for name, text := range map[string]string{
		"keygen@.target": "[Unit]\nWants=key@%i.service absent.service masked.service app.service\nRequires=more.target\nAfter=late.service\n",
		"more.target":    "[Unit]\nBindsTo=more.service keygen@a.target\n",
		"key@.service":   svc, "more.service": svc, "late.service": svc, "online.service": svc,
	} {
		writeUnit(t, dir, name, text)
	}
	if err := os.Symlink("/dev/null", filepath.Join(dir, "masked.service")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "keygen@a.target.wants"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../online.service", filepath.Join(dir, "keygen@a.target.wants", "online.service")); err != nil {
		t.Fatal(err)
	}
	for unit, want := range map[string]string{
		"Wants=keygen@a.target\nAfter=keygen@a.target\n": "keygen@a.target also starts key@a online more,",
		"Requires=keygen@a.target\n":                     "keygen@a.target also starts key@a online more,",
		"Wants=keygen@a.target more.service\n":           "keygen@a.target also starts key@a online,",
		"After=keygen@a.target\n":                        "",
		"Wants=none.target\n":                            "",
	} {
		writeUnit(t, dir, "app.service", "[Unit]\n"+unit+svc)
		cfg, warns, err := ConvertSystemdUnitIn(filepath.Join(dir, "app.service"), []string{dir})
		if err != nil {
			t.Fatalf("%q: %v", unit, err)
		}
		if deps := slices.Concat(cfg.waitsFor, cfg.wants, cfg.depends); len(deps) > 1 || slices.Contains(deps, "key@a") {
			t.Errorf("%q: depends on %q", unit, deps)
		}
		got := slices.ContainsFunc(warns, func(w SystemdWarning) bool {
			return w.Level == "NOTE" && strings.Contains(w.Msg, " also starts ") && (want == "" || strings.Contains(w.Msg, want))
		})
		if got != (want != "") {
			t.Errorf("%q: want note %q: %v", unit, want, warns)
		}
	}
}

// Of a target that starts many, the number and the first few are said.
func TestSystemdTargetStartsMany(t *testing.T) {
	for n, want := range map[int]string{
		5: "boot.target also starts s1 s2 s3 s4 s5, and slinit, which has no targets, does not: add `waits-for: NAME` for each that this service needs",
		6: "boot.target also starts 6 services (s1 s2 s3 ...), and slinit, which has no targets, does not: they are to be started from the boot service",
	} {
		dir := t.TempDir()
		target := "[Unit]\n"
		for i := 1; i <= n; i++ {
			s := fmt.Sprintf("s%d.service", i)
			writeUnit(t, dir, s, "[Service]\nExecStart=/bin/true\n")
			target += "Wants=" + s + "\n"
		}
		writeUnit(t, dir, "boot.target", target)
		writeUnit(t, dir, "app.service", "[Unit]\nRequires=boot.target\n[Service]\nExecStart=/bin/true\n")
		_, warns, err := ConvertSystemdUnitIn(filepath.Join(dir, "app.service"), []string{dir})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, w := range warns {
			if IsTargetStartsNote(w) {
				got = append(got, w.Msg)
			}
		}
		if len(got) != 1 || got[0] != want {
			t.Errorf("%d services: %q, want %q", n, got, want)
		}
	}
}
