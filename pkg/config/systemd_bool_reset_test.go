package config

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// convertServiceLines converts a unit with the given [Service] lines
// and returns the slinit file it emits.
func convertServiceLines(t *testing.T, lines string) (string, bool) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "u.service")
	if err := os.WriteFile(path, []byte("[Service]\nExecStart=/bin/true\n"+lines), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := ConvertSystemdUnit(path)
	if err != nil {
		return "", false // a confining directive slinit cannot apply refuses the unit
	}
	var b bytes.Buffer
	EmitSlinitFile(&b, cfg)
	_, out, _ := strings.Cut(b.String(), "\n")
	return out, true
}

// A boolean set to yes in a unit and to no in a later drop-in is no: for
// every directive, whose reading of yes and no differ, the later value
// wins whole. A value systemd cannot parse is ignored, so it leaves the
// earlier yes in force.
func TestSystemdBooleanLaterValueWins(t *testing.T) {
	keys := make([]string, 0, len(sdServiceRules))
	for k := range sdServiceRules {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var tested []string
	defer func() { t.Logf("%d booleans: %v", len(tested), tested) }()
	for _, k := range keys {
		yes, ok1 := convertServiceLines(t, k+"=yes\n")
		no, ok2 := convertServiceLines(t, k+"=no\n")
		if !ok1 || !ok2 || yes == no {
			continue
		}
		// A boolean reads true/on/1 as yes and false/off/0 as no; a list
		// or a string keeps the words.
		alt1, _ := convertServiceLines(t, k+"=on\n")
		alt2, _ := convertServiceLines(t, k+"=0\n")
		if alt1 != yes || alt2 != no {
			continue
		}
		tested = append(tested, k)
		if got, _ := convertServiceLines(t, k+"=yes\n"+k+"=no\n"); got != no {
			t.Errorf("%s=yes then %s=no:\n%s\nwant what %s=no alone gives:\n%s", k, k, got, k, no)
		}
		bogus, _ := convertServiceLines(t, k+"=maybe-not\n")
		if bogus != no && bogus != yes {
			continue // not a plain boolean
		}
		if got, _ := convertServiceLines(t, k+"=yes\n"+k+"=maybe-not\n"); got != yes {
			t.Errorf("%s=yes then %s=maybe-not:\n%s\nwant the yes output:\n%s", k, k, got, yes)
		}
	}
}

// The same for the confinement booleans, which the converter emits as
// separate settings; what counts is what the loaded service gets.
func TestSystemdConfinementBooleanLaterValueWins(t *testing.T) {
	get := map[string]func(*ServiceDescription) bool{
		"PrivateDevices":  func(d *ServiceDescription) bool { return d.PrivateDevices },
		"PrivateNetwork":  func(d *ServiceDescription) bool { return d.NamespaceNet },
		"NoNewPrivileges": func(d *ServiceDescription) bool { return d.NoNewPrivs },
		"PrivateTmp":      func(d *ServiceDescription) bool { return d.PrivateTmp },
	}
	for k, f := range get {
		load := func(lines string) bool {
			d, _ := loadSystemdDirect(t, "[Service]\nExecStart=/bin/true\n"+lines)
			return f(d)
		}
		if !load(k + "=yes\n") {
			t.Errorf("%s=yes does not turn the setting on", k)
		}
		if load(k + "=yes\n" + k + "=no\n") {
			t.Errorf("%s=yes then %s=no leaves it on", k, k)
		}
		if !load(k + "=no\n" + k + "=yes\n") {
			t.Errorf("%s=no then %s=yes leaves it off", k, k)
		}
		if !load(k + "=yes\n" + k + "=maybe-not\n") {
			t.Errorf("%s=yes then an unparseable value turns the protection off", k)
		}
	}
}
