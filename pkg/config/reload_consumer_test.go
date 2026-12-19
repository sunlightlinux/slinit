package config

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

const producer = "type = process\ncommand = /bin/true\nlog-type = pipe\n"

// consumer-of follows the description at a reload, and a reload that
// fails further on leaves the link it had.
func TestReloadChangesConsumerOf(t *testing.T) {
	for _, kind := range []string{"type = process\ncommand = /bin/cat\n", "type = scripted\ncommand = /bin/cat\n"} {
		dir, ss := newLoaderSet(t)
		writeServiceFile(t, dir, "p1", producer)
		writeServiceFile(t, dir, "p2", producer)
		writeServiceFile(t, dir, "c", "type = process\ncommand = /bin/cat\nconsumer-of: p1\n")
		c := loadLocked(t, ss, "c")
		p1, p2 := loadLocked(t, ss, "p1"), loadLocked(t, ss, "p2")
		want := func(what string, one, two, of service.Service) {
			t.Helper()
			if p1.Record().LogConsumer() != one || p2.Record().LogConsumer() != two || c.Record().ConsumerFor() != of {
				t.Errorf("%s: the links are not as described", what)
			}
		}
		writeServiceFile(t, dir, "c", kind+"consumer-of: p2\ndepends-on: nothere\n")
		if _, err := reloadLocked(ss, c); err == nil {
			t.Fatal("reloaded with a missing dependency")
		}
		want("refused", c, nil, p1)
		writeServiceFile(t, dir, "c", kind+"consumer-of: p2\n")
		c2, err := reloadLocked(ss, c)
		if err != nil {
			t.Fatal(err)
		}
		c = c2
		want("changed", nil, c, p2)
		writeServiceFile(t, dir, "c", kind)
		if _, err := reloadLocked(ss, c); err != nil {
			t.Fatal(err)
		}
		want("removed", nil, nil, nil)
	}
}

func TestReloadRunningKeepsConsumerOf(t *testing.T) {
	dir, ss := newLoaderSet(t)
	writeServiceFile(t, dir, "p1", producer)
	writeServiceFile(t, dir, "p2", producer)
	writeServiceFile(t, dir, "c", "type = process\ncommand = /bin/sleep 1000\nconsumer-of: p1\n")
	c := loadLocked(t, ss, "c")
	ss.StartService(c)
	waitFor(t, "c", func() bool { return c.State() == service.StateStarted })
	for _, to := range []string{"consumer-of: p2\n", ""} {
		writeServiceFile(t, dir, "c", "type = process\ncommand = /bin/sleep 1000\n"+to)
		if _, err := reloadLocked(ss, c); err == nil {
			t.Errorf("%q: consumer-of changed under a running service", to)
		}
	}
	// The producer unloaded, a placeholder keeps the link; unchanged.
	ss.UnloadService(ss.FindService("p1", false))
	writeServiceFile(t, dir, "c", "type = process\ncommand = /bin/sleep 1000\nconsumer-of: p1\n")
	if _, err := reloadLocked(ss, c); err != nil {
		t.Errorf("with the producer unloaded: %v", err)
	}
	ss.StopService(c)
	waitFor(t, "the stop", func() bool { return ss.CountActiveServices() == 0 })
	// Dropped while a placeholder stands in: the placeholder goes too.
	writeServiceFile(t, dir, "c", "type = process\ncommand = /bin/sleep 1000\n")
	if _, err := reloadLocked(ss, c); err != nil {
		t.Fatal(err)
	}
	if ss.FindService("p1", true) != nil {
		t.Error("the placeholder is still there")
	}
}

// A producer cannot be reloaded into something that gives its consumer
// nothing to read.
func TestReloadProducerKeepsPipe(t *testing.T) {
	dir, ss := newLoaderSet(t)
	writeServiceFile(t, dir, "p", producer)
	writeServiceFile(t, dir, "c", "type = process\ncommand = /bin/cat\nconsumer-of: p\n")
	loadLocked(t, ss, "c")
	p := ss.FindService("p", false)
	for _, d := range []string{"type = process\ncommand = /bin/true\n", "type = internal\n"} {
		writeServiceFile(t, dir, "p", d)
		if _, err := reloadLocked(ss, p); err == nil {
			t.Errorf("%q: accepted with a consumer", d)
		}
	}
}

// shared-logger follows the description at a reload, and one named by an
// alias is the logger's own mux.
func TestReloadChangesSharedLogger(t *testing.T) {
	dir, ss := newLoaderSet(t)
	writeServiceFile(t, dir, "l1", "type = process\ncommand = /bin/cat\n")
	writeServiceFile(t, dir, "l2", "type = process\ncommand = /bin/cat\nprovides = log\n")
	loadLocked(t, ss, "l2")
	writeServiceFile(t, dir, "p", producer+"shared-logger = l1\n")
	p := loadLocked(t, ss, "p")
	writeServiceFile(t, dir, "p", producer+"shared-logger = log\ndepends-on: nothere\n")
	if _, err := reloadLocked(ss, p); err == nil {
		t.Fatal("reloaded with a missing dependency")
	}
	if n := p.Record().SharedLoggerName(); n != "l1" {
		t.Errorf("after a refused reload the logger is %q, want l1", n)
	}
	writeServiceFile(t, dir, "p", producer+"shared-logger = log\n")
	if _, err := reloadLocked(ss, p); err != nil {
		t.Fatal(err)
	}
	if n := p.Record().SharedLoggerName(); n != "l2" || ss.GetSharedLogMux("l2") == nil {
		t.Errorf("the logger is %q, want l2, with a mux", n)
	}
	writeServiceFile(t, dir, "p", producer)
	if _, err := reloadLocked(ss, p); err != nil {
		t.Fatal(err)
	}
	if n := p.Record().SharedLoggerName(); n != "" {
		t.Errorf("the logger is %q once removed", n)
	}
}
