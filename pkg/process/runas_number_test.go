package process

import (
	"errors"
	"os/user"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nss"
)

// A number is the id, with no look-up and no entry needed, and one that is
// no id is refused: cut to 32 bits it would be root, and -1 is "no change".
func TestResolveRunAsNumbers(t *testing.T) {
	u, id, g := nss.LookupUser, nss.LookupUserID, nss.LookupGroup
	t.Cleanup(func() { nss.LookupUser, nss.LookupUserID, nss.LookupGroup = u, id, g })
	lookups := 0
	nss.LookupUser = func(string) (*user.User, error) { lookups++; return &user.User{Uid: "7", Gid: "8"}, nil }
	nss.LookupUserID = func(string) (*user.User, error) { lookups++; return &user.User{Uid: "41", Gid: "42"}, nil }
	nss.LookupGroup = func(string) (*user.Group, error) { lookups++; return &user.Group{Gid: "9"}, nil }
	for _, c := range []struct {
		spec     string
		uid, gid uint32
		lookups  int
	}{
		{"31000:31001", 31000, 31001, 0}, {" 31000 : 31001 ", 31000, 31001, 0},
		{"41", 41, 42, 1}, {"41:staff", 41, 9, 1}, {"ann", 7, 8, 1}, {"ann:31001", 7, 31001, 1}, {"ann:staff", 7, 9, 2},
	} {
		lookups = 0
		uid, gid, err := ResolveRunAs(c.spec)
		if err != nil || uid != c.uid || gid != c.gid || lookups != c.lookups {
			t.Errorf("%q: %d:%d, %v, %d look-ups; want %d:%d, %d", c.spec, uid, gid, err, lookups, c.uid, c.gid, c.lookups)
		}
		if has := RunAsHasNames(c.spec); has != (c.lookups > 0) {
			t.Errorf("%q: RunAsHasNames %v", c.spec, has)
		}
	}
	for _, spec := range []string{"", ":5", "-1:5", "4294967295:5", "4294967296:5", "5:4294967295", "5:-1", "4294967296"} {
		if uid, gid, err := ResolveRunAs(spec); err == nil {
			t.Errorf("%q: %d:%d, want an error", spec, uid, gid)
		}
	}
	nss.LookupUser = func(string) (*user.User, error) { return nil, user.UnknownUserError("ann") }
	if _, _, err := ResolveRunAs("ann"); err == nil || err.Error() != `run-as: user "ann" not found` {
		t.Errorf("%v", err)
	}
	nss.LookupUser = func(string) (*user.User, error) { return nil, errors.New("input/output error") }
	if _, _, err := ResolveRunAs("ann"); err == nil || err.Error() != `run-as: looking up user "ann": input/output error` {
		t.Errorf("%v", err)
	}
}
