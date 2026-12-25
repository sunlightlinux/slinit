package config

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A unit that pulls another in without an order between them, where the
// other one waits for it, does not wait: systemd has no loop there. Both
// as the loader reads the units and as converted files.
func TestSystemdUnorderedPullIsNoLoop(t *testing.T) {
	const oneshot = "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n"
	for _, c := range []struct {
		name, a, b   string // [Unit] of each; a is loaded
		aDeps, bDeps string // the edges wanted
		warned       string // the one that no longer starts the other
	}{
		{"nfs", "Requires=b.service\nAfter=b.service\n", "BindsTo=a.service\n",
			"depends-on b, after b", "stop-propagated-from a", "b"},
		{"cockpit", "Requires=b.socket\nAfter=b.socket\n", "BindsTo=a.service\n",
			"depends-on b, after b", "stop-propagated-from a", "b"},
		{"wanted back", "Requires=b.service\nAfter=b.service\n", "Wants=a.service\n", "depends-on b, after b", "", "b"},
		{"iscsid", "Requires=b.service\n", "After=a.service\n",
			"wants b, part-of b", "after a", ""},
		{"iscsid, bound", "BindsTo=b.service\n", "After=a.service\n",
			"wants b, stop-propagated-from b", "after a", ""},
		{"wickedd", "Wants=b.service\n", "After=a.service\n", "wants b", "after a", ""},
		{"twice", "Wants=b.service\nRequires=b.service\n", "After=a.service\n",
			"wants b, part-of b", "after a", ""},
		{"required back", "Requires=b.service\nAfter=b.service\n", "Requires=a.service\n", "depends-on b, after b", "part-of a", "b"},
		{"the other's order", "Requires=b.service\n", "Before=a.service\nBindsTo=a.service\n",
			"depends-on b", "stop-propagated-from a, before a", "b"},
		{"no loop", "Requires=b.service\n", "Before=c.service\n", "depends-on b", "before c", ""},
	} {
		for _, start := range []string{"a", "b"} {
			t.Run(c.name+", "+start+" first", func(t *testing.T) {
				dir, out := t.TempDir(), t.TempDir()
				writeUnit(t, dir, "a.service", "[Unit]\n"+c.a+oneshot)
				writeUnit(t, dir, "b.service", "[Unit]\n"+c.b+oneshot)
				writeUnit(t, dir, "c.service", oneshot)
				for unit, want := range map[string]string{"a": c.aDeps, "b": c.bDeps, "c": ""} {
					cfg, warns, err := ConvertSystemdUnitIn(filepath.Join(dir, unit+".service"), []string{dir})
					if err != nil {
						t.Fatal(err)
					}
					var got []string
					for _, l := range []struct {
						key  string
						refs []string
					}{{"depends-on", cfg.depends}, {"waits-for", cfg.waitsFor}, {"wants", cfg.wants},
						{"part-of", cfg.partOf}, {"stop-propagated-from", cfg.stopFrom}, {"after", cfg.after}, {"before", cfg.before}} {
						for _, r := range l.refs {
							got = append(got, l.key+" "+r)
						}
					}
					if g := strings.Join(got, ", "); g != want {
						t.Errorf("%s: %s, want %s", unit, g, want)
					}
					if warned := slices.ContainsFunc(warns, func(w SystemdWarning) bool {
						return w.Level == "WARN" && strings.Contains(w.Msg, "by itself, this one does not start a, ")
					}); warned != (unit == c.warned) {
						t.Errorf("%s: warned %v: %v", unit, warned, warns)
					}
					// Without a warning the file would lose the wait on a b that
					// slinit has a description of its own for.
					write := ""
					if strings.Contains(want, "wants ") {
						if write = "write `depends-on: b` instead"; !strings.Contains(want, "part-of") && !strings.Contains(want, "stop-prop") {
							write = "write `waits-for: b` instead"
						}
					}
					if told := slices.ContainsFunc(warns, func(w SystemdWarning) bool {
						return w.Level == "WARN" && strings.Contains(w.Msg, "a description of its own for") && strings.HasSuffix(w.Msg, write)
					}); told != (write != "") {
						t.Errorf("%s: want a warning %q: %v", unit, write, warns)
					}
					var buf bytes.Buffer
					EmitSlinitFile(&buf, cfg)
					if err := os.WriteFile(filepath.Join(out, unit), buf.Bytes(), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				var broken []string
				old := orderingCycleWarn
				orderingCycleWarn = func(msg string) { broken = append(broken, msg) }
				defer func() { orderingCycleWarn = old }()
				for _, from := range []string{"units", "files"} {
					ss := service.NewServiceSet(&testReloadLogger{})
					dl := NewDirLoader(ss, []string{out})
					if from == "units" {
						dl = NewDirLoader(ss, []string{filepath.Join(out, "none")})
						dl.SetSystemdDirs([]string{dir})
					}
					ss.SetLoader(dl)
					// Before= as well: the loader refuses that pair, as ever.
					refused := from == "units" && c.name == "the other's order"
					if _, err := dl.LoadService(start); (err != nil) != refused {
						t.Errorf("%s: error %v, want one: %v", from, err, refused)
					}
				}
				if len(broken) > 0 && c.name != "iscsid, bound" { // the loader's depends-on: stays
					t.Errorf("orderings dropped: %q", slices.Compact(broken))
				}
			})
		}
	}
}

// Two units that need each other, where one says Before= too, load from b
// thanks to a third one, and a starts b: that stays as it was.
func TestOrderedPullOfNeededPairIsKept(t *testing.T) {
	const run = "[Service]\nExecStart=/bin/sleep 1000\n"
	for first, loads := range map[string]bool{"a": false, "b": true} {
		t.Run(first+" first", func(t *testing.T) {
			root := t.TempDir()
			units := filepath.Join(root, "units")
			writeUnit(t, units, "a.service", "[Unit]\nRequires=b.service\nBefore=b.service\nWants=c.service\n"+run)
			writeUnit(t, units, "b.service", "[Unit]\nRequires=a.service\nBefore=c.service\n"+run)
			writeUnit(t, units, "c.service", run)
			ss, dl, warned := cycleLoader(t, root)
			if _, err := dl.LoadService(first); (err == nil) != loads {
				t.Fatalf("load: %v, want it to load: %v", err, loads)
			}
			if !loads {
				return
			}
			a, b := ss.FindService("a", false), ss.FindService("b", false)
			defer func() { ss.ForceStopService(a); ss.ForceStopService(b) }()
			ss.StartService(a)
			waitStarted(t, a, b)
			if len(*warned) != 0 {
				t.Errorf("an order was dropped: %v", *warned)
			}
		})
	}
}

// What reaches a, which pulls b in and starts first, from b: a restart of b
// brings a back, a stop stops it, and its own end or failure stops a only
// with BindsTo=, as in systemd.
func TestSystemdUnorderedPullLifecycle(t *testing.T) {
	const run = "[Service]\nExecStart=/bin/sleep 1000\n"
	for name, c := range map[string]struct {
		a, b    string // [Unit]
		restart bool   // a is up again after a restart of b
		crash   bool   // a stays up when b dies
		fail    bool   // a stays up when b does not start
	}{
		"Requires":           {"Requires=b.service\n", "After=a.service\n", true, true, true},
		"BindsTo":            {"BindsTo=b.service\n", "After=a.service\n", true, false, false},
		"Wants":              {"Wants=b.service\n", "After=a.service\n", true, true, true},
		"Requires, required": {"Requires=b.service\n", "Requires=a.service\nAfter=a.service\n", true, true, true},
		"Requires, wanted":   {"Requires=b.service\n", "Wants=a.service\nAfter=a.service\n", true, true, true},
		"BindsTo, required":  {"BindsTo=b.service\n", "Requires=a.service\nAfter=a.service\n", true, false, true},
		// systemd stops a in the two when b does not start, and has it back
		// after a restart: see finishUnorderedPull.
		"BindsTo, wanted": {"BindsTo=b.service\n", "Wants=a.service\nAfter=a.service\n", false, false, true},
	} {
		for _, op := range []string{"restart", "stop", "crash", "fail"} {
			t.Run(name+", "+op, func(t *testing.T) {
				root := t.TempDir()
				units := filepath.Join(root, "units")
				writeUnit(t, units, "a.service", "[Unit]\n"+c.a+run)
				bRun := run
				if op == "fail" {
					bRun = "[Service]\nType=oneshot\nExecStart=/bin/false\n"
				}
				writeUnit(t, units, "b.service", "[Unit]\n"+c.b+bRun)
				ss, dl, _ := cycleLoader(t, root)
				a, err := dl.LoadService("a")
				if err != nil {
					t.Fatal(err)
				}
				b, err := dl.LoadService("b")
				if err != nil {
					t.Fatal(err)
				}
				defer func() { ss.ForceStopService(a); ss.ForceStopService(b) }()
				wait := func(what string, ok func() bool) {
					t.Helper()
					for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
						if time.Now().After(end) {
							t.Fatalf("%s: a is %v, b is %v", what, a.State(), b.State())
						}
					}
				}
				state := func(s service.Service, want service.ServiceState) func() bool {
					return func() bool { return s.State() == want }
				}
				ss.StartService(a)
				ss.StartService(b)
				if op != "fail" {
					waitStarted(t, a, b)
				}
				aPID, bPID := a.PID(), b.PID()
				aWant := service.StateStopped
				switch op {
				case "restart":
					ss.RestartService(b)
					wait("b again", func() bool { return b.State() == service.StateStarted && b.PID() != bPID })
					if c.restart {
						wait("a again", func() bool {
							return a.State() == service.StateStarted && (a.PID() != aPID || name == "Wants")
						})
						wait("b after a", state(b, service.StateStarted))
						return
					}
				case "stop":
					ss.StopService(b)
					if name == "Wants" {
						aWant = service.StateStarted
					}
				case "crash":
					if err := syscall.Kill(bPID, syscall.SIGKILL); err != nil {
						t.Fatal(err)
					}
				case "fail":
					wait("b failed", func() (failed bool) {
						ss.WithGraphLock(func() { failed = b.Record().IsFailed() })
						return failed
					})
				}
				if op != "restart" {
					wait("b down", state(b, service.StateStopped))
				}
				if op == "crash" && c.crash || op == "fail" && c.fail {
					aWant = service.StateStarted
				}
				wait("a after "+op, state(a, aWant))
			})
		}
	}
}

// Where b is a slinit description, its unit file says nothing about it: a
// requires it, waits for it and starts it, whatever that file has.
func TestUnorderedPullOfNativeService(t *testing.T) {
	for name, bUnit := range map[string]string{
		"after":   "After=a.service\n",
		"pulls":   "Requires=a.service\nAfter=a.service\n",
		"no unit": "",
	} {
		for _, key := range []string{"Requires", "BindsTo", "Wants"} {
			t.Run(name+", "+key, func(t *testing.T) {
				root := t.TempDir()
				units, out := filepath.Join(root, "units"), filepath.Join(root, "out")
				const oneshot = "[Service]\nType=oneshot\nRemainAfterExit=yes\n"
				writeUnit(t, units, "a.service", "[Unit]\n"+key+"=b.service\n"+oneshot+"ExecStart=/bin/sh -c 'echo a >> "+out+"'\n")
				if bUnit != "" {
					writeUnit(t, units, "b.service", "[Unit]\n"+bUnit+oneshot+"ExecStart=/bin/true\n")
				}
				if err := os.Mkdir(filepath.Join(root, "slinit.d"), 0o755); err != nil {
					t.Fatal(err)
				}
				writeServiceFile(t, filepath.Join(root, "slinit.d"), "b", "type = scripted\ncommand = /bin/sh -c 'echo b >> "+out+"'\n")
				ss, dl, _ := cycleLoader(t, root)
				a, err := dl.LoadService("a")
				if err != nil {
					t.Fatal(err)
				}
				ss.StartService(a)
				waitStarted(t, a)
				if got, _ := os.ReadFile(out); string(got) != "b\na\n" {
					t.Errorf("started %q, want b, then a", got)
				}
			})
		}
	}
}
