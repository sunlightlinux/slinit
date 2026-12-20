package main

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// blockingCtl stands in for slinitctl: a start of a lingering user's
// manager (uid 2000 and up) blocks until release is closed; anything else
// returns at once. It counts the calls running and the most seen.
type blockingCtl struct {
	mu        sync.Mutex
	running   int
	max       int
	calls     []string
	release   chan struct{}
	releaseMu sync.Once
}

func newBlockingCtl(t *testing.T, m *manager) *blockingCtl {
	t.Helper()
	c := &blockingCtl{release: make(chan struct{})}
	orig := runSlinitctl
	runSlinitctl = func(args ...string) error {
		call := strings.Join(args, " ")
		c.mu.Lock()
		c.calls = append(c.calls, call)
		c.running++
		if c.running > c.max {
			c.max = c.running
		}
		c.mu.Unlock()
		if strings.HasPrefix(call, "start user-manager@2") {
			<-c.release
		}
		c.mu.Lock()
		c.running--
		c.mu.Unlock()
		return nil
	}
	t.Cleanup(func() {
		// The calls still blocked read runSlinitctl when they end.
		c.open()
		m.userMgrs.inflight.Wait()
		runSlinitctl = orig
	})
	return c
}

func (c *blockingCtl) open() { c.releaseMu.Do(func() { close(c.release) }) }

func (c *blockingCtl) snapshot() (running, max int, calls []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running, c.max, append([]string(nil), c.calls...)
}

// lingerers makes n lingering users, uids 2000 on, known to
// startLingeringUserManagers.
func lingerers(t *testing.T, n int) {
	t.Helper()
	origLookup := lookupLingerUID
	t.Cleanup(func() { lookupLingerUID = origLookup })
	uids := map[string]uint32{}
	for i := 0; i < n; i++ {
		name := "l" + strconv.Itoa(i)
		uids[name] = uint32(2000 + i)
		linger(t, name)
	}
	lookupLingerUID = func(_ context.Context, name string) (uint32, bool) { u, ok := uids[name]; return u, ok }
}

// With many lingering users, start-up started every user's manager at
// once: one goroutine and one slinitctl process each, all against PID 1's
// control socket. At most lingerStartSlots run now, the rest wait.
func TestLingerStartsBounded(t *testing.T) {
	m, _, _ := lingerUserWorld(t, 0)
	c := newBlockingCtl(t, m)
	lingerers(t, 50)
	m.startLingeringUserManagers()
	waitUntil(t, 5*time.Second, "the first starts", func() bool { r, _, _ := c.snapshot(); return r >= lingerStartSlots })
	c.open()
	m.userMgrs.inflight.Wait()
	_, max, calls := c.snapshot()
	if len(calls) != 50 {
		t.Errorf("%d starts made, want 50", len(calls))
	}
	if max > lingerStartSlots {
		t.Errorf("%d slinitctl calls ran at once, the bound is %d", max, lingerStartSlots)
	}
}

// A login's start, and a stop, do not queue behind the lingering users'
// starts: with every slot taken by a start that does not return, they
// still reach PID 1.
func TestLoginStartAndStopNotBehindLingerStarts(t *testing.T) {
	m, _, _ := lingerUserWorld(t, 0)
	c := newBlockingCtl(t, m)
	lingerers(t, 50)
	m.startLingeringUserManagers()
	waitUntil(t, 5*time.Second, "the slots to fill", func() bool { r, _, _ := c.snapshot(); return r >= lingerStartSlots })

	putSession(t, SessionRecord{ID: "c7", UserID: 1000, UserName: "alice", Class: "user"})
	m.startUserManager(1000, "alice")
	waitUntil(t, 5*time.Second, "the login's start", func() bool {
		_, _, calls := c.snapshot()
		for _, k := range calls {
			if k == "start user-manager@1000" {
				return true
			}
		}
		return false
	})
	if err := m.releaseSession("c7"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "the stop", func() bool {
		_, _, calls := c.snapshot()
		for _, k := range calls {
			if k == "stop user-manager@1000" {
				return true
			}
		}
		return false
	})
	if r, _, _ := c.snapshot(); r != lingerStartSlots {
		t.Errorf("%d calls running, want the %d lingering starts still blocked", r, lingerStartSlots)
	}
}

// The daemon going away lets the starts still waiting for a slot go
// without making them: nothing is left blocked on the bound.
func TestQueuedLingerStartsEndOnClose(t *testing.T) {
	m, _, _ := lingerUserWorld(t, 0)
	c := newBlockingCtl(t, m)
	lingerers(t, 50)
	m.startLingeringUserManagers()
	waitUntil(t, 5*time.Second, "the slots to fill", func() bool { r, _, _ := c.snapshot(); return r >= lingerStartSlots })
	m.userMgrs.close()
	c.open()
	m.userMgrs.inflight.Wait()
	if _, _, calls := c.snapshot(); len(calls) != lingerStartSlots {
		t.Errorf("%d starts made after close, want the %d already running", len(calls), lingerStartSlots)
	}
}

// SetUserLinger(self, true) repeated queued a start per call; one
// user's starts took every slot, each waiting for that user's lock, and
// held up everyone else's. A user has at most one lingering start
// queued or running now, so another user's start runs after at most
// one of theirs.
func TestRepeatedLingerStartsDoNotStarveOthers(t *testing.T) {
	m, _, _ := lingerUserWorld(t, 0)
	c := newBlockingCtl(t, m)
	linger(t, "a")
	linger(t, "b")
	for i := 0; i < 100; i++ {
		m.startLingerUserManager(2000, "a") // blocks in the fake
	}
	m.startLingerUserManager(1001, "b")
	waitUntil(t, 5*time.Second, "b's start", func() bool {
		_, _, calls := c.snapshot()
		return slices.Contains(calls, "start user-manager@1001")
	})
	_, _, calls := c.snapshot()
	if n := strings.Count(strings.Join(calls, "\n"), "start user-manager@2000"); n > 1 {
		t.Errorf("%d starts of a's manager, want at most 1 in flight", n)
	}
	// Once a's start has returned, a repeated call starts it again (a
	// manager that died is brought back, as systemd's user_start does).
	c.open()
	m.userMgrs.inflight.Wait()
	_, _, prev := c.snapshot()
	before := len(prev)
	m.startLingerUserManager(2000, "a")
	m.userMgrs.inflight.Wait()
	if _, _, calls := c.snapshot(); len(calls) != before+1 || calls[len(calls)-1] != "start user-manager@2000" {
		t.Errorf("a repeated call after the start returned: %v", calls[before:])
	}
}
