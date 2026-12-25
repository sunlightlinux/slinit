package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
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

// A socket unit that a Requires= names stands for the service its Service=
// names, its namesake only without one or where there is one.
func TestSystemdSocketOfAnotherService(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"x-admin.socket": "Service=x.service", "y.socket": "", "z-ctl@.socket": "Service=z@%i.service",
		"back.socket": "Service=x.service\nService=", "bad.socket": "Service=w.service\nService=nosuffix",
		"both.socket": "Service=x.service", "alias.socket": "Service=v2.service", "self.socket": "Service=me.service",
		"gone.socket": "Service=gone2.service",
	} {
		writeUnit(t, dir, name, "[Socket]\nListenStream=/run/"+name+"\n"+text+"\n")
	}
	for _, name := range []string{"x", "z@", "w", "both", "v"} {
		writeUnit(t, dir, name+".service", "[Service]\nExecStart=/bin/true\n")
	}
	p := writeUnit(t, dir, "u.service", "[Unit]\nRequires=x-admin.socket y.socket back.socket both.socket\n"+
		"BindsTo=z-ctl@1.socket bad.socket alias.socket self.socket gone.socket x.service\n"+
		"Wants=x-admin.socket\nAfter=x-admin.socket\n[Service]\nExecStart=/bin/true\n")
	for link, to := range map[string]string{"v2.service": "v.service", "me.service": "u.service"} {
		if err := os.Symlink(to, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	cfg, _, err := ConvertSystemdUnitIn(p, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(cfg.depends, " "), "x y back both z@1 w v self gone"; got != want {
		t.Errorf("depends-on: %q, want %q", got, want)
	}
	// systemd has the unit wait for the socket, not for its service, and a
	// service of the socket's name is none (dropSocketOnlyRefs).
	if got := strings.Join(cfg.waitsFor, " ") + "|" + strings.Join(cfg.after, " "); got != "|" {
		t.Errorf("waits-for|after: %q", got)
	}
}

// Through the loader: a required socket of another service no longer fails
// the load, and units that name each other through a socket load, as
// neither waits for the other's service in systemd.
func TestSystemdSocketOfAnotherServiceLoads(t *testing.T) {
	load := func(units map[string]string, first string) (service.Service, error) {
		root := t.TempDir()
		dir := filepath.Join(root, "units")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, text := range units {
			if to, ok := strings.CutPrefix(text, "-> "); ok {
				if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
				continue
			}
			writeUnit(t, dir, name, text)
		}
		_, dl, warned := cycleLoader(t, root)
		svc, err := dl.LoadService(first)
		if len(*warned) > 0 {
			t.Errorf("%s: %q", first, *warned)
		}
		return svc, err
	}
	const socket, run = "[Socket]\nListenStream=/run/b\nService=b.service\n", "[Service]\nExecStart=/bin/true\n"
	a, err := load(map[string]string{"b-ctl.socket": socket, "b.service": run,
		"a.service": "[Unit]\nRequires=b-ctl.socket\nAfter=b-ctl.socket\n" + run}, "a")
	if err != nil {
		t.Fatal(err)
	}
	if d := a.Record().Dependencies(); len(d) != 1 || d[0].To.Name() != "b" || d[0].DepType != service.DepRegular {
		t.Errorf("dependencies %+v, want depends-on b", d)
	}
	for _, back := range []string{"Wants=a.service\nAfter=a.service", "Requires=a.service\nAfter=a.service", "BindsTo=nothing.service"} {
		for _, first := range []string{"a", "b"} {
			if first == "b" && strings.HasPrefix(back, "BindsTo") {
				continue // refused by itself: nothing to a
			}
			if _, err := load(map[string]string{"b-ctl.socket": socket, "b.service": "[Unit]\n" + back + "\n" + run,
				"a.service": "[Unit]\nWants=b-ctl.socket\nAfter=b-ctl.socket\n" + run}, first); err != nil {
				t.Errorf("b: %q, loading %s: %v", back, first, err)
			}
		}
	}
	// b.service is a's other name.
	if _, err := load(map[string]string{"b-ctl.socket": socket, "a.service": "[Unit]\nWants=b-ctl.socket\nAfter=b-ctl.socket\n" + run,
		"b.service": "-> a.service"}, "a"); err != nil {
		t.Errorf("a socket of the unit's other name: %v", err)
	}
}
