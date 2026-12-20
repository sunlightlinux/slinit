package service

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nss"
)

const nssOnlyUID = 3999999990

// nssOnlyUsers makes libc know users with the uid nssOnlyUID who have no line
// in /etc/passwd (LDAP, sssd): any name, at home in /home/NAME.
func nssOnlyUsers(t *testing.T) {
	t.Helper()
	if _, err := passwdFileEntry(nssOnlyUID, ""); err == nil {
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

// Names that share a uid have each their own USER and HOME, and SHELL from
// their own line in /etc/passwd, or none. They had those of the first line
// with the uid. Numbers still do.
func TestDefaultEnvOfNamesWithOneUID(t *testing.T) {
	nssOnlyUsers(t)
	swapVar(t, &passwdFile, filepath.Join(t.TempDir(), "passwd"))
	if err := os.WriteFile(passwdFile, []byte(
		"other:x:5:5::/home/other:/bin/other\n"+
			"ldapb:x:5:5::/nowhere:/bin/wrong\n"+ // another uid than NSS tells
			"first:x:3999999990:5::/home/first:/bin/first\n"+
			"second:x:3999999990:5::/home/second:/bin/second\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	set, _ := newTestSet()
	dyn := runsAs(t, set, "second")
	dyn.Record().dynamicUID = nssOnlyUID
	for _, tc := range []struct {
		svc         *ProcessService
		name, shell string
	}{
		{runsAs(t, set, "first"), "first", "/bin/first"},
		{runsAs(t, set, "second"), "second", "/bin/second"},
		{runsAs(t, set, "second:7"), "second", "/bin/second"},
		{runsAs(t, set, "ldapa"), "ldapa", ""},
		{runsAs(t, set, "ldapb"), "ldapb", ""},
		{runsAs(t, set, "3999999990:7"), "first", "/bin/first"},
		{dyn, "first", "/bin/first"},
	} {
		env := tc.svc.Record().withDefaultEnv([]string{"PATH=/bin"}, nssOnlyUID, nil)
		want := "PATH=/bin HOME=/home/" + tc.name + " USER=" + tc.name + " LOGNAME=" + tc.name
		if tc.shell != "" {
			want += " SHELL=" + tc.shell
		}
		if got := strings.Join(env, " "); !sameWords(got, want) {
			t.Errorf("run-as %s: %s, want %s", tc.svc.Name(), got, want)
		}
	}
}

// sameWords compares two lists of words in any order.
func sameWords(a, b string) bool {
	x, y := strings.Fields(a), strings.Fields(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}
