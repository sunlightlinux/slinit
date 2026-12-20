package config

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/nss"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// Regression: desc.RunAs was parsed but never plumbed to the service
// (loader.go only consumed it for ExportPasswdVars). resolveRunAs
// codifies the "<user>[:<group>]" grammar so a future refactor can't
// silently drop it again.
func TestResolveRunAsRoot(t *testing.T) {
	// Skip if the host doesn't have a usable root entry — covers
	// container-builder edges where /etc/passwd may be stub.
	u, err := user.Lookup("root")
	if err != nil {
		t.Skipf("root not resolvable on this host: %v", err)
	}

	uid, gid, ok := resolveRunAs("root")
	if !ok {
		t.Fatal("resolveRunAs(root): ok = false")
	}
	wantUID, _ := strconv.ParseUint(u.Uid, 10, 32)
	wantGID, _ := strconv.ParseUint(u.Gid, 10, 32)
	if uint64(uid) != wantUID {
		t.Errorf("uid = %d, want %d", uid, wantUID)
	}
	if uint64(gid) != wantGID {
		t.Errorf("gid = %d, want %d", gid, wantGID)
	}
}

func TestResolveRunAsNumeric(t *testing.T) {
	// Numeric uid must work even if no /etc/passwd entry exists for it.
	uid, gid, ok := resolveRunAs("0")
	if !ok {
		t.Fatal("resolveRunAs(\"0\"): ok = false")
	}
	if uid != 0 || gid != 0 {
		t.Errorf("uid=%d gid=%d, want 0/0", uid, gid)
	}
}

func TestResolveRunAsUnknown(t *testing.T) {
	_, _, ok := resolveRunAs("nosuchuser-acceptance-probe")
	if ok {
		t.Fatal("resolveRunAs of unknown user: ok = true (expected false)")
	}
}

func TestResolveRunAsEmpty(t *testing.T) {
	_, _, ok := resolveRunAs("")
	if ok {
		t.Fatal("resolveRunAs(\"\"): ok = true (expected false)")
	}
}

func TestResolveRunAsUserGroupSplit(t *testing.T) {
	// `root:root` should parse as user=root, group=root and resolve to
	// (0, 0). The colon split is what allows configurations like
	// `run-as = www-data:www-data` to land both ids.
	if _, err := user.Lookup("root"); err != nil {
		t.Skipf("root not resolvable: %v", err)
	}
	uid, gid, ok := resolveRunAs("root:root")
	if !ok {
		t.Fatal("resolveRunAs(\"root:root\"): ok = false")
	}
	if uid != 0 || gid != 0 {
		t.Errorf("uid=%d gid=%d, want 0/0", uid, gid)
	}
}

// TestResolveSupplementaryGroupsNumeric exercises the pure-numeric
// path so the helper is testable on hosts without a rich /etc/group.
// De-duplication and order preservation are load-bearing: the runner
// passes the list to setgroups(2) verbatim and the kernel does not
// itself de-dup.
func TestResolveSupplementaryGroupsNumeric(t *testing.T) {
	gids, _ := resolveGroups(&DirLoader{}, []string{"0", "10", "0", "20"})
	if len(gids) != 3 {
		t.Fatalf("len = %d, want 3 (dedup collapses the second 0); got %v", len(gids), gids)
	}
	if gids[0] != 0 || gids[1] != 10 || gids[2] != 20 {
		t.Errorf("gids = %v, want [0 10 20] in that order", gids)
	}
}

// TestResolveSupplementaryGroupsEmpty covers the two flavours of
// "nothing to install": nil input and a slice of blanks. Both must
// return nil so the caller can treat "unset" and "explicitly blank"
// identically (see loader.applySupplementaryGroups no-op path).
func TestResolveSupplementaryGroupsEmpty(t *testing.T) {
	if got, _ := resolveGroups(&DirLoader{}, nil); got != nil {
		t.Errorf("nil input: got %v, want nil", got)
	}
	if got, _ := resolveGroups(&DirLoader{}, []string{"", "  "}); got != nil {
		t.Errorf("blank input: got %v, want nil", got)
	}
}

// TestResolveSupplementaryGroupsUnknownSkipped verifies the
// intentional forgiving behaviour: an unresolvable group name is
// logged and skipped, not fatal. Rationale mirrors resolveRunAs's
// forgiveness — a typo shouldn't drop the whole service.
func TestResolveSupplementaryGroupsUnknownSkipped(t *testing.T) {
	gids, _ := resolveGroups(&DirLoader{},
		[]string{"nosuchgroup-supp-probe", "0"})
	if len(gids) != 1 || gids[0] != 0 {
		t.Errorf("gids = %v, want [0] (unknown skipped)", gids)
	}
}

// TestParseSupplementaryGroupsScalar verifies the space-separated
// list parser + = vs += semantics. The whole point of a directive
// (over shoving supplementary groups into `run-as = user:g1:g2:g3`
// chpst-style) is that this scans as a list.
func TestParseSupplementaryGroupsScalar(t *testing.T) {
	src := `
type = process
command = /bin/true
supplementary-groups = wheel adm ssl-cert
`
	desc, err := Parse(strings.NewReader(src), "svc", "test-file")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := []string{"wheel", "adm", "ssl-cert"}
	if got := desc.SupplementaryGroups; !stringSliceEq(got, want) {
		t.Errorf("SupplementaryGroups = %v, want %v", got, want)
	}
}

func TestParseSupplementaryGroupsAppend(t *testing.T) {
	src := `
type = process
command = /bin/true
supplementary-groups = wheel
supplementary-groups += adm ssl-cert
`
	desc, err := Parse(strings.NewReader(src), "svc", "test-file")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := []string{"wheel", "adm", "ssl-cert"}
	if got := desc.SupplementaryGroups; !stringSliceEq(got, want) {
		t.Errorf("SupplementaryGroups = %v, want %v", got, want)
	}
}

// TestParseSupplementaryGroupsRebind covers the = (not +=) case
// after a prior assignment: the second line REPLACES rather than
// appends. Matches every other list directive in slinit.
func TestParseSupplementaryGroupsRebind(t *testing.T) {
	src := `
type = process
command = /bin/true
supplementary-groups = wheel adm
supplementary-groups = ssl-cert
`
	desc, err := Parse(strings.NewReader(src), "svc", "test-file")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := []string{"ssl-cert"}
	if got := desc.SupplementaryGroups; !stringSliceEq(got, want) {
		t.Errorf("SupplementaryGroups = %v, want %v", got, want)
	}
}

func stringSliceEq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// End to end through the loader: a service file naming a user that does
// not exist must not run its command. It used to load with run-as
// dropped and run as slinit's own user — root, for PID 1.
func TestLoadedServiceWithUnknownRunAsDoesNotRun(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	ss := service.NewServiceSet(&testReloadLogger{})
	loader := NewDirLoader(ss, []string{dir})
	ss.SetLoader(loader)
	writeServiceFile(t, dir, "svc",
		"type = process\nrun-as = nosuchuser-slinit-test\ncommand = /bin/sh -c 'touch "+marker+"; sleep 60'\n")

	svc, err := loader.LoadService("svc")
	if err != nil {
		t.Fatalf("load: %v", err) // still loads: the user may appear before the start
	}
	ss.StartService(svc)
	deadline := time.Now().Add(2 * time.Second)
	for svc.State() != service.StateStopped && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if st := svc.State(); st != service.StateStopped {
		ss.StopService(svc)
		t.Fatalf("state = %v, want STOPPED (start refused)", st)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("command ran although its run-as user does not exist")
	}
}

func resolveRunAs(spec string) (uid, gid uint32, ok bool) {
	uid, gid, err := process.ResolveRunAs(spec)
	return uid, gid, err == nil
}

// With a user database that does not answer, loading a service with run-as
// takes a moment, not minutes, and the next ones less. The service is left
// for the start to look the user up, and is not given slinit's own.
func TestLoadGivesUpTheUserLookup(t *testing.T) {
	over := make(chan struct{})
	old, oldLimit := nss.LookupUser, loadLookupTimeout
	t.Cleanup(func() { close(over); nss.LookupUser, loadLookupTimeout = old, oldLimit })
	nss.LookupUser = func(string) (*user.User, error) { <-over; return nil, errors.New("no answer") }
	loadLookupTimeout = 10 * time.Millisecond

	dir := t.TempDir()
	ss := service.NewServiceSet(&testReloadLogger{})
	loader := NewDirLoader(ss, []string{dir})
	ss.SetLoader(loader)
	for _, n := range []string{"a", "b"} {
		writeServiceFile(t, dir, n, "type = process\nrun-as = slinit-test-load\ncommand = /bin/true\n")
		loaded := make(chan error, 1)
		go func() { _, err := loader.LoadService(n); loaded <- err }()
		select {
		case err := <-loaded:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("the load waits for the user database")
		}
		if n == "a" {
			if loader.lookupGaveUp.IsZero() {
				t.Error("not noted that the database does not answer")
			}
			loadLookupTimeout = time.Hour // not waited for again
		}
	}
	svc := ss.FindService("a", false)
	ss.StartService(svc)
	if st := svc.State(); st != service.StateStarting {
		t.Errorf("%v, want STARTING: the start looks the user up", st)
	}
	ss.StopService(svc)
	for end := time.Now().Add(10 * time.Second); svc.State() != service.StateStopped; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%v: the stop waits for the look-up", svc.State())
		}
	}
}

func resolveGroups(dl *DirLoader, specs []string) ([]uint32, error) {
	desc := &ServiceDescription{SupplementaryGroups: specs}
	err := dl.resolveSupplementaryGroups("svc", desc)
	return desc.supplementaryGIDs, err
}

// So are supplementary-groups with a database that does not answer: a load
// takes a moment and leaves them to the start. A running service keeps those
// it has, unless the reload changes them: then its process is not launched
// again with them.
func TestLoadGivesUpTheGroupLookup(t *testing.T) {
	old, oldLimit := nss.LookupGroup, loadLookupTimeout
	over := make(chan struct{})
	t.Cleanup(func() { close(over); nss.LookupGroup, loadLookupTimeout = old, oldLimit })
	dead := func(name string) (*user.Group, error) { <-over; return nil, user.UnknownGroupError(name) }
	loadLookupTimeout = 10 * time.Millisecond

	dir, ss, loader := newReloadTestLoader(t)
	ran := filepath.Join(t.TempDir(), "ran")
	const groups = "supplementary-groups = slinit-test-nogroup\n"
	body := "type = process\ncommand = /bin/sh -c 'echo >> " + ran + "; exec sleep 600'\nsmooth-recovery = yes\nrestart-delay = 0\n"
	ss.WithGraphLock(func() { nss.LookupGroup = dead })
	writeServiceFile(t, dir, "a", body+groups)
	svc, err := loader.LoadService("a")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	ss.StartService(svc)
	if st := svc.State(); st != service.StateStarting {
		t.Errorf("%v, want STARTING: the start looks the groups up", st)
	}
	wait := func(what string, done func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: %v", what, svc.State())
			}
		}
	}
	ss.StopService(svc)
	wait("the stop", func() bool { return svc.State() == service.StateStopped })

	// Up without a group (root is needed to set one), the database gone.
	reload := func(extra string) {
		t.Helper()
		writeServiceFile(t, dir, "a", body+extra)
		var err error
		ss.WithGraphLock(func() { _, err = loader.ReloadService(svc) })
		if err != nil {
			t.Fatal(err)
		}
	}
	pid := func() (pid int) {
		ss.WithGraphLock(func() { pid = svc.PID() })
		return pid
	}
	runs := func() int { b, _ := os.ReadFile(ran); return len(b) }
	reload("")
	ss.StartService(svc)
	wait("the start", func() bool { return pid() > 0 && runs() == 1 })
	reload("description = new\n")
	first := pid()
	syscall.Kill(first, syscall.SIGKILL)
	wait("the recovery", func() bool { return runs() == 2 && pid() != first })
	reload(groups)
	syscall.Kill(pid(), syscall.SIGKILL)
	wait("the end of the run", func() bool { return svc.State() == service.StateStopped || runs() > 2 })
	if n := runs(); n != 2 {
		t.Errorf("%d runs: launched again without the groups", n)
	}
	ss.StopService(svc)
	wait("the stop", func() bool { return svc.State() == service.StateStopped })
}

// What a reload of a running service makes of run-as, the groups and the
// variables it leaves as they were, when the database cannot tell (the run keeps them) and when it
// says that the user, or a group, is gone. The next start asks again.
func TestReloadWithoutTheUser(t *testing.T) {
	for _, c := range []struct {
		name   string
		answer func(over chan struct{}) error // nil: never
		gone   bool
		fails  bool // a database error fails the groups' reload
	}{
		{"gone", func(chan struct{}) error { return user.UnknownUserError("x") }, true, false},
		{"no answer", func(over chan struct{}) error { <-over; return errors.New("late") }, false, false},
		{"database error", func(chan struct{}) error { return errors.New("input/output error") }, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ou, og, oldLimit := nss.LookupUser, nss.LookupGroup, loadLookupTimeout
			over := make(chan struct{})
			dir, ss, loader := newReloadTestLoader(t)
			t.Cleanup(func() {
				close(over)
				ss.WithGraphLock(func() { nss.LookupUser, nss.LookupGroup, loadLookupTimeout = ou, og, oldLimit })
			})
			// slinit's own ids, which need no privilege.
			nss.LookupUser = func(string) (*user.User, error) {
				return &user.User{Username: "keep", Uid: "0", Gid: "0"}, nil
			}
			nss.LookupGroup = func(string) (*user.Group, error) { return &user.Group{Gid: "39"}, nil }
			ran := filepath.Join(t.TempDir(), "ran")
			const tail = "run-as = slinit-test-keep\nload-options = export-passwd-vars\n"
			user1 := "type = process\ncommand = /bin/sh -c 'echo >> " + ran +
				"; exec sleep 600'\nsmooth-recovery = yes\nrestart = no\nrestart-delay = 0\n" + tail
			writeServiceFile(t, dir, "a", user1)
			svc, err := loader.LoadService("a")
			if err != nil {
				t.Fatal(err)
			}
			wait := func(what string, done func() bool) {
				t.Helper()
				for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(time.Millisecond) {
					if time.Now().After(end) {
						t.Fatalf("%s: %v", what, svc.State())
					}
				}
			}
			pid := func() (pid int) {
				ss.WithGraphLock(func() { pid = svc.PID() })
				return pid
			}
			runs := func() int { b, _ := os.ReadFile(ran); return len(b) }
			// Without an answer the start waits or fails.
			askedByTheStart := func(svc service.Service) {
				t.Helper()
				ss.StopService(svc)
				wait("the stop of "+svc.Name(), func() bool { return svc.State() == service.StateStopped })
				ss.StartService(svc)
				waiting := c.name == "no answer"
				wait("the next start", func() bool { return waiting || svc.State() != service.StateStarting })
				hook := ""
				ss.WithGraphLock(func() { hook = svc.(interface{ RunningStateHook() string }).RunningStateHook() })
				if st := svc.State(); waiting != (hook != "") || st == service.StateStarted {
					t.Errorf("the next start of %s: %v, looking up %q", svc.Name(), st, hook)
				}
				ss.StopService(svc)
				wait("the end of "+svc.Name(), func() bool { return svc.State() == service.StateStopped })
			}
			ss.StartService(svc)
			wait("the start", func() bool { return pid() > 0 && runs() == 1 })
			first := pid()

			ss.WithGraphLock(func() {
				loadLookupTimeout = 10 * time.Millisecond
				nss.LookupUser = func(string) (*user.User, error) { return nil, c.answer(over) }
			})
			writeServiceFile(t, dir, "a", user1+"description = new\n")
			ss.WithGraphLock(func() { _, err = loader.ReloadService(svc) })
			if err != nil || pid() != first {
				t.Fatalf("the reload: %v, pid %d, was %d", err, pid(), first)
			}
			if got := svc.Record().GetAllEnv()["USER"]; (got == "keep") == c.gone {
				t.Errorf("USER=%q after the reload", got)
			}
			if c.gone {
				// A later reload that gets no answer does not bring it back.
				ss.WithGraphLock(func() {
					nss.LookupUser = func(string) (*user.User, error) { return nil, errors.New("input/output error") }
				})
				writeServiceFile(t, dir, "a", user1+"description = newer\n")
				ss.WithGraphLock(func() { _, err = loader.ReloadService(svc) })
				if err != nil {
					t.Fatal(err)
				}
			}
			syscall.Kill(first, syscall.SIGKILL)
			if c.gone {
				wait("the end of the run", func() bool { return svc.State() == service.StateStopped || runs() > 1 })
			} else {
				wait("the recovery", func() bool { return svc.State() == service.StateStopped || runs() > 1 && pid() > 0 })
			}
			if n := runs(); (n == 1) != c.gone {
				t.Errorf("%d runs", n)
			}
			askedByTheStart(svc)
			if n := runs(); n > 2 || c.gone && n > 1 {
				t.Errorf("%d runs: one without a look-up", n)
			}

			// The groups: one that is gone is left out, as at a start.
			// They need no run-as to be set.
			ss.WithGraphLock(func() { loadLookupTimeout = oldLimit })
			const body = "type = scripted\ncommand = /bin/true\nsupplementary-groups = slinit-test-g 7\n"
			writeServiceFile(t, dir, "g", body)
			g, err := loader.LoadService("g")
			if err != nil {
				t.Fatal(err)
			}
			ss.StartService(g)
			wait("the start of g", func() bool { return g.State() == service.StateStarted })
			gids := func() (l []uint32) {
				ss.WithGraphLock(func() {
					v := reflect.ValueOf(g).Elem().FieldByName("supplementaryGIDs")
					for i := range v.Len() {
						l = append(l, uint32(v.Index(i).Uint()))
					}
				})
				return l
			}
			if got := gids(); !slices.Equal(got, []uint32{39, 7}) {
				t.Fatalf("groups %v", got)
			}
			ss.WithGraphLock(func() {
				loadLookupTimeout = 10 * time.Millisecond
				nss.LookupGroup = func(string) (*user.Group, error) {
					if c.gone {
						return nil, user.UnknownGroupError("slinit-test-g")
					}
					return nil, c.answer(over)
				}
			})
			writeServiceFile(t, dir, "g", body+"description = new\n")
			ss.WithGraphLock(func() { _, err = loader.ReloadService(g) })
			want := []uint32{39, 7}
			if c.gone {
				want = want[1:]
			}
			if got := gids(); (err != nil) != c.fails || !slices.Equal(got, want) {
				t.Errorf("after the reload: groups %v, %v; want %v", got, err, want)
			}
			if c.name == "no answer" {
				askedByTheStart(g)
			}
			ss.StopService(g)
		})
	}
}

// export-passwd-vars takes its look-up along: given up at load, made by the
// start, and the variables there before the process is.
func TestLoadGivesUpThePasswdVars(t *testing.T) {
	old, oldLimit := nss.LookupUserID, loadLookupTimeout
	t.Cleanup(func() { nss.LookupUserID, loadLookupTimeout = old, oldLimit })
	answer := make(chan struct{})
	found := &user.User{Username: "slinit-test-vars", HomeDir: "/home/t", Uid: "77", Gid: "78"}
	nss.LookupUserID = func(string) (*user.User, error) { <-answer; return found, nil }
	loadLookupTimeout = 10 * time.Millisecond

	dir, ss, loader := newReloadTestLoader(t)
	out := filepath.Join(t.TempDir(), "out")
	body := "type = process\ncommand = /bin/sh -c 'echo $$USER $$HOME $$GID $$DINIT_SERVICE > " + out + ".new; mv " + out + ".new " + out +
		"; exec sleep 600'\nload-options = export-passwd-vars export-service-name\n"
	writeServiceFile(t, dir, "vars", body)
	svc, err := loader.LoadService("vars")
	if err != nil {
		t.Fatal(err)
	}
	wait := func(what string, done func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: %v", what, svc.State())
			}
		}
	}
	ss.StartService(svc)
	if st := svc.State(); st != service.StateStarting {
		t.Errorf("%v, want STARTING: the start looks the user up", st)
	}
	close(answer)
	wait("the process", func() bool { _, err := os.Stat(out); return err == nil })
	if b, _ := os.ReadFile(out); string(b) != "slinit-test-vars /home/t 78 vars\n" {
		t.Errorf("environment %q", b)
	}

	// Running, a reload without an answer takes nothing away.
	over := make(chan struct{})
	ss.WithGraphLock(func() {
		nss.LookupUserID = func(string) (*user.User, error) { <-over; return nil, errors.New("no answer") }
	})
	writeServiceFile(t, dir, "vars", body+"description = new\n")
	ss.WithGraphLock(func() { _, err = loader.ReloadService(svc) })
	if env := svc.Record().GetAllEnv(); err != nil || env["USER"] != "slinit-test-vars" || env["GID"] != "78" {
		t.Errorf("after the reload: %v, %v", env, err)
	}
	ss.StopService(svc)
	wait("the stop", func() bool { return svc.State() == service.StateStopped })

	// Nor does a start keep those of a user that is gone by then.
	os.Remove(out)
	close(over) // the reload's look-up, which this one would join
	ss.WithGraphLock(func() {
		nss.LookupUserID = func(string) (*user.User, error) { return nil, user.UnknownUserError("x") }
	})
	ss.StartService(svc)
	wait("the process", func() bool { _, err := os.Stat(out); return err == nil })
	if env := svc.Record().GetAllEnv(); env["USER"] != "" || env["DINIT_SERVICE"] != "vars" {
		t.Errorf("started without the user: %v", env)
	}
	ss.StopService(svc)
	wait("the stop", func() bool { return svc.State() == service.StateStopped })
}

// The user of run-as = user:group, and a number, have them too.
func TestPasswdVarsUser(t *testing.T) {
	ou, oi := nss.LookupUser, nss.LookupUserID
	t.Cleanup(func() { nss.LookupUser, nss.LookupUserID = ou, oi })
	nss.LookupUser = func(n string) (*user.User, error) { return &user.User{Username: n, Uid: "1"}, nil }
	nss.LookupUserID = func(n string) (*user.User, error) { return &user.User{Username: "id" + n, Uid: n}, nil }
	for runAs, want := range map[string]string{"ann": "ann", "ann:staff": "ann", "31000:5": "id31000", "": "id" + strconv.Itoa(os.Getuid())} {
		if vars, err := passwdVarsLookup(runAs)(t.Context()); err != nil || vars["USER"] != want {
			t.Errorf("%q: %v, %v; want %s", runAs, vars, err, want)
		}
	}
}

// Without an answer only what is in force still is kept. From A to B it is not
// any more, nor when B is loaded again, nor back at A: a start has to tell.
func TestReloadsWithoutAnAnswer(t *testing.T) {
	for _, what := range []string{"run-as", "supplementary-groups"} {
		ou, og, oldLimit := nss.LookupUser, nss.LookupGroup, loadLookupTimeout
		over := make(chan struct{})
		nss.LookupUser = func(n string) (*user.User, error) { return &user.User{Username: n, Uid: "0", Gid: "0"}, nil }
		nss.LookupGroup = func(string) (*user.Group, error) { return &user.Group{Gid: "39"}, nil }
		dir, ss, loader := newReloadTestLoader(t)
		t.Cleanup(func() {
			close(over)
			ss.WithGraphLock(func() { nss.LookupUser, nss.LookupGroup, loadLookupTimeout = ou, og, oldLimit })
		})
		body := "type = scripted\ncommand = /bin/true\n"
		if what == "run-as" {
			body += "load-options = export-passwd-vars\n"
		}
		body += what + " = slinit-test-"
		writeServiceFile(t, dir, "s", body+"a\n")
		svc, err := loader.LoadService("s")
		if err != nil {
			t.Fatal(err)
		}
		ss.StartService(svc)
		for end := time.Now().Add(20 * time.Second); svc.State() != service.StateStarted; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: %v", what, svc.State())
			}
		}
		ss.WithGraphLock(func() {
			loadLookupTimeout = 10 * time.Millisecond
			nss.LookupUser = func(string) (*user.User, error) { <-over; return nil, errors.New("late") }
			nss.LookupGroup = func(string) (*user.Group, error) { <-over; return nil, errors.New("late") }
		})
		for i, step := range []struct {
			name string
			kept bool
		}{{"a", true}, {"b", false}, {"b", false}, {"a", false}} {
			writeServiceFile(t, dir, "s", fmt.Sprintf("%s%s\ndescription = %d\n", body, step.name, i))
			ss.WithGraphLock(func() { _, err = loader.ReloadService(svc) })
			if err != nil {
				t.Fatal(err)
			}
			rec := svc.Record()
			if kept := rec.RunAsInForce() && rec.GroupsInForce(); kept != step.kept || !rec.IDsPending() {
				t.Errorf("%s, reload %d (%s): in force %v, pending %v", what, i, step.name, kept, rec.IDsPending())
			}
			if u, has := rec.GetAllEnv()["USER"]; what == "run-as" && has != step.kept {
				t.Errorf("reload %d (%s): USER=%q", i, step.name, u)
			}
		}
		ss.StopService(svc)
		ss.WithGraphLock(func() { loadLookupTimeout = oldLimit })
	}
}

// Found at load, the variables stay when the start, which looks up the groups
// and them again, has an answer for the groups alone.
func TestPasswdVarsOfTheLoadStay(t *testing.T) {
	ou, og, oldLimit := nss.LookupUser, nss.LookupGroup, loadLookupTimeout
	dir, ss, loader := newReloadTestLoader(t)
	t.Cleanup(func() {
		ss.WithGraphLock(func() { nss.LookupUser, nss.LookupGroup, loadLookupTimeout = ou, og, oldLimit })
	})
	loadLookupTimeout = 2 * time.Second // the groups' look-up uses it up
	over := make(chan struct{})
	var down atomic.Bool
	nss.LookupUser = func(n string) (*user.User, error) {
		if down.Load() {
			return nil, errors.New("down")
		}
		return &user.User{Username: n, Uid: "0", Gid: "0"}, nil
	}
	nss.LookupGroup = func(string) (*user.Group, error) {
		if !down.Load() {
			<-over
			return nil, errors.New("late")
		}
		return &user.Group{Gid: "0"}, nil
	}
	writeServiceFile(t, dir, "s", "type = scripted\ncommand = /bin/true\nrun-as = slinit-test-a\n"+
		"supplementary-groups = slinit-test-g\nload-options = export-passwd-vars\n")
	svc, err := loader.LoadService("s")
	close(over)
	if err != nil {
		t.Fatal(err)
	}
	if u := svc.Record().GetAllEnv()["USER"]; u != "slinit-test-a" || !svc.Record().IDsPending() {
		t.Fatalf("after the load: USER=%q, pending %v", u, svc.Record().IDsPending())
	}
	down.Store(true)
	ss.StartService(svc)
	for end := time.Now().Add(20 * time.Second); svc.State() != service.StateStarted; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not started: %v", svc.State())
		}
	}
	if u := svc.Record().GetAllEnv()["USER"]; u != "slinit-test-a" {
		t.Errorf("after the start: USER=%q", u)
	}
	ss.StopService(svc)
}

// A user that does not exist at load but does at the start, created during
// boot, has its variables too, by name and by number.
func TestPasswdVarsOfALateUser(t *testing.T) {
	ou, oi := nss.LookupUser, nss.LookupUserID
	t.Cleanup(func() { nss.LookupUser, nss.LookupUserID = ou, oi })
	for _, runAs := range []string{"slinit-test-late", "slinit-test-late:0", "0:0"} {
		dir, ss, loader := newReloadTestLoader(t)
		nss.LookupUser = func(n string) (*user.User, error) { return nil, user.UnknownUserError(n) }
		nss.LookupUserID = func(string) (*user.User, error) { return nil, user.UnknownUserIdError(0) }
		out := filepath.Join(t.TempDir(), "out")
		writeServiceFile(t, dir, "late", "type = scripted\ncommand = /bin/sh -c 'echo $$USER $$HOME > "+out+
			"'\nload-options = export-passwd-vars\nrun-as = "+runAs+"\n")
		svc, err := loader.LoadService("late")
		if err != nil {
			t.Fatal(err)
		}
		wait := func(st service.ServiceState) {
			t.Helper()
			for end := time.Now().Add(20 * time.Second); svc.State() != st; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("%s: %v, want %v", runAs, svc.State(), st)
				}
			}
		}
		late := func(string) (*user.User, error) {
			return &user.User{Username: "late", HomeDir: "/home/late", Uid: "0", Gid: "0"}, nil
		}
		ss.WithGraphLock(func() { nss.LookupUser, nss.LookupUserID = late, late })
		ss.StartService(svc)
		wait(service.StateStarted)
		if b, _ := os.ReadFile(out); string(b) != "late /home/late\n" {
			t.Errorf("%s: environment %q", runAs, b)
		}
		ss.StopService(svc)
		wait(service.StateStopped)
	}
}

// The load tells the service who its run-as is, for HOME of a user who is not
// in /etc/passwd, and a reload to a number with a group takes that back.
func TestLoadNotesTheRunAsUser(t *testing.T) {
	old := nss.LookupUser
	t.Cleanup(func() { nss.LookupUser = old })
	nss.LookupUser = func(n string) (*user.User, error) {
		return &user.User{Username: n, Uid: "4242", Gid: "4242", HomeDir: "/home/" + n}, nil
	}
	_, set, dl := newReloadTestLoader(t)
	svc := service.NewProcessService(set, "s")
	dl.applyRunAs(svc, &ServiceDescription{RunAs: "ldapuser"})
	if u := svc.Record().RunAsUser(); u == nil || u.HomeDir != "/home/ldapuser" {
		t.Errorf("after the load: %+v", u)
	}
	for _, runAs := range []string{"4242:4242", ""} {
		dl.applyRunAs(svc, &ServiceDescription{RunAs: "ldapuser"})
		dl.applyRunAs(svc, &ServiceDescription{RunAs: runAs})
		if u := svc.Record().RunAsUser(); u != nil {
			t.Errorf("run-as = %q after a reload: still %+v", runAs, u)
		}
	}
}
