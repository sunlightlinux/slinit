package service

import (
	"os/user"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nss"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// A run-as user only NSS knows (LDAP, sssd) has no line in /etc/passwd: the
// service takes USER and HOME from the look-up of its run-as. It had HOME=/.
func TestDefaultEnvOfUserNotInPasswdFile(t *testing.T) {
	const uid = 3999999990
	if _, err := passwdFileEntry(uid); err == nil {
		t.Skip("the uid is taken on this machine")
	}
	oldName, oldID := nss.LookupUser, nss.LookupUserID
	t.Cleanup(func() { nss.LookupUser, nss.LookupUserID = oldName, oldID })
	ldap := func(string) (*user.User, error) {
		return &user.User{Uid: "3999999990", Gid: "3999999991", Username: "ldapuser", HomeDir: "/home/ldapuser"}, nil
	}
	nss.LookupUser, nss.LookupUserID = ldap, ldap
	if _, _, err := process.ResolveRunAs("3999999990"); err != nil {
		t.Fatal(err)
	}

	set, _ := newTestSet()
	svc := NewProcessService(set, "user-manager")
	env := svc.Record().withDefaultEnv(nil, uid, nil)
	for name, want := range map[string]string{"HOME": "/home/ldapuser", "USER": "ldapuser", "LOGNAME": "ldapuser"} {
		if v, _ := envValue(env, name); v != want {
			t.Errorf("%s = %q, want %q", name, v, want)
		}
	}
	if _, ok := envValue(env, "SHELL"); ok {
		t.Error("SHELL is set, which the look-up does not tell")
	}
	// Another UID is not theirs.
	if v, ok := envValue(svc.Record().withDefaultEnv(nil, uid-1, nil), "HOME"); ok {
		t.Errorf("a user nobody looked up has HOME=%q", v)
	}
}
