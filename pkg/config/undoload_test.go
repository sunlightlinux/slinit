package config

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

func loadLocked(t *testing.T, ss *service.ServiceSet, name string) service.Service {
	t.Helper()
	var s service.Service
	var err error
	ss.WithGraphLock(func() { s, err = ss.LoadService(name) })
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return s
}

func reloadLocked(ss *service.ServiceSet, s service.Service) (n service.Service, err error) {
	ss.WithGraphLock(func() { n, err = ss.GetLoader().ReloadService(s) })
	ss.ProcessQueues()
	return n, err
}

func newLoaderSet(t *testing.T) (string, *service.ServiceSet) {
	dir := t.TempDir()
	ss := service.NewServiceSet(&testReloadLogger{})
	ss.SetLoader(NewDirLoader(ss, []string{dir}))
	return dir, ss
}

// A load that fails after its edges are in leaves none of them, nor a
// consumer link, on the services it named.
func TestFailedLoadLeavesNoLinks(t *testing.T) {
	for _, bad := range []string{
		"consumer-of: nothere",
		"shared-logger = nothere",
		"consumer-of: prod\nshared-logger = nothere",
	} {
		dir, ss := newLoaderSet(t)
		writeServiceFile(t, dir, "a", "type = internal\n")
		writeServiceFile(t, dir, "b", "type = internal\n")
		writeServiceFile(t, dir, "prod", "type = process\ncommand = /bin/true\nlog-type = pipe\n")
		a, b, prod := loadLocked(t, ss, "a"), loadLocked(t, ss, "b"), loadLocked(t, ss, "prod")
		writeServiceFile(t, dir, "x", "type = process\ncommand = /bin/true\nlog-type = pipe\ndepends-on: a\nbefore: b\n"+bad+"\n")
		for range 3 {
			if _, err := ss.LoadService("x"); err == nil {
				t.Fatalf("%q: loaded", bad)
			}
		}
		if n := len(a.Record().Dependents()); n != 0 {
			t.Errorf("%q: depends-on target keeps %d dependents", bad, n)
		}
		if n := len(b.Record().Dependencies()); n != 0 {
			t.Errorf("%q: before target keeps %d dependencies", bad, n)
		}
		if c := prod.Record().LogConsumer(); c != nil {
			t.Errorf("%q: producer keeps consumer %s", bad, c.Name())
		}
		if !ss.UnloadServiceIfLone(a, nil) {
			t.Errorf("%q: a cannot be unloaded", bad)
		}
	}
}

// A service refused for a dependency loop found once the tree is in
// gives its producer back.
func TestRefusedLoopLeavesNoConsumer(t *testing.T) {
	dir, ss := newLoaderSet(t)
	writeServiceFile(t, dir, "prod", "type = process\ncommand = /bin/true\nlog-type = pipe\n")
	prod := loadLocked(t, ss, "prod")
	writeServiceFile(t, dir, "x", "type = process\ncommand = /bin/cat\nconsumer-of: prod\nwants: y\n")
	writeServiceFile(t, dir, "y", "type = internal\nwants: x\n")
	if _, err := ss.LoadService("x"); err == nil {
		t.Skip("the loop is not refused")
	}
	if c := prod.Record().LogConsumer(); c != nil {
		t.Errorf("producer keeps consumer %s", c.Name())
	}
}

// A dependency loaded on the way that orders itself before the service
// that then failed is not left loaded without that order.
func TestFailedLoadDropsBeforeDeclarer(t *testing.T) {
	dir, ss := newLoaderSet(t)
	writeServiceFile(t, dir, "x", "type = internal\ndepends-on: y\ndepends-on: nothere\n")
	writeServiceFile(t, dir, "y", "type = internal\nbefore: x\n")
	if _, err := ss.LoadService("x"); err == nil {
		t.Fatal("loaded")
	}
	writeServiceFile(t, dir, "x", "type = internal\nwaits-for: y\n")
	y := loadLocked(t, ss, "y")
	x := loadLocked(t, ss, "x")
	for _, d := range x.Record().Dependencies() {
		if d.To == y && d.DepType == service.DepBefore {
			return
		}
	}
	t.Error("y's before: x is lost")
}

// A producer refused once it was in leaves its consumer linked to a
// placeholder, and the next load takes it over.
func TestRefusedProducerKeepsConsumer(t *testing.T) {
	for _, bad := range []string{"wants: y\n", "depends-on: c\ndepends-on: nothere\n"} {
		dir, ss := newLoaderSet(t)
		writeServiceFile(t, dir, "p", "type = process\ncommand = /bin/true\nlog-type = pipe\n")
		writeServiceFile(t, dir, "c", "type = process\ncommand = /bin/cat\nconsumer-of: p\n")
		writeServiceFile(t, dir, "y", "type = internal\nwants: p\n")
		c := loadLocked(t, ss, "c")
		ss.UnloadService(ss.FindService("p", false))
		writeServiceFile(t, dir, "p", "type = process\ncommand = /bin/true\nlog-type = pipe\n"+bad)
		if _, err := ss.LoadService("p"); err == nil {
			t.Fatalf("%q: not refused", bad)
		}
		ph := ss.FindService("p", true)
		if ph == nil || ph.Type() != service.TypePlaceholder || c.Record().ConsumerFor() != ph || ph.Record().LogConsumer() != c {
			t.Errorf("%q: after the refusal no placeholder keeps the consumer", bad)
		}
		writeServiceFile(t, dir, "p", "type = process\ncommand = /bin/true\nlog-type = pipe\n")
		p := loadLocked(t, ss, "p")
		if c.Record().ConsumerFor() != p || p.Record().LogConsumer() != c {
			t.Errorf("%q: the next load did not take the consumer over", bad)
		}
	}
}

// The same for a consumer loaded on the way of the load that fails.
func TestFailedProducerKeepsNewConsumer(t *testing.T) {
	dir, ss := newLoaderSet(t)
	writeServiceFile(t, dir, "p", producer+"depends-on: c\ndepends-on: nothere\n")
	writeServiceFile(t, dir, "c", "type = process\ncommand = /bin/cat\nconsumer-of: p\n")
	if _, err := ss.LoadService("p"); err == nil {
		t.Fatal("loaded")
	}
	c := loadLocked(t, ss, "c")
	writeServiceFile(t, dir, "p", producer)
	p := loadLocked(t, ss, "p")
	if c.Record().ConsumerFor() != p || p.Record().LogConsumer() != c {
		t.Error("the consumer is not linked to the producer loaded in the end")
	}
}
