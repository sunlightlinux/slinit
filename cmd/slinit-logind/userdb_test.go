package main

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/nss"
	"github.com/sunlightlinux/slinit/pkg/polkit"
)

// stubNSS makes libc know ldapuser (70001, group 70100) as long as up is
// set, and say nothing otherwise. /etc/passwd is the test's own.
func stubNSS(t *testing.T) (up *atomic.Bool, asked *atomic.Int32) {
	t.Helper()
	origPW, origNSS := passwdPath, nssUserID
	passwdPath = filepath.Join(t.TempDir(), "absent")
	up, asked = &atomic.Bool{}, &atomic.Int32{}
	up.Store(true)
	nssUserID = func(_ context.Context, uid string) (*user.User, error) {
		asked.Add(1)
		switch {
		case !up.Load():
			return nil, context.DeadlineExceeded
		case uid == "70001":
			return &user.User{Uid: uid, Gid: "70100", Username: "ldapuser"}, nil
		}
		return nil, user.UnknownUserIdError(1)
	}
	nssUsers.forget()
	t.Cleanup(func() {
		passwdPath, nssUserID = origPW, origNSS
		nssUsers.forget()
	})
	return up, asked
}

func (c *nssCache) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m, c.pending = nil, nil
}

// expire makes every answer old.
func (c *nssCache) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for uid, a := range c.m {
		a.until = time.Time{}
		c.m[uid] = a
	}
}

// A user who is not in /etc/passwd has the name and group libc tells. They
// were called uid=70001, in the group 70001.
func TestLookupUserNotInPasswdFile(t *testing.T) {
	up, asked := stubNSS(t)
	check := func(when string) {
		t.Helper()
		if n, g := lookupUsername(70001), lookupGID(70001); n != "ldapuser" || g != 70100 {
			t.Errorf("%s: name %q, group %d", when, n, g)
		}
	}
	check("at first")
	check("again")
	if n := asked.Load(); n != 1 {
		t.Errorf("libc was asked %d times", n)
	}
	// The server goes away: they keep their name, and it is not waited for
	// each time.
	up.Store(false)
	nssUsers.expire()
	check("without the server")
	check("without it, again")
	if n := asked.Load(); n != 2 {
		t.Errorf("a server that does not answer was asked %d times", n-1)
	}
	if n, g := lookupUsername(70002), lookupGID(70002); n != "uid=70002" || g != 70002 {
		t.Errorf("a user nobody knows: name %q, group %d", n, g)
	}
}

// Linger can be enabled for such a user: it was refused NoSuchUser.
func TestLingerOfUserNotInPasswdFile(t *testing.T) {
	m, _, _ := lingerUserWorld(t, 0)
	stubNSS(t)
	if m.lingerName(70001) != "ldapuser" || m.lingerName(70002) != "" {
		t.Errorf("names to linger: %q, %q", m.lingerName(70001), m.lingerName(70002))
	}
}

// A lingering user nobody knows when the daemon starts, because the network
// or sssd is not up, has their manager started once they are known. One whose
// linger has been disabled meanwhile has not.
func TestLingeringUserKnownLater(t *testing.T) {
	m, _, _ := lingerUserWorld(t, 0)
	calls := recordCtl(t)
	origLookup, origRetries := lookupLingerUID, lingerRetries
	ended := make(chan struct{})
	t.Cleanup(func() { lookupLingerUID, lingerRetries = origLookup, origRetries })
	lingerRetries = slices.Repeat([]time.Duration{time.Millisecond}, 4)
	var asked atomic.Int32
	lookupLingerUID = func(_ context.Context, name string) (uint32, bool) {
		if name == "gone" {
			return 0, false
		}
		n := asked.Add(1)
		return 70001, n >= 3
	}
	linger(t, "ldapuser")
	linger(t, "gone")
	m.startLingeringUserManagers()
	if got := calls.get(); len(got) != 0 {
		t.Errorf("before the user is known: %q", got)
	}
	go func() { m.userMgrs.retries.Wait(); close(ended) }()
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Fatal("the look-ups do not end")
	}
	m.userMgrs.inflight.Wait()
	if got := calls.get(); len(got) != 1 || !strings.HasSuffix(got[0], "start user-manager@70001") {
		t.Errorf("calls %q, want the start of user-manager@70001 alone", got)
	}
	if !fileExists(userFile(70001)) {
		t.Error("the user is not listed")
	}

	if err := setLinger("ldapuser", false); err != nil {
		t.Fatal(err)
	}
	m.startLingerUserManager(70003, "ldapuser")
	m.userMgrs.inflight.Wait()
	if fileExists(userFile(70003)) || len(calls.get()) != 1 {
		t.Error("a user who lingers no more was added")
	}
}

// A linger file is named as systemd names it, with C escapes, and one with
// the plain name, which slinit-logind wrote before, still counts.
func TestLingerFileNames(t *testing.T) {
	for _, tc := range []struct{ user, file string }{
		{"alice", "alice"},
		{`DOM\bob`, `DOM\\bob`}, // DOM\bob plain reads as DOM, backspace, ob
		{`DOM\zed`, `DOM\\zed`},
		{"ionu\u021b", `ionu\310\233`},
		{"a b'c", `a b\'c`},
	} {
		t.Run(tc.file, func(t *testing.T) {
			m, _, _ := lingerUserWorld(t, 0)
			calls := recordCtl(t)
			origLookup := lookupLingerUID
			t.Cleanup(func() { lookupLingerUID = origLookup })
			lookupLingerUID = func(_ context.Context, name string) (uint32, bool) { return 70001, name == tc.user }

			if err := setLinger(tc.user, true); err != nil {
				t.Fatal(err)
			}
			if !lingerFileExists(tc.file) {
				ents, _ := os.ReadDir(lingerDirs[0])
				t.Errorf("the files are %v, want %s", ents, tc.file)
			}
			// Both, as after an upgrade: one user.
			if tc.file != tc.user {
				linger(t, tc.user)
			}
			m.startLingeringUserManagers()
			m.userMgrs.inflight.Wait()
			if got := calls.get(); len(got) != 1 || !strings.HasSuffix(got[0], "start user-manager@70001") {
				t.Errorf("calls %q, want one start", got)
			}
			if err := setLinger(tc.user, false); err != nil {
				t.Fatal(err)
			}
			if ents, _ := os.ReadDir(lingerDirs[0]); len(ents) != 0 || userLingers(tc.user) {
				t.Errorf("disabled, but there is still %v", ents)
			}

			// Each alone is enough.
			for _, f := range lingerFiles(tc.user) {
				linger(t, f)
				if _, name, ok := lookupLingerFile(context.Background(), f); !ok || name != tc.user || !userLingers(tc.user) {
					t.Errorf("%s is not the linger file of %s", f, tc.user)
				}
				if err := os.Remove(filepath.Join(lingerDirs[0], f)); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// No name leads out of the directory, written or read.
func TestLingerFileStaysInItsDirectory(t *testing.T) {
	lingerUserWorld(t, 0)
	for _, name := range []string{"", ".", "..", "../x", "a/b", "/x", "a\x00b"} {
		if err := setLinger(name, true); err == nil {
			t.Errorf("linger set for %q", name)
		}
		if setLinger(name, false) == nil || userLingers(name) {
			t.Errorf("%q taken for a user name", name)
		}
	}
	for _, file := range []string{`..\057x`, `\056\056`, `a\000b`} {
		if got := lingerNames(file); !slices.Equal(got, []string{file}) {
			t.Errorf("%s is read as %q", file, got)
		}
	}
}

// hangNSS makes libc give no answer about the users it says, until the end of
// the test, and counts the questions under way.
func hangNSS(t *testing.T, hangs func(user string) bool) *atomic.Int32 {
	t.Helper()
	var under atomic.Int32
	end := make(chan struct{})
	origUser, origID := nss.LookupUser, nss.LookupUserID
	ask := func(s string) (*user.User, error) {
		if hangs(s) {
			under.Add(1)
			defer under.Add(-1)
			<-end
		}
		return nil, user.UnknownUserError(s)
	}
	nss.LookupUser, nss.LookupUserID = ask, ask
	t.Cleanup(func() {
		close(end)
		waitFor(t, "the end of the look-ups", func() bool { return under.Load() == 0 && len(nssSlots) == 0 })
		nss.LookupUser, nss.LookupUserID = origUser, origID
	})
	return &under
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %s", what)
		}
	}
}

// Names libc has no answer for keep nobody else's manager from starting: a
// local user does not need libc.
func TestLingerNameWithoutAnAnswer(t *testing.T) {
	m, _, _ := lingerUserWorld(t, 0)
	calls := recordCtl(t)
	hangNSS(t, func(string) bool { return true })
	linger(t, "aaldap")
	linger(t, "alice")
	m.startLingeringUserManagers()
	m.userMgrs.inflight.Wait()
	if got := calls.get(); len(got) != 1 || !strings.HasSuffix(got[0], "start user-manager@1000") {
		t.Errorf("calls %q, want the start of alice's", got)
	}
}

// The time of one such name is not all there is.
func TestLingerNameTimeIsItsOwn(t *testing.T) {
	lingerUserWorld(t, 0)
	hangNSS(t, func(string) bool { return true })
	ctx, cancel := context.WithTimeout(context.Background(), lingerLookupWait)
	defer cancel()
	if _, ok := lookupLingerUID(ctx, "aaldap"); ok || ctx.Err() != nil {
		t.Errorf("found %v; the time of all names: %v", ok, ctx.Err())
	}
}

// close ends a look-up of the retries, which went on to its own limit.
func TestCloseEndsALingerLookup(t *testing.T) {
	m, _, _ := lingerUserWorld(t, 0)
	origLookup, origRetries := lookupLingerUID, lingerRetries
	t.Cleanup(func() { lookupLingerUID, lingerRetries = origLookup, origRetries })
	lingerRetries = []time.Duration{time.Millisecond}
	asked, first := make(chan struct{}), true
	ended := make(chan error, 1)
	lookupLingerUID = func(ctx context.Context, _ string) (uint32, bool) {
		if first {
			first = false
			return 0, false
		}
		close(asked)
		<-ctx.Done()
		ended <- ctx.Err()
		return 0, false
	}
	linger(t, "x")
	m.startLingeringUserManagers()
	<-asked
	m.userMgrs.close()
	m.userMgrs.retries.Wait()
	if err := <-ended; err != context.Canceled {
		t.Errorf("the look-up ended by %v, want %v", err, context.Canceled)
	}
}

// A caller who is refused makes no look-up, and leaves nothing behind.
func TestRefusedLingerAsksNothing(t *testing.T) {
	_, asked := stubNSS(t)
	fakeBus(t, map[dbus.Sender]uint32{":1.alice": 1000})
	m := &manager{inhibitors: newInhibitRegistry()}
	for uid := uint32(70001); uid < 70011; uid++ {
		if err := m.SetUserLinger(":1.alice", dbus.Message{}, uid, true, false); err == nil {
			t.Errorf("linger of %d was set", uid)
		}
	}
	if n := asked.Load(); n != 0 || len(nssUsers.m) != 0 {
		t.Errorf("%d look-ups, %d answers kept", n, len(nssUsers.m))
	}
}

// What is kept has a limit, and an answer that there is no such user goes
// when it has expired.
func TestNSSCacheIsBounded(t *testing.T) {
	stubNSS(t)
	var c nssCache
	keep := func(uid uint32, err error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.keepLocked(uid, &user.User{Username: "u", Gid: "1"}, err)
	}
	for uid := range uint32(nssKept + 50) {
		keep(uid, nil)
	}
	if n := len(c.m); n != nssKept {
		t.Errorf("%d answers kept, want %d", n, nssKept)
	}
	c.forget()
	keep(1, nil)
	for uid := range uint32(10) {
		keep(100+uid, user.UnknownUserIdError(1))
	}
	c.expire()
	keep(2, nil)
	if len(c.m) != 2 || !c.m[1].ok {
		t.Errorf("kept %v, want users 1 and 2", c.m)
	}
}

// However many uids are asked about, few questions wait in libc.
func TestNSSLookupsAtATime(t *testing.T) {
	stubNSS(t)
	nssUserID = nss.UserID
	under := hangNSS(t, func(string) bool { return true })
	var wg sync.WaitGroup
	for uid := range uint32(50) {
		wg.Go(func() { lookupUsername(80000 + uid) })
	}
	wg.Wait()
	if n := under.Load(); n != int32(cap(nssSlots)) {
		t.Errorf("%d questions under way, want %d", n, cap(nssSlots))
	}
}

// Escaped, a name can be too long for a file name; a file with the plain name
// is removed all the same. disable-linger failed and left it.
func TestDisableLingerOfALongName(t *testing.T) {
	lingerUserWorld(t, 0)
	name := strings.Repeat("\u021b", 32) // 64 bytes, 256 escaped
	linger(t, name)
	if !userLingers(name) {
		t.Fatal("the file with the plain name does not count")
	}
	if err := setLinger(name, false); err != nil || userLingers(name) {
		t.Errorf("disabled: %v; lingers still: %v", err, userLingers(name))
	}
}

// polkit is told the name of a caller who lingers themselves, also when only
// libc knows it; for another user's uid libc is not asked before the answer.
func TestSelfLingerTellsPolkitTheName(t *testing.T) {
	_, asked := stubNSS(t)
	fakeBus(t, map[dbus.Sender]uint32{":1.ldap": 70001})
	var got map[string]string
	m := &manager{inhibitors: newInhibitRegistry(), polkit: &polkit.Checker{
		UID: func(dbus.Sender) (uint32, error) { return 70001, nil },
		Check: func(_ dbus.Sender, _ string, details map[string]string, _ bool) (bool, bool, error) {
			got = details
			return false, false, nil
		},
	}}
	if err := m.SetUserLinger(":1.ldap", dbus.Message{}, 70002, true, false); err == nil || asked.Load() != 0 {
		t.Errorf("another user's: %v, %d look-ups", err, asked.Load())
	}
	for range 3 {
		if err := m.SetUserLinger(":1.ldap", dbus.Message{}, 70001, true, false); err == nil {
			t.Error("polkit refused, but linger was set")
		}
	}
	if got["username"] != "ldapuser" || asked.Load() != 1 {
		t.Errorf("polkit was told %v after %d look-ups", got, asked.Load())
	}
}
