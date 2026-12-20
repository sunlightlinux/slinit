package service

import (
	"context"
	"os/user"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nss"
)

const nssOnlyUID = 3999999990

// nssOnlyUsers makes libc know users with the uid nssOnlyUID who have no line
// in /etc/passwd (LDAP, sssd): any name, at home in /home/NAME.
func nssOnlyUsers(t *testing.T) {
	t.Helper()
	if _, err := passwdFileEntry(nssOnlyUID); err == nil {
		t.Skip("the uid is taken on this machine")
	}
	oldName, oldID := nss.LookupUser, nss.LookupUserID
	t.Cleanup(func() { nss.LookupUser, nss.LookupUserID = oldName, oldID })
	nss.LookupUser = func(name string) (*user.User, error) {
		return &user.User{Uid: "3999999990", Gid: "3999999991", Username: name, HomeDir: "/home/" + name}, nil
	}
	nss.LookupUserID = func(string) (*user.User, error) { return nss.LookupUser("byuid") }
}

// runsAs is a service whose start has resolved its run-as.
func runsAs(t *testing.T, set *ServiceSet, spec string) *ProcessService {
	t.Helper()
	svc := NewProcessService(set, spec)
	ids := &startIDs{runAs: spec}
	err := ids.resolve(context.Background())
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	if !svc.Record().idsResolved(ids, err) {
		t.Fatalf("run-as %s: %v", spec, err)
	}
	return svc
}

func wantLogin(t *testing.T, svc *ProcessService, name string) {
	t.Helper()
	env := svc.Record().withDefaultEnv(nil, svc.effectiveRunAsUID(), nil)
	home := ""
	if name != "" {
		home = "/home/" + name
	}
	for k, want := range map[string]string{"HOME": home, "USER": name, "LOGNAME": name, "SHELL": ""} {
		if v, _ := envValue(env, k); v != want {
			t.Errorf("run-as %s: %s = %q, want %q", svc.Name(), k, v, want)
		}
	}
}

// Such a user's service takes USER and HOME from the look-up of its run-as, of
// its own name where two have one uid. It had HOME=/. The shell is not told.
func TestDefaultEnvOfUserNotInPasswdFile(t *testing.T) {
	nssOnlyUsers(t)
	set, _ := newTestSet()
	a, b := runsAs(t, set, "ldapa"), runsAs(t, set, "ldapb:5")
	c := runsAs(t, set, "3999999990") // looked up for its group
	wantLogin(t, a, "ldapa")
	wantLogin(t, b, "ldapb")
	wantLogin(t, c, "byuid")
}

// A number with a group is not looked up, and a dynamic user has no name: who
// another service looked up with that uid is not theirs.
func TestDefaultEnvOfANumberIsNobodyElses(t *testing.T) {
	nssOnlyUsers(t)
	set, _ := newTestSet()
	runsAs(t, set, "ldapa")
	wantLogin(t, runsAs(t, set, "3999999990:3999999991"), "")

	dyn := runsAs(t, set, "ldapc") // before dynamic-user gave it a uid
	dyn.Record().dynamicUID = nssOnlyUID
	wantLogin(t, dyn, "")

	// Nor is the name the service itself had before.
	svc := runsAs(t, set, "ldapb")
	ids := &startIDs{runAs: "3999999990:5"}
	err := ids.resolve(context.Background())
	set.queueMu.Lock()
	svc.Record().idsResolved(ids, err)
	set.queueMu.Unlock()
	wantLogin(t, svc, "")
}
