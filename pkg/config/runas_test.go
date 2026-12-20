package config

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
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
	gids, _ := resolveSupplementaryGroups("svc", []string{"0", "10", "0", "20"})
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
	if got, _ := resolveSupplementaryGroups("svc", nil); got != nil {
		t.Errorf("nil input: got %v, want nil", got)
	}
	if got, _ := resolveSupplementaryGroups("svc", []string{"", "  "}); got != nil {
		t.Errorf("blank input: got %v, want nil", got)
	}
}

// TestResolveSupplementaryGroupsUnknownSkipped verifies the
// intentional forgiving behaviour: an unresolvable group name is
// logged and skipped, not fatal. Rationale mirrors resolveRunAs's
// forgiveness — a typo shouldn't drop the whole service.
func TestResolveSupplementaryGroupsUnknownSkipped(t *testing.T) {
	gids, _ := resolveSupplementaryGroups("svc",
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
