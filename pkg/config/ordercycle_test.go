package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// cycleLoader loads services from slinit files in dir and systemd units
// in units, and collects the start-order cycle warnings.
func cycleLoader(t *testing.T, root string) (*service.ServiceSet, *DirLoader, *[]string) {
	t.Helper()
	var warned []string
	orig := orderingCycleWarn
	orderingCycleWarn = func(m string) { warned = append(warned, m) }
	t.Cleanup(func() { orderingCycleWarn = orig })
	ss := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(ss, []string{filepath.Join(root, "slinit.d")})
	dl.SetSystemdDirs([]string{filepath.Join(root, "units")})
	ss.SetLoader(dl)
	return ss, dl, &warned
}

func waitStarted(t *testing.T, svcs ...service.Service) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for _, s := range svcs {
		for s.State() != service.StateStarted {
			if time.Now().After(deadline) {
				t.Fatalf("%s is %v, want STARTED: a start-order cycle hangs it", s.Name(), s.State())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// wickedd has Wants=wickedd-nanny, wickedd-nanny After=wickedd: as a
// waits-for and an after:, the two wait for each other. wickedd's edge is
// made a wants: at load, and the nanny starts second, as in systemd.
func TestUnorderedWantsIsNoCycle(t *testing.T) {
	for _, first := range []string{"wickedd", "nanny"} {
		root := t.TempDir()
		units := filepath.Join(root, "units")
		out := filepath.Join(root, "out")
		writeUnit(t, units, "wickedd.service", "[Unit]\nWants=nanny.service\n[Service]\nType=oneshot\nRemainAfterExit=yes\n"+
			"ExecStart=/bin/sh -c 'sleep 0.3; echo w >> "+out+"'\n")
		writeUnit(t, units, "nanny.service", "[Unit]\nAfter=wickedd.service\n[Service]\nType=oneshot\nRemainAfterExit=yes\n"+
			"ExecStart=/bin/sh -c 'echo n >> "+out+"'\n")
		ss, dl, warned := cycleLoader(t, root)
		if _, err := dl.LoadService(first); err != nil {
			t.Fatal(err)
		}
		w, n := ss.FindService("wickedd", false), ss.FindService("nanny", false)
		if w == nil {
			// nanny: After= alone loads wickedd.
			t.Fatalf("%s first: wickedd is not loaded", first)
		}
		if findStartCycle(w) != nil || len(*warned) != 0 {
			t.Fatalf("%s first: cycle left %v, warnings %q", first, findStartCycle(w) != nil, *warned)
		}
		ss.StartService(w)
		waitStarted(t, w, n)
		if got, _ := os.ReadFile(out); string(got) != "w\nn\n" {
			t.Errorf("%s first: order %q, want w, n", first, got)
		}
		// A reload finds the unit's waits-for again and ends the same,
		// with nothing stopped on the way.
		var err error
		ss.WithGraphLock(func() { _, err = dl.ReloadService(w) })
		if err != nil {
			t.Fatal(err)
		}
		w = ss.FindService("wickedd", false)
		if findStartCycle(w) != nil || n.State() != service.StateStarted {
			t.Errorf("%s first: after a reload: cycle %v, nanny %v", first, findStartCycle(w) != nil, n.State())
		}
		ss.StopService(w)
		ss.StopService(n)
	}
}

// With Requires= and a third unit on the loop there is no such way out (of
// two, finishUnorderedPull has one): an after: is dropped at load with a
// warning, and all start.
func TestOrderingCycleOfSystemdUnitsIsBroken(t *testing.T) {
	root := t.TempDir()
	units := filepath.Join(root, "units")
	writeUnit(t, units, "wickedd.service", "[Unit]\nRequires=nanny.service\n[Service]\nExecStart=/bin/sleep 60\n")
	writeUnit(t, units, "nanny.service", "[Unit]\nAfter=mid.service\n[Service]\nExecStart=/bin/sleep 60\n")
	writeUnit(t, units, "mid.service", "[Unit]\nAfter=wickedd.service\n[Service]\nExecStart=/bin/sleep 60\n")
	ss, dl, warned := cycleLoader(t, root)
	w, err := dl.LoadService("wickedd")
	if err != nil {
		t.Fatal(err)
	}
	n := ss.FindService("nanny", false)
	if findStartCycle(w) != nil {
		t.Fatalf("a start-order cycle is still in the graph")
	}
	if len(*warned) != 1 || !strings.Contains((*warned)[0], "mid's `after: wickedd`") {
		t.Fatalf("warnings %q, want one naming mid's after: wickedd", *warned)
	}
	ss.StartService(w)
	defer func() { ss.StopService(w); ss.StopService(n) }()
	waitStarted(t, w, n)
}

// The udevd pattern: udevd Wants=creds, creds Before=udevd. Both edges
// put udevd after creds: no loop, nothing dropped.
func TestConsistentOrderFromBothEndsIsKept(t *testing.T) {
	root := t.TempDir()
	units := filepath.Join(root, "units")
	writeUnit(t, units, "udevd.service", "[Unit]\nWants=creds.service\n[Service]\nExecStart=/bin/sleep 60\n")
	writeUnit(t, units, "creds.service", "[Unit]\nBefore=udevd.service\n[Service]\nExecStart=/bin/sleep 60\n")
	ss, dl, warned := cycleLoader(t, root)
	u, err := dl.LoadService("udevd")
	if err != nil {
		t.Fatal(err)
	}
	if len(*warned) != 0 {
		t.Fatalf("warnings %q, want none", *warned)
	}
	var before bool
	for _, d := range u.Record().Dependencies() {
		before = before || (d.To.Name() == "creds" && d.DepType == service.DepBefore)
	}
	if !before {
		t.Errorf("creds' before: udevd was dropped: %v", u.Record().Dependencies())
	}
	c := ss.FindService("creds", false)
	ss.StartService(u)
	defer func() { ss.StopService(u); ss.StopService(c) }()
	waitStarted(t, u, c)
}

// One unit with Wants= and Before= on the same unit (auditd and
// audit-rules) starts it, and starts first. The before: used to be
// dropped, with the two in the wrong order.
func TestWantsAndBeforeOnOneUnit(t *testing.T) {
	var unitWarns []string
	origWarn := OnSystemdUnitWarning
	OnSystemdUnitWarning = func(svc, _, level, msg string) { unitWarns = append(unitWarns, svc+" "+level+" "+msg) }
	t.Cleanup(func() { OnSystemdUnitWarning = origWarn })
	root := t.TempDir()
	units := filepath.Join(root, "units")
	out := filepath.Join(root, "out")
	writeUnit(t, units, "a.service", "[Unit]\nWants=b.service\nBefore=b.service\n[Service]\nType=oneshot\nRemainAfterExit=yes\n"+
		"ExecStart=/bin/sh -c 'sleep 0.3; echo a >> "+out+"'\n")
	writeUnit(t, units, "b.service", "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/sh -c 'echo b >> "+out+"'\n")
	ss, dl, warned := cycleLoader(t, root)
	a, err := dl.LoadService("a")
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	if findStartCycle(a) != nil || len(*warned) != 0 {
		t.Fatalf("cycle left %v, cycle warnings %q", findStartCycle(a) != nil, *warned)
	}
	for _, w := range unitWarns {
		if strings.Contains(w, " WARN ") {
			t.Errorf("warned: %s", w)
		}
	}
	b := ss.FindService("b", false)
	ss.StartService(a)
	defer func() { ss.StopService(a); ss.StopService(b) }()
	waitStarted(t, a, b)
	if got, _ := os.ReadFile(out); string(got) != "a\nb\n" {
		t.Errorf("started in the order %q, want a, b", got)
	}
}

// wants: in a slinit file: the other service is started with this one,
// which does not wait for it; with before: here or after: there it
// starts second, whichever of the two loads first. A loop of services
// that hold each other up, or wait for each other, is still refused.
func TestNativeWants(t *testing.T) {
	load := func(t *testing.T, first, aLines, bLines string) (*service.ServiceSet, string, error) {
		root := t.TempDir()
		dir := filepath.Join(root, "slinit.d")
		os.MkdirAll(dir, 0o755)
		out := filepath.Join(root, "out")
		svc := func(name, sleep, lines string) {
			writeServiceFile(t, dir, name, "type = scripted\ncommand = /bin/sh -c \"sleep "+sleep+"; echo "+name+" >> "+out+"\"\n"+lines)
		}
		svc("a", "0.3", aLines)
		svc("b", "0", bLines)
		ss, dl, warned := cycleLoader(t, root)
		_, err := dl.LoadService(first)
		if err == nil && len(*warned) != 0 {
			t.Errorf("warnings %q", *warned)
		}
		return ss, out, err
	}
	for _, c := range []struct{ name, first, a, b, order string }{
		{"alone", "a", "wants: b\n", "", "b\na\n"},
		{"before", "a", "wants: b\nbefore: b\n", "", "a\nb\n"},
		{"after there", "a", "wants: b\n", "after: a\n", "a\nb\n"},
		{"after there, b first", "b", "wants: b\n", "after: a\n", "a\nb\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ss, out, err := load(t, c.first, c.a, c.b)
			if err != nil {
				t.Fatal(err)
			}
			a, b := ss.FindService("a", false), ss.FindService("b", false)
			ss.StartService(a)
			waitStarted(t, a, b)
			if got, _ := os.ReadFile(out); string(got) != c.order {
				t.Errorf("order %q, want %q", got, c.order)
			}
			// a's hold is the only one: b stops with it.
			ss.StopService(a)
			for i := 0; i < 200 && (a.State() != service.StateStopped || b.State() != service.StateStopped); i++ {
				time.Sleep(10 * time.Millisecond)
			}
			if a.State() != service.StateStopped || b.State() != service.StateStopped {
				t.Errorf("after the stop of a: a %v, b %v", a.State(), b.State())
			}
		})
	}
	for _, c := range []struct{ name, a, b string }{
		{"each wants the other", "wants: b\n", "wants: a\n"},
		{"wants and depends-on", "wants: b\n", "depends-on: a\n"},
		{"waits-for and before", "waits-for: b\nbefore: b\n", ""},
		{"itself", "wants: a\n", ""},
	} {
		ss, _, err := load(t, "a", c.a, c.b)
		if err == nil {
			t.Errorf("%s: loaded, want it refused as a cycle", c.name)
		}
		if ss.FindService("a", false) != nil {
			t.Errorf("%s: a refused loop left a loaded", c.name)
		}
	}
}

// A slinit file closing a loop with after: behind a dependency loaded
// first is refused, as dinit refuses it, and leaves nothing loaded that
// holds on to the refused services.
func TestNativeAfterCycleIsRefused(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "slinit.d")
	os.MkdirAll(dir, 0o755)
	writeServiceFile(t, dir, "y", "type = internal\ndepends-on: x\n")
	writeServiceFile(t, dir, "x", "type = internal\nafter: y\n")
	ss, dl, _ := cycleLoader(t, root)
	if _, err := dl.LoadService("y"); err == nil || !strings.Contains(err.Error(), "cyclic dependency") {
		t.Fatalf("err = %v, want a cyclic dependency y -> x -> y", err)
	}
	if ss.FindService("y", false) != nil || ss.FindService("x", false) != nil {
		t.Error("a refused loop left a service loaded")
	}
}

// A reload of a slinit file whose after: closes a loop is refused, as
// dinit refuses it; a systemd unit's is broken, as systemd breaks it.
func TestReloadClosingACycle(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "slinit.d")
	os.MkdirAll(dir, 0o755)
	writeServiceFile(t, dir, "y", "type = internal\ndepends-on: x\n")
	writeServiceFile(t, dir, "x", "type = internal\n")
	ss, dl, _ := cycleLoader(t, root)
	y, err := dl.LoadService("y")
	if err != nil {
		t.Fatal(err)
	}
	writeServiceFile(t, dir, "x", "type = internal\nafter: y\n")
	if _, err := dl.ReloadService(ss.FindService("x", false)); err == nil {
		t.Fatal("a slinit file's reload closing a loop was accepted")
	}
	if findStartCycle(y) != nil {
		t.Fatal("the refused reload left a loop")
	}

	root = t.TempDir()
	units := filepath.Join(root, "units")
	writeUnit(t, units, "wickedd.service", "[Unit]\nWants=nanny.service\n[Service]\nExecStart=/bin/sleep 60\n")
	writeUnit(t, units, "nanny.service", "[Service]\nExecStart=/bin/sleep 60\n")
	ss, dl, warned := cycleLoader(t, root)
	w, err := dl.LoadService("wickedd")
	if err != nil {
		t.Fatal(err)
	}
	writeUnit(t, units, "nanny.service", "[Unit]\nAfter=wickedd.service\n[Service]\nExecStart=/bin/sleep 60\n")
	if _, err := dl.ReloadService(ss.FindService("nanny", false)); err != nil {
		t.Fatalf("a unit's reload closing a loop was refused: %v", err)
	}
	if findStartCycle(w) != nil || len(*warned) != 0 {
		t.Fatalf("after a unit's reload: cycle left %v, warnings %q", findStartCycle(w) != nil, *warned)
	}
}

// dracut-cmdline: Before=dracut-pre-udev; dracut-pre-udev: Wants= and
// After=dracut-cmdline. The same order from both ends, no loop: loading
// dracut-cmdline loads dracut-pre-udev for its before:, whose waits-for
// back used to be refused as a cyclic dependency while dracut-cmdline
// was still loading.
func TestBeforeTargetWaitingBackIsNoCycle(t *testing.T) {
	root := t.TempDir()
	units := filepath.Join(root, "units")
	writeUnit(t, units, "cmdline.service", "[Unit]\nBefore=preudev.service\n[Service]\nExecStart=/bin/sleep 60\n")
	writeUnit(t, units, "preudev.service", "[Unit]\nWants=cmdline.service\nAfter=cmdline.service\n[Service]\nExecStart=/bin/sleep 60\n")
	ss, dl, warned := cycleLoader(t, root)
	c, err := dl.LoadService("cmdline")
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	if len(*warned) != 0 || findStartCycle(c) != nil {
		t.Fatalf("warnings %q", *warned)
	}
	p := ss.FindService("preudev", false)
	ss.StartService(p)
	defer func() { ss.StopService(p); ss.StopService(c) }()
	waitStarted(t, c, p)

	// The same in slinit files.
	root = t.TempDir()
	dir := filepath.Join(root, "slinit.d")
	os.MkdirAll(dir, 0o755)
	writeServiceFile(t, dir, "a", "type = internal\nbefore: b\n")
	writeServiceFile(t, dir, "b", "type = internal\nwaits-for: a\n")
	_, dl, _ = cycleLoader(t, root)
	if _, err := dl.LoadService("a"); err != nil {
		t.Fatalf("slinit files: refused: %v", err)
	}
}

// Loaded from the unit whose After= closes the loop, the loop is broken
// as when loaded from the other end, not refused.
func TestSystemdCycleLoadedFromEitherEnd(t *testing.T) {
	for _, first := range []string{"multipathd", "queueing"} {
		root := t.TempDir()
		units := filepath.Join(root, "units")
		writeUnit(t, units, "multipathd.service", "[Unit]\nRequires=queueing.service\n[Service]\nExecStart=/bin/sleep 60\n")
		writeUnit(t, units, "queueing.service", "[Unit]\nAfter=mid.service\n[Service]\nExecStart=/bin/sleep 60\n")
		writeUnit(t, units, "mid.service", "[Unit]\nAfter=multipathd.service\n[Service]\nExecStart=/bin/sleep 60\n")
		ss, dl, warned := cycleLoader(t, root)
		if _, err := dl.LoadService(first); err != nil {
			t.Fatalf("loaded from %s: refused: %v", first, err)
		}
		if findStartCycle(ss.FindService("multipathd", false)) != nil || len(*warned) != 1 {
			t.Fatalf("loaded from %s: warnings %q", first, *warned)
		}
	}
}

// Loading the before: target unmarks the service that declared it; a
// loop of dependencies closed in that window is still refused, and
// nothing that took an edge on a refused or failed service stays loaded
// with it.
func TestUnmarkedWindowCannotLeakACycleOrAnEdge(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "slinit.d")
	os.MkdirAll(filepath.Join(dir, "x.d"), 0o755)
	os.WriteFile(filepath.Join(dir, "x.d", "a"), nil, 0o644)
	writeServiceFile(t, dir, "x", "type = internal\nbefore: b\nwaits-for.d: x.d\n")
	writeServiceFile(t, dir, "b", "type = internal\ndepends-on: a\n")
	writeServiceFile(t, dir, "a", "type = internal\ndepends-on: x\n")
	ss, dl, _ := cycleLoader(t, root)
	if _, err := dl.LoadService("x"); err == nil {
		t.Fatal("a loop of dependencies (x -> a -> x) loaded")
	}
	for _, n := range []string{"x", "a", "b"} {
		if ss.FindService(n, false) != nil {
			t.Errorf("%s left loaded behind the refused loop", n)
		}
	}

	// x fails after b, its before: target, took a waits-for on it.
	root = t.TempDir()
	dir = filepath.Join(root, "slinit.d")
	os.MkdirAll(dir, 0o755)
	writeServiceFile(t, dir, "x", "type = internal\nbefore: b\nafter: missing\n")
	writeServiceFile(t, dir, "b", "type = internal\nwaits-for: x\n")
	ss, dl, _ = cycleLoader(t, root)
	if _, err := dl.LoadService("x"); err == nil {
		t.Fatal("x loaded with a missing after:")
	}
	if b := ss.FindService("b", false); b != nil {
		t.Fatalf("b stayed loaded holding %v", b.Record().Dependencies())
	}
}

// A loop a nested load brought in is broken even when the load that
// brought it fails.
func TestLoopBrokenWhenRootFails(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "slinit.d")
	os.MkdirAll(dir, 0o755)
	units := filepath.Join(root, "units")
	writeUnit(t, units, "wickedd.service", "[Unit]\nWants=nanny.service\n[Service]\nExecStart=/bin/sleep 60\n")
	writeUnit(t, units, "nanny.service", "[Unit]\nAfter=wickedd.service\n[Service]\nExecStart=/bin/sleep 60\n")
	writeServiceFile(t, dir, "r", "type = internal\nwaits-for: wickedd\nafter: missing\n")
	ss, dl, _ := cycleLoader(t, root)
	if _, err := dl.LoadService("r"); err == nil {
		t.Fatal("r loaded")
	}
	if w := ss.FindService("wickedd", false); w != nil && findStartCycle(w) != nil {
		t.Fatalf("loop left: %s", cycleString(findStartCycle(w)))
	}
}

// A unit's reload adding the Wants= that closes a loop with another
// unit's After= is broken, as loading the pair fresh breaks it.
func TestSystemdReloadAddingWantsBreaksTheLoop(t *testing.T) {
	root := t.TempDir()
	units := filepath.Join(root, "units")
	writeUnit(t, units, "wickedd.service", "[Service]\nExecStart=/bin/sleep 60\n")
	writeUnit(t, units, "nanny.service", "[Unit]\nAfter=wickedd.service\n[Service]\nExecStart=/bin/sleep 60\n")
	ss, dl, warned := cycleLoader(t, root)
	if _, err := dl.LoadService("nanny"); err != nil {
		t.Fatal(err)
	}
	writeUnit(t, units, "wickedd.service", "[Unit]\nWants=nanny.service\n[Service]\nExecStart=/bin/sleep 60\n")
	w, err := dl.ReloadService(ss.FindService("wickedd", false))
	if err != nil {
		t.Fatalf("reload refused: %v", err)
	}
	if findStartCycle(w) != nil || len(*warned) != 0 {
		t.Fatalf("cycle left %v, warnings %q", findStartCycle(w) != nil, *warned)
	}
}

// A failed reload leaves the service counted as the kind of description
// it still runs.
func TestFailedReloadKeepsTheUnitKind(t *testing.T) {
	root := t.TempDir()
	units := filepath.Join(root, "units")
	writeUnit(t, units, "n.service", "[Service]\nExecStart=/bin/sleep 60\n")
	dir := filepath.Join(root, "slinit.d")
	os.MkdirAll(dir, 0o755)
	ss, dl, _ := cycleLoader(t, root)
	if _, err := dl.LoadService("n"); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(units, "n.service"))
	if _, err := dl.ReloadService(ss.FindService("n", false)); err == nil {
		t.Fatal("reload of a removed unit succeeded")
	}
	if !dl.systemdLoaded["n"] {
		t.Error("a failed reload forgot n is a systemd unit")
	}
	// A slinit file that parses and is then refused (its depends-on
	// does not resolve) does not make n count as one either.
	writeServiceFile(t, dir, "n", "type = internal\ndepends-on: missing\n")
	if _, err := dl.ReloadService(ss.FindService("n", false)); err == nil {
		t.Fatal("reload onto a missing dependency succeeded")
	}
	if !dl.systemdLoaded["n"] {
		t.Error("a refused reload to a slinit file made n stop counting as a systemd unit")
	}
}

// A unit's before: that would take a service past MaxDepDepth is
// dropped, not installed past the limit.
func TestSystemdBeforeRespectsMaxDepth(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "slinit.d")
	os.MkdirAll(dir, 0o755)
	units := filepath.Join(root, "units")
	n := func(p string, i int) string { return fmt.Sprintf("%s%02d", p, i) }
	for i := 0; i <= 30; i++ {
		body := "type = internal\n"
		if i > 0 {
			body += "depends-on: " + n("c", i-1) + "\n"
		}
		writeServiceFile(t, dir, n("c", i), body)
	}
	for i := 0; i <= 5; i++ {
		body := "[Service]\nExecStart=/bin/sleep 60\n"
		if i > 0 {
			body = "[Unit]\nRequires=" + n("d", i-1) + ".service\nAfter=" + n("d", i-1) + ".service\n" + body
		}
		writeUnit(t, units, n("d", i)+".service", body)
	}
	writeUnit(t, units, "s.service", "[Unit]\nBefore=c00.service\nRequires=d05.service\nAfter=d05.service\n[Service]\nExecStart=/bin/sleep 60\n")
	ss, dl, _ := cycleLoader(t, root)
	if _, err := dl.LoadService("c30"); err != nil {
		t.Fatal(err)
	}
	dl.LoadService("s")
	for _, d := range ss.FindService("c00", false).Record().Dependencies() {
		if d.To.Name() == "s" {
			t.Fatalf("before: installed past MaxDepDepth: c30 at depth %d", ss.FindService("c30", false).Record().DepDepth())
		}
	}
}

func TestRestartStepsValidation(t *testing.T) {
	for body, ok := range map[string]bool{
		"restart-delay = 1\nrestart-delay-cap = 60\nrestart-steps = 5\n":                         true,
		"restart-delay = 1\nrestart-delay-cap = 60\nrestart-steps = 5\nrestart-delay-step = 2\n": false,
		"restart-delay = 1\nrestart-steps = 5\n":                                                 false,
		"restart-delay = 0\nrestart-delay-cap = 60\nrestart-steps = 5\n":                         false,
		"restart-delay = 1\nrestart-delay-cap = 60\nrestart-steps = 3001\n":                      false,
	} {
		root := t.TempDir()
		dir := filepath.Join(root, "slinit.d")
		os.MkdirAll(dir, 0o755)
		writeServiceFile(t, dir, "s", "type = process\ncommand = /bin/true\n"+body)
		_, dl, _ := cycleLoader(t, root)
		if _, err := dl.LoadService("s"); (err == nil) != ok {
			t.Errorf("%q: err = %v, want ok=%v", body, err, ok)
		}
	}
}

func TestStabilityDirectives(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "slinit.d")
	os.MkdirAll(dir, 0o755)
	show := func(ss *service.ServiceSet) string {
		_, out, _ := strings.Cut(service.RenderShow(ss.FindService("s", false)), "NConsecutiveRestarts=0\n")
		return out
	}
	write := func(body string) {
		t.Helper()
		writeServiceFile(t, dir, "s", "type = process\ncommand = /bin/true\n"+body)
	}
	write("")
	ss, dl, _ := cycleLoader(t, root)
	if _, err := dl.LoadService("s"); err != nil {
		t.Fatal(err)
	}
	// Each reload takes them in, and out again.
	for _, tc := range []struct{ body, want string }{
		{"stability-sec = 1m30s\nrestart-max-consecutive = 2\n", "StabilityUSec=90000000\nRestartMaxConsecutive=2\n"},
		{"stability-sec = 2.5\n", "StabilityUSec=2500000\n"},
		{"stability-sec = infinity\nrestart-max-consecutive = infinity\n", "StabilityUSec=infinity\n"},
		{"restart-max-consecutive = 0\n", "StabilityUSec=300000000\nRestartMaxConsecutive=0\n"},
		{"", ""},
	} {
		write(tc.body)
		if _, err := dl.ReloadService(ss.FindService("s", false)); err != nil {
			t.Fatalf("%q: %v", tc.body, err)
		}
		if out := show(ss); out != tc.want {
			t.Errorf("%q: show has %q, want %q", tc.body, out, tc.want)
		}
	}
	for _, body := range []string{"stability-sec = soon\n", "stability-sec = -1\n", "stability-sec = -1s\n",
		"restart-max-consecutive = -1\n", "restart-max-consecutive = many\n", "restart-max-consecutive = 2.5\n"} {
		write(body)
		if _, err := dl.ReloadService(ss.FindService("s", false)); err == nil {
			t.Errorf("%q accepted", body)
		}
	}
}

// A reload takes a wants: in and out, and refuses one that would have two
// services hold each other.
func TestReloadWants(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "slinit.d")
	os.MkdirAll(dir, 0o755)
	writeServiceFile(t, dir, "a", "type = internal\n")
	writeServiceFile(t, dir, "b", "type = internal\nwaits-for: c\n")
	writeServiceFile(t, dir, "c", "type = internal\n")
	ss, dl, _ := cycleLoader(t, root)
	for _, n := range []string{"a", "b"} {
		if _, err := dl.LoadService(n); err != nil {
			t.Fatal(err)
		}
	}
	find := func(n string) service.Service { return ss.FindService(n, false) }
	reload := func(n, text string) error {
		writeServiceFile(t, dir, n, "type = internal\n"+text)
		_, err := dl.ReloadService(find(n))
		return err
	}
	ss.StartService(find("a"))
	if err := reload("a", "wants: b\n"); err != nil {
		t.Fatal(err)
	}
	deps := find("a").Record().Dependencies()
	if len(deps) != 1 || deps[0].To != find("b") || deps[0].DepType != service.DepSoft {
		t.Fatalf("after adding wants: %v", deps)
	}
	if err := reload("c", "wants: a\n"); err == nil {
		t.Error("a reload closing the loop a -> b -> c -> a was taken")
	}
	if err := reload("c", "after: a\n"); err != nil {
		t.Errorf("after: on the one that wants it, through b: %v", err)
	}
	if err := reload("a", ""); err != nil || len(find("a").Record().Dependencies()) != 0 {
		t.Errorf("wants: not removed (%v)", err)
	}
}

// What a unit Requires= has to be there with a Before= on it too; what it
// Wants= is left out.
func TestPulledInBeforeMissingUnit(t *testing.T) {
	root := t.TempDir()
	units := filepath.Join(root, "units")
	writeUnit(t, units, "w.service", "[Unit]\nWants=gone.service\nBefore=gone.service\n[Service]\nExecStart=/bin/true\n")
	writeUnit(t, units, "r.service", "[Unit]\nRequires=gone.service\nBefore=gone.service\n[Service]\nExecStart=/bin/true\n")
	_, dl, _ := cycleLoader(t, root)
	if _, err := dl.LoadService("w"); err != nil {
		t.Errorf("Wants= of a unit that is not installed: %v", err)
	}
	if _, err := dl.LoadService("r"); err == nil {
		t.Error("loaded without the unit it requires")
	}
}

// cloud-init failed, sshd, which it wants and comes before, starts all
// the same; a reload of either then changes nothing, and a stop of sshd
// is all it takes to end it. With Requires= the same: that is about the
// other direction.
func TestWantedUnitStartsAfterAFailedOne(t *testing.T) {
	for _, dep := range []string{"Wants", "Requires"} {
		root := t.TempDir()
		units := filepath.Join(root, "units")
		for _, d := range []string{units, filepath.Join(root, "slinit.d")} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		unit := "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart="
		writeUnit(t, units, "ci.service", "[Unit]\n"+dep+"=sshd.service\nBefore=sshd.service\n"+unit+"/bin/false\n")
		writeUnit(t, units, "sshd.service", unit+"/bin/true\n")
		ss, dl, _ := cycleLoader(t, root)
		ci, err := dl.LoadService("ci")
		if err != nil {
			t.Fatal(err)
		}
		ss.StartService(ci)
		sshd := ss.FindService("sshd", false)
		waitStarted(t, sshd)
		if ci.State() != service.StateStopped {
			t.Fatalf("%s=: ci is %v", dep, ci.State())
		}
		ss.WithGraphLock(func() {
			if ci, err = dl.ReloadService(ci); err == nil {
				sshd, err = dl.ReloadService(sshd)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if sshd.State() != service.StateStarted {
			t.Errorf("%s=: sshd is %v after the reloads", dep, sshd.State())
		}
		ss.StopService(sshd)
		for end := time.Now().Add(5 * time.Second); ss.CountActiveServices() != 0 && time.Now().Before(end); {
			time.Sleep(10 * time.Millisecond)
		}
		if n := ss.CountActiveServices(); n != 0 || sshd.State() != service.StateStopped || ci.State() != service.StateStopped {
			t.Errorf("%s=: %d active after the stop, sshd %v, ci %v", dep, n, sshd.State(), ci.State())
		}
	}
}
