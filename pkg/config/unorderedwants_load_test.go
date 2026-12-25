package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// rpc-statd wants rpc-statd-notify with no order between them;
// rpc-statd-notify is After=nfs-server, which wants and is After=rpc-statd.
// systemd has no loop there. The load was refused at nfs-server's edge
// back, before the Wants= could be made a wants:.
func TestUnorderedWantsLoopLoads(t *testing.T) {
	for _, first := range []string{"statd", "notify", "server"} {
		t.Run(first, func(t *testing.T) {
			root := t.TempDir()
			units, out := filepath.Join(root, "units"), filepath.Join(root, "out")
			run := func(n string) string {
				return "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/sh -c 'echo " + n + " >> " + out + "'\n"
			}
			writeUnit(t, units, "statd.service", "[Unit]\nWants=notify.service\n"+run("statd"))
			writeUnit(t, units, "notify.service", "[Unit]\nAfter=server.service\n"+run("notify"))
			writeUnit(t, units, "server.service", "[Unit]\nWants=statd.service notify.service\nAfter=statd.service\nBefore=notify.service\n"+run("server"))
			ss, dl, warned := cycleLoader(t, root)
			if _, err := dl.LoadService(first); err != nil {
				t.Fatalf("load: %v", err)
			}
			var all []service.Service
			for _, n := range []string{"statd", "server", "notify"} {
				s, err := dl.LoadService(n)
				if err != nil {
					t.Fatal(err)
				}
				all = append(all, s)
			}
			ss.StartService(all[1])
			waitStarted(t, all...)
			if got, _ := os.ReadFile(out); string(got) != "statd\nserver\nnotify\n" {
				t.Errorf("started in the order %q", got)
			}
			if len(*warned) != 0 {
				t.Errorf("an order was dropped: %v", *warned)
			}
			for _, s := range all {
				var err error
				ss.WithGraphLock(func() { _, err = dl.ReloadService(s) })
				if err != nil {
					t.Errorf("reload %s: %v", s.Name(), err)
				}
			}
			if onCycle(all, service.DependencyType.Waits) {
				t.Error("a reload closed the loop again")
			}
		})
	}
}

// The same with slinit files, where the wants: is written out.
func TestWantsLoopOfFilesLoads(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "slinit.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	for n, deps := range map[string]string{
		"statd": "wants: notify\n", "notify": "after: server\n", "server": "waits-for: statd\nafter: statd\n",
		// One that does wait: b for a, by the after: beside the wants:.
		"a": "wants: b\nafter: b\n", "b": "waits-for: a\n",
	} {
		writeServiceFile(t, filepath.Join(root, "slinit.d"), n, "type = internal\n"+deps)
	}
	for _, first := range []string{"statd", "notify", "server"} {
		_, dl, _ := cycleLoader(t, root)
		if _, err := dl.LoadService(first); err != nil {
			t.Errorf("load %s: %v", first, err)
		}
	}
	for _, first := range []string{"a", "b"} {
		_, dl, _ := cycleLoader(t, root)
		if _, err := dl.LoadService(first); err == nil || !strings.Contains(err.Error(), "cyclic dependency") {
			t.Errorf("load %s: %v, want the loop refused", first, err)
		}
	}
}

// A loop of dependencies is still refused, whichever way it is come upon,
// and one a failed load came by does not stay loaded.
func TestUnorderedWantsLoopOfDependenciesIsRefused(t *testing.T) {
	const svc = "[Service]\nExecStart=/bin/true\n"
	for name, units := range map[string]map[string]string{
		"three": {"a": "Wants=b.service\n", "b": "Wants=c.service\n", "c": "Wants=a.service\n"},
		"beside one that opens": {"a": "Wants=b.service\n", "b": "After=d.service\nWants=c.service\n",
			"c": "Wants=a.service\n", "d": "Wants=a.service\nAfter=a.service\n"},
		"then a failure": {"a": "Wants=b.service\nRequires=gone.service\n", "b": "Wants=c.service\n",
			"c": "Wants=d.service\n", "d": "Wants=b.service\n"},
	} {
		t.Run(name, func(t *testing.T) {
			for first := range units {
				root := t.TempDir()
				for n, u := range units {
					writeUnit(t, filepath.Join(root, "units"), n+".service", "[Unit]\n"+u+svc)
				}
				ss, dl, _ := cycleLoader(t, root)
				_, err := dl.LoadService(first)
				if err == nil {
					t.Errorf("%s loaded", first)
				} else if !strings.Contains(err.Error(), "cyclic dependency") && !strings.Contains(err.Error(), "gone") {
					t.Errorf("%s: %v", first, err)
				}
				var left []service.Service
				for n := range units {
					if s := ss.FindService(n, false); s != nil {
						left = append(left, s)
					}
				}
				if onCycle(left, service.DependencyType.Holds) {
					t.Errorf("%s: a loop stays loaded", first)
				}
			}
		})
	}
}

// A reload that brings a loop of dependencies in is refused, too.
func TestReloadRefusesNewWantsLoop(t *testing.T) {
	root := t.TempDir()
	units := filepath.Join(root, "units")
	const svc = "[Service]\nExecStart=/bin/true\n"
	writeUnit(t, units, "top.service", svc)
	writeUnit(t, units, "a.service", "[Unit]\nWants=b.service\n"+svc)
	writeUnit(t, units, "b.service", "[Unit]\nWants=c.service\n"+svc)
	writeUnit(t, units, "c.service", "[Unit]\nWants=a.service\n"+svc)
	ss, dl, _ := cycleLoader(t, root)
	top, err := dl.LoadService("top")
	if err != nil {
		t.Fatal(err)
	}
	writeUnit(t, units, "top.service", "[Unit]\nWants=a.service\n"+svc)
	ss.WithGraphLock(func() { _, err = dl.ReloadService(top) })
	if err == nil || !strings.Contains(err.Error(), "cyclic dependency") {
		t.Errorf("reload: %v, want the loop refused", err)
	}
	if ss.FindService("a", false) != nil || len(top.Record().Dependencies()) != 0 {
		t.Error("the refused reload left something behind")
	}
}

// An after: may lead back to the service that has it with no loop: here a
// waits for c, and b for both. The load was refused from a alone.
func TestAfterLeadingBackIsNoLoop(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "slinit.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	for n, deps := range map[string]string{
		"a": "after: c\n", "c": "before: b\n", "b": "waits-for: a\n",
		// A real one, still refused.
		"x": "after: z\n", "z": "before: y\nwaits-for: x\n", "y": "waits-for: x\n",
	} {
		writeServiceFile(t, filepath.Join(root, "slinit.d"), n, "type = internal\n"+deps)
	}
	for _, first := range []string{"a", "b", "c", "x", "y", "z"} {
		ss, dl, _ := cycleLoader(t, root)
		_, err := dl.LoadService(first)
		if first < "x" && err != nil {
			t.Errorf("load %s: %v", first, err)
		}
		if first >= "x" && (err == nil || !strings.Contains(err.Error(), "cyclic dependency")) {
			t.Errorf("load %s: %v, want the loop refused", first, err)
		}
		if first >= "x" && ss.FindService(first, false) != nil {
			t.Errorf("%s stays loaded", first)
		}
	}
}

// What the unit of a wanted service says counts as the loader reads it: not
// where the name is an alias of a service slinit has a description of, and
// not a reference to a name the other unit's own Alias= gives itself.
func TestUnorderedPullByAnotherName(t *testing.T) {
	for _, c := range []struct {
		name, unit, other, otherUnit, alias string
		native                              bool
		want                                service.DependencyType
	}{
		{"alias of a native service", "Requires=bus.service\n", "broker", "[Unit]\nAfter=app.service\n", "bus", true, service.DepRegular},
		{"alias of one that needs it", "Requires=bus.service\n", "broker", "[Unit]\nRequires=app.service\nAfter=app.service\n", "bus", true, service.DepRegular},
		{"alias, wanted", "Wants=bus.service\n", "broker", "[Unit]\nAfter=app.service\n", "bus", true, service.DepWaitsFor},
		{"alias of a unit", "Requires=bus.service\n", "broker", "[Unit]\nAfter=app.service\n", "bus", false, service.DepSoft},
		{"its own Alias=", "Wants=broker.service\n", "broker", "[Install]\nAlias=app.service\n[Unit]\nRequires=app.socket\nAfter=app.socket\n", "", false, service.DepWaitsFor},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			units := filepath.Join(root, "units")
			if err := os.Mkdir(filepath.Join(root, "slinit.d"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeUnit(t, units, "app.service", "[Unit]\n"+c.unit+"[Service]\nExecStart=/bin/true\n")
			writeUnit(t, units, c.other+".service", c.otherUnit+"[Service]\nExecStart=/bin/true\n")
			if c.alias != "" {
				if err := os.Symlink(c.other+".service", filepath.Join(units, c.alias+".service")); err != nil {
					t.Fatal(err)
				}
			}
			if c.native {
				writeServiceFile(t, filepath.Join(root, "slinit.d"), c.other, "type = internal\n")
			}
			ss, dl, _ := cycleLoader(t, root)
			app, err := dl.LoadService("app")
			if err != nil {
				t.Fatal(err)
			}
			other := ss.FindService(c.other, false)
			var got []service.DependencyType
			for _, d := range app.Record().Dependencies() {
				if d.To == other && !d.IsOnlyOrdering() {
					got = append(got, d.DepType)
				}
			}
			if !slices.Equal(got, []service.DependencyType{c.want}) {
				t.Errorf("edges %v, want %v", got, c.want)
			}
		})
	}
}
