package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A tree with every way unit directories say something about a unit: the
// files, other names, templates and instances, drop-ins of each kind,
// masks, dependency directories, and the sockets, timers and paths, of the
// service's name and of another. What is loaded from it is kept in
// testdata/unit-tree.txt, as 4.22 loaded it, so that a faster way to look
// the directories through is seen to find the same.
func TestLoadedUnitTree(t *testing.T) {
	root := t.TempDir()
	etc, run, lib := filepath.Join(root, "etc"), filepath.Join(root, "run"), filepath.Join(root, "lib")
	svc := func(desc, more string) string {
		return "[Unit]\nDescription=" + desc + "\n" + more + "[Service]\nExecStart=/bin/true\n"
	}
	env := func(v string) string { return "[Service]\nEnvironment=" + v + "\n" }
	for path, text := range map[string]string{
		// Other names, one hidden by a file and one by a mask.
		lib + "/broker.service":                 svc("broker", "Wants=dash-one-two.service\n"),
		etc + "/hidden.service":                 svc("a file of /etc", ""),
		etc + "/bus.service.d/override.conf":    env("BUS=etc"),
		lib + "/bus-old.service.d/10-old.conf":  env("OLD=lib"),
		lib + "/broker.service.d/10-x.conf":     env("X=lib"),
		run + "/broker.service.d/10-x.conf":     env("X=run"),
		lib + "/broker.service.d/20-mask.conf":  env("MASKED=no"),
		lib + "/service.d/10-all.conf":          env("ALL=lib"),
		lib + "/masked.service":                 svc("masked", ""),
		lib + "/dash-one-two.service":           svc("dashes", "After=broker.service\n"),
		lib + "/dash-.service.d/10-dash.conf":   env("DASH=1"),
		etc + "/dash-one-.service.d/10-d2.conf": env("DASH=2"),
		// Templates and instances.
		lib + "/getty@.service":                   svc("getty on %I", "After=broker.service\n"),
		lib + "/getty@tty3.service":               svc("a tty3 of its own", ""),
		lib + "/getty@.service.d/10-t.conf":       env("OF=template"),
		etc + "/getty@tty1.service.d/10-i.conf":   env("OF_INSTANCE=%i"),
		etc + "/console@.service.d/10-c.conf":     env("CONSOLE=%i"),
		etc + "/autovt@tty2.service.d/10-vt.conf": env("AUTOVT=2"),
		lib + "/getty@.timer":                     "[Timer]\nOnCalendar=hourly\n",
		lib + "/per@.service":                     svc("per connection", ""),
		lib + "/per.socket":                       "[Socket]\nListenStream=/run/per\nAccept=yes\n",
		lib + "/web.service":                      svc("web", "Requires=broker.service\n"),
		lib + "/web.socket":                       "[Socket]\nListenStream=/run/web\n",
		etc + "/web.socket.d/10-more.conf":        "[Socket]\nListenStream=/run/web2\n",
		lib + "/admin.socket":                     "[Socket]\nListenStream=/run/admin\nService=web.service\n",
		lib + "/job.service":                      svc("job", ""),
		lib + "/job.timer":                        "[Timer]\nOnCalendar=daily\n",
		etc + "/task.timer.d/10-when.conf":        "[Timer]\nOnCalendar=weekly\n",
		lib + "/nightly.timer":                    "[Timer]\nOnCalendar=daily\nUnit=job.service\n",
		lib + "/percent-job.timer":                "[Timer]\nOnCalendar=daily\nUnit=%J.service\n",
		lib + "/shadowed.timer":                   "[Timer]\nOnCalendar=daily\nUnit=job.service\n",
		etc + "/shadowed.timer":                   "[Timer]\nOnCalendar=daily\n",
		lib + "/watch.service":                    svc("watch", ""),
		lib + "/watch.path":                       "[Path]\nPathExists=/run/x\n",
		lib + "/watch2.path":                      "[Path]\nPathExists=/run/y\nUnit=watch.service\n",
		lib + "/boot.service":                     svc("boot", "Wants=bus.service\n"),
		etc + "/bus.service.requires/job.service": "", // no link: not one
		root + "/opt/outside.service":             svc("outside", ""),
		root + "/opt/web.service":                 svc("another web", ""),
		etc + "/mine.service.d/10-mine.conf":      env("MINE=1"),
		lib + "/outside.service.d/10-no.conf":     env("NOT=mine"),
	} {
		writeTree(t, path, text)
	}
	for path, to := range map[string]string{
		etc + "/bus.service":                           lib + "/broker.service",
		lib + "/bus-old.service":                       "bus-older.service",
		lib + "/bus-older.service":                     "broker.service",
		lib + "/hidden.service":                        "broker.service",
		etc + "/masked.service":                        "/dev/null",
		etc + "/broker.service.d/20-mask.conf":         "/dev/null",
		root + "/lib64":                                "lib",
		etc + "/web-too.service":                       "../lib64/web.service",
		lib + "/autovt@.service":                       "getty@.service",
		etc + "/console@tty1.service":                  lib + "/getty@.service",
		lib + "/task.service":                          "job.service",
		lib + "/task.timer":                            "job.timer",
		etc + "/mine.service":                          root + "/opt/outside.service",
		etc + "/foreign.service":                       root + "/opt/web.service",
		etc + "/loop-a.service":                        "loop-b.service",
		etc + "/loop-b.service":                        "loop-a.service",
		etc + "/boot.service.wants/getty@tty1.service": lib + "/getty@.service",
		etc + "/boot.service.wants/masked.service":     "/dev/null",
		etc + "/bus.service.requires/web.service":      lib + "/web.service",
		lib + "/getty@.service.upholds/watch.service":  "../watch.service",
	} {
		link(t, to, path)
	}
	for _, d := range []string{etc, run, lib} {
		ageDir(t, d)
	}

	var b strings.Builder
	old := OnSystemdUnitWarning
	t.Cleanup(func() { OnSystemdUnitWarning = old })
	OnSystemdUnitWarning = func(_, _, level, msg string) {
		if level == "WARN" {
			msg, _, _ = strings.Cut(msg, ",") // the rest is advice
			fmt.Fprintf(&b, "  WARN %s\n", msg)
		}
	}
	dl := NewDirLoader(service.NewServiceSet(&testReloadLogger{}), nil)
	dl.SetSystemdDirs([]string{etc, run, lib})
	for _, name := range []string{
		"boot", "broker", "bus", "bus-old", "bus-older", "hidden", "masked", "dash-one-two",
		"getty@tty1", "getty@tty2", "getty@tty3", "autovt@tty1", "autovt@tty2", "autovt@tty3",
		"console@tty1", "console@tty2", "per", "web", "web-too", "job", "task", "watch",
		"mine", "outside", "foreign", "loop-a", "none", "none@x",
	} {
		fmt.Fprintf(&b, "%s:\n", name)
		d, path, err := dl.Description(name)
		if err != nil {
			fmt.Fprintf(&b, "  error %v\n", err)
			continue
		}
		fmt.Fprintf(&b, "  from %s\n  description %s\n  environment %q\n", path, d.Description, d.Environment)
		fmt.Fprintf(&b, "  depends-on %q waits-for %q after %q optional %q\n", d.DependsOn, d.WaitsFor, d.After, d.AfterOptional)
		fmt.Fprintf(&b, "  sockets %q calendar %q paths %d manual %v\n", d.SocketPaths, d.StartOnCalendar, len(d.StartOnPaths), d.ManualStart)
		for _, u := range d.sources.units {
			fmt.Fprintf(&b, "  drop-ins of %s: %q\n", u.unit, u.list)
		}
	}
	got := strings.ReplaceAll(b.String(), root, "ROOT")
	want, err := os.ReadFile("testdata/unit-tree.txt")
	if err != nil {
		t.Fatal(err)
	}
	g, w := strings.Split(got, "\n"), strings.Split(string(want), "\n")
	for i := range max(len(g), len(w)) {
		if i >= len(g) || i >= len(w) || g[i] != w[i] {
			t.Fatalf("line %d differs from testdata/unit-tree.txt; loaded now:\n%s", i+1, got)
		}
	}
}
