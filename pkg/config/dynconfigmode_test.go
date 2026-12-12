package config

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A dynamic-user service owns nothing in its configuration directory
// and reads it as "other". A configuration-directory-mode without o+rx
// makes a directory slinit creates unreadable for it: said at load (the
// daemon's log, slinit-check's WARNING), and the load goes on.
func TestDynamicUserConfigDirectoryModeWithoutOtherWarns(t *testing.T) {
	for _, c := range []struct {
		body string
		warn bool
	}{
		{"dynamic-user = yes\nconfiguration-directory = x\nconfiguration-directory-mode = 0700\n", true},
		{"dynamic-user = yes\nconfiguration-directory = x\nconfiguration-directory-mode = 0750\n", true},
		{"dynamic-user = yes\nconfiguration-directory = x\nconfiguration-directory-mode = 0754\n", true},
		{"dynamic-user = yes\nconfiguration-directory = x\nconfiguration-directory-mode = 0755\n", false},
		{"dynamic-user = yes\nconfiguration-directory = x\n", false},
		{"dynamic-user = yes\nconfiguration-directory-mode = 0700\n", false},
		{"dynamic-user = yes\nstate-directory = x\nstate-directory-mode = 0700\n", false},
		{"configuration-directory = x\nconfiguration-directory-mode = 0700\n", false},
	} {
		dir := t.TempDir()
		writeServiceFile(t, dir, "svc", "type = process\ncommand = /bin/true\n"+c.body)
		var got []string
		old := OnServiceWarning
		OnServiceWarning = func(svc, msg string) { got = append(got, svc+": "+msg) }
		ss := service.NewServiceSet(&testReloadLogger{})
		loader := NewDirLoader(ss, []string{dir})
		ss.SetLoader(loader)
		_, err := loader.LoadService("svc")
		OnServiceWarning = old
		if err != nil {
			t.Fatalf("%q: load failed: %v", c.body, err)
		}
		warned := false
		for _, g := range got {
			if strings.HasPrefix(g, "svc: configuration-directory-mode") && strings.Contains(g, "o+rx") {
				warned = true
			}
		}
		if warned != c.warn {
			t.Errorf("%q: warned %v, want %v (said %q)", c.body, warned, c.warn, got)
		}
	}
}
