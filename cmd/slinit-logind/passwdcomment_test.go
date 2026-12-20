package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A line that is commented out, or of the old NIS compat syntax, is no user.
func TestPasswdCommentIsNoUser(t *testing.T) {
	orig := passwdPath
	t.Cleanup(func() { passwdPath = orig })
	passwdPath = filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(passwdPath, []byte("#old:x:4242:4242:Old:/home/old:/bin/sh\n"+
		"+nis:x:4242:4242::/home/nis:/bin/sh\n"+
		"znc:x:4242:77:ZNC:/var/lib/znc:/sbin/nologin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if u, ok := passwdFileUser(4242); !ok || u.name != "znc" || u.gid != 77 {
		t.Errorf("uid 4242 is %+v, %v; want znc with group 77", u, ok)
	}
	if uid, ok := passwdFileUID("#old"); ok {
		t.Errorf("#old is a user with uid %d", uid)
	}
}
