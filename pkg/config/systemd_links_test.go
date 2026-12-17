package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A timer, path or socket of another name that is for the service: slinit
// does not read it, which nothing said.
func TestSystemdForeignTriggerWarned(t *testing.T) {
	for _, c := range []struct {
		name  string
		units map[string]string
		svc   string
		warn  string // "" for no warning about a trigger
	}{
		{"timer", map[string]string{"nightly.timer": "[Timer]\nOnCalendar=daily\nUnit=foo.service\n"}, sockSvc,
			"nightly.timer starts this service"},
		{"path", map[string]string{"watch.path": "[Path]\nPathExists=/x\nUnit=foo.service\n"}, sockSvc,
			"watch.path starts this service"},
		{"socket", map[string]string{"ctl.socket": "[Socket]\nListenStream=/run/c\nService=foo.service\n"}, sockSvc,
			"ctl.socket is for this service"},
		{"socket in Sockets=", map[string]string{"ctl.socket": "[Socket]\nListenStream=/run/c\nService=foo.service\n"},
			sockSvc + "Sockets=ctl.socket\n", ""},
		{"specifier", map[string]string{"foo-x.timer": "[Timer]\nOnCalendar=daily\nUnit=%j.service\n", "a-foo.timer": "[Timer]\nUnit=%j.service\n"}, sockSvc,
			"a-foo.timer starts this service"},
		{"first Unit= counts", map[string]string{"n.timer": "[Timer]\nUnit=bar.service\nUnit=foo.service\n"}, sockSvc, ""},
		{"another", map[string]string{"n.timer": "[Timer]\nUnit=bar.service\n", "m.timer": "[Timer]\nOnCalendar=daily\n"}, sockSvc, ""},
		{"masked above", map[string]string{"n.timer": "[Timer]\nUnit=foo.service\n", "../etc/n.timer": ""}, sockSvc, ""},
		{"own", map[string]string{"foo.timer": "[Timer]\nOnCalendar=daily\nUnit=foo.service\n"}, sockSvc, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			lib, etc := filepath.Join(root, "lib"), filepath.Join(root, "etc")
			for _, d := range []string{lib, etc} {
				if err := os.Mkdir(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for n, text := range c.units {
				if err := os.WriteFile(filepath.Join(lib, n), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			p := writeUnit(t, lib, "foo.service", c.svc)
			// Twice: the second reads no directory again once it is cached.
			for range 2 {
				_, warns, err := ConvertSystemdUnitIn(p, []string{etc, lib})
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, w := range warns {
					if strings.Contains(w.Msg, "this service (") {
						got = append(got, w.Level+" "+w.Msg)
					}
				}
				if c.warn == "" && len(got) > 0 || c.warn != "" && (len(got) != 1 || !strings.HasPrefix(got[0], "WARN "+c.warn)) {
					t.Errorf("got %q, want %q", got, c.warn)
				}
			}
		})
	}
	// The service of the timer's own name is told too.
	dir := t.TempDir()
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=daily\nUnit=bar.service\n")
	_, warns := sockConvert(t, dir, sockSvc)
	if !sockWarned(warns, "bar.service is NOT started by it") {
		t.Errorf("foo: %v", warns)
	}
}

// A new unit in a directory already read is seen: the cached links go with
// the directory's modification time.
func TestTriggerLinksFollowTheDirectory(t *testing.T) {
	dir := t.TempDir()
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(dir, past, past); err != nil {
		t.Fatal(err)
	}
	if l := triggerLinksIn(dir); len(l) != 0 {
		t.Fatalf("links %v", l)
	}
	writeUnit(t, dir, "n.timer", "[Timer]\nUnit=foo.service\n")
	if l := triggerLinksIn(dir); len(l) != 1 {
		t.Errorf("after a new timer: links %v", l)
	}
}
