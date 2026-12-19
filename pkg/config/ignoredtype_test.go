package config

import (
	"sort"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// What only a process service acts on is named when another type has it.
func TestSettingsOfAnotherTypeAreReported(t *testing.T) {
	lines := map[string]string{
		"env-dir":             "/etc/x.env.d",
		"env-generator":       "/bin/gen",
		"start-delay":         "5",
		"start-when-idle":     "yes",
		"ready-check-command": "/bin/true",
		"pre-stop-hook":       "/bin/true",
		"control-command-HUP": "/bin/true",
		"healthcheck-command": "/bin/true",
		"cron-command":        "/bin/true",
		"vtty":                "yes",
		"stderr-logfile":      "/run/x.err",
		"output-logger":       "/bin/cat",
		"error-logger":        "/bin/cat",
		"exit-type":           "cgroup",
	}
	load := func(typ, body string) string {
		t.Helper()
		var got []string
		old := OnIgnoredSetting
		defer func() { OnIgnoredSetting = old }()
		OnIgnoredSetting = func(_, setting, _, _ string) { got = append(got, setting) }
		dir := t.TempDir()
		text := "type = " + typ + "\ncommand = /bin/true\n" + body
		if typ == "bgprocess" {
			text += "pid-file = /run/x.pid\n"
		}
		writeServiceFile(t, dir, "x", text)
		set := service.NewServiceSet(&testReloadLogger{})
		dl := NewDirLoader(set, []string{dir})
		set.SetLoader(dl)
		if _, err := dl.LoadService("x"); err != nil {
			t.Fatalf("type = %s, %q: %v", typ, body, err)
		}
		sort.Strings(got)
		return strings.Join(got, " ")
	}
	for setting, value := range lines {
		line := setting + " = " + value + "\n"
		for _, typ := range []string{"scripted", "bgprocess", "process"} {
			want := setting
			if typ == "process" || (typ == "bgprocess" && setting == "exit-type") {
				want = "" // it works there
			}
			if got := load(typ, line); got != want {
				t.Errorf("type = %s, %s: reported %q, want %q", typ, setting, got, want)
			}
		}
	}
	for _, typ := range []string{"scripted", "bgprocess"} {
		if got := load(typ, ""); got != "" {
			t.Errorf("type = %s with none of them: reported %q", typ, got)
		}
	}
}
