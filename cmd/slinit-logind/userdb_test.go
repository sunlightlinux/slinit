package main

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
	c.m = nil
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
