package service

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// warnLogger records Warn, which logWarn prefers.
type warnLogger struct {
	*testLogger
	mu    sync.Mutex
	warns []string
}

func (l *warnLogger) Warn(format string, args ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.warns = append(l.warns, fmt.Sprintf(format, args...))
}

// wants-mounts-for never stops a start: a missing mount on the way is
// logged, naming it, and the service starts; one mounted says nothing;
// a skipped or failed start does not check it.
func TestWantsMountsForWarnsAndStarts(t *testing.T) {
	old := wantsMountsCheck
	defer func() { wantsMountsCheck = old }()
	var checked []string
	wantsMountsCheck = func(p string) (bool, string) {
		checked = append(checked, p)
		if p == "/srv/data" {
			return false, "/srv, which /srv/data is on, is in /etc/fstab and not mounted"
		}
		return true, ""
	}
	_, tl := newTestSet()
	logger := &warnLogger{testLogger: tl}
	set := NewServiceSet(logger)
	s := sleeper(set, "w")
	s.Record().SetWantsMountsFor([]string{"/var/lib/w", "/srv/data"})
	defer set.StopService(s)
	set.StartService(s)
	if got := waitState(t, s, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("%v: a missing wanted mount stopped the start", got)
	}
	logger.mu.Lock()
	warns := strings.Join(logger.warns, "\n")
	logger.mu.Unlock()
	if !strings.Contains(warns, "Service 'w': wants-mounts-for: /srv, which /srv/data is on") ||
		strings.Contains(warns, "/var/lib/w") {
		t.Errorf("warnings %q", warns)
	}
	if strings.Join(checked, " ") != "/var/lib/w /srv/data" {
		t.Errorf("checked %v", checked)
	}
	// A start a condition skips does not check.
	checked = nil
	c := sleeper(set, "c")
	c.Record().SetWantsMountsFor([]string{"/srv/data"})
	k, _ := PredicateKindByName("path-exists")
	c.Record().SetPredicates([]Predicate{{Kind: k, Param: "/nonexistent/slinit-test"}})
	if out, _ := c.Record().CheckPredicates(); out != PredSkip || len(checked) != 0 {
		t.Errorf("skipped start: outcome %v, checked %v", out, checked)
	}
	if !strings.Contains(RenderShow(s), "WantsMountsFor=/var/lib/w /srv/data\n") {
		t.Error("show lacks WantsMountsFor")
	}
}

// A service with an exec-condition decides asynchronously (not through
// CheckPredicates); its start warns too.
func TestWantsMountsForWarnsAfterExecCondition(t *testing.T) {
	old := wantsMountsCheck
	defer func() { wantsMountsCheck = old }()
	wantsMountsCheck = func(p string) (bool, string) { return false, "/srv is in /etc/fstab and not mounted" }
	for _, typ := range []string{"process", "scripted", "bgprocess", "internal", "triggered"} {
		_, tl := newTestSet()
		logger := &warnLogger{testLogger: tl}
		set := NewServiceSet(logger)
		s := nameServices(t, set, "/dev/null")[typ]
		s.Record().SetWantsMountsFor([]string{"/srv/data"})
		s.Record().SetPredicates([]Predicate{{Kind: PredExecCondition, Param: "/bin/true"}})
		set.StartService(s)
		if got := waitState(t, s, StateStarted, 10*time.Second); got != StateStarted {
			t.Errorf("%s: %v", typ, got)
		}
		logger.mu.Lock()
		warns := strings.Join(logger.warns, "\n")
		logger.mu.Unlock()
		if !strings.Contains(warns, "Service '"+typ+"': wants-mounts-for: /srv is in /etc/fstab") {
			t.Errorf("%s: no warning after the exec-condition: %q", typ, warns)
		}
		set.StopService(s)
		mustState(t, s, StateStopped, 20*time.Second)
	}
}
