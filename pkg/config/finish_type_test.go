package config

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// finish-command is run for type = process only. On a scripted or
// bgprocess service it loaded and never ran, without a word; loading
// one now reports it through the ignored-setting channel (the daemon's
// log, slinit-check's WARNING), and the service still loads.
func TestFinishCommandOnNonProcessTypeWarns(t *testing.T) {
	for _, c := range []struct {
		typ  string
		warn bool
	}{
		{"scripted", true},
		{"bgprocess", true},
		{"process", false},
	} {
		dir := t.TempDir()
		body := "type = " + c.typ + "\ncommand = /bin/true\nfinish-command = /bin/echo done\n"
		if c.typ == "bgprocess" {
			body += "pid-file = " + dir + "/pid\n"
		}
		writeServiceFile(t, dir, "svc", body)

		var got []string
		old := OnIgnoredSetting
		OnIgnoredSetting = func(svc, setting, value, reason string) {
			got = append(got, svc+"|"+setting+"|"+value+"|"+reason)
		}
		ss := service.NewServiceSet(&testReloadLogger{})
		loader := NewDirLoader(ss, []string{dir})
		ss.SetLoader(loader)
		_, err := loader.LoadService("svc")
		OnIgnoredSetting = old
		if err != nil {
			t.Fatalf("%s: load failed: %v", c.typ, err)
		}
		warned := false
		for _, g := range got {
			if strings.HasPrefix(g, "svc|finish-command|/bin/echo done|") &&
				strings.Contains(g, "type = process only") {
				warned = true
			}
		}
		if warned != c.warn {
			t.Errorf("type = %s: warned %v, want %v (reports %q)", c.typ, warned, c.warn, got)
		}
	}
}
