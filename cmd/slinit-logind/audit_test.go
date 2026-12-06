package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// auditWorld gives a test a /proc of its own and no container, and
// returns a writer of a pid's sessionid.
func auditWorld(t *testing.T) func(pid uint32, content string) {
	t.Helper()
	proc := t.TempDir()
	origProc, origCont := procDir, auditInContainer
	procDir = proc
	auditInContainer = func() bool { return false }
	t.Cleanup(func() { procDir, auditInContainer = origProc, origCont })
	return func(pid uint32, content string) {
		dir := filepath.Join(proc, strconv.FormatUint(uint64(pid), 10))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "sessionid"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The session's Audit is the kernel's audit session of its leader, read
// from /proc/LEADER/sessionid as systemd's audit_session_from_pid does;
// unset (4294967295, or 0), unreadable or malformed is 0.
func TestAuditSessionOfLeader(t *testing.T) {
	put := auditWorld(t)
	for _, c := range []struct {
		content string
		want    uint32
	}{
		{"17", 17},
		{"17\n", 17},
		{"4294967294", 4294967294},
		{"4294967295", 0}, // AUDIT_SESSION_INVALID: not in an audit session
		{"0", 0},
		{"", 0},
		{"-1", 0},
		{"17x", 0},
		{"0x11", 0},
		{"4294967296", 0},
		{strings.Repeat("1", 64), 0},
		{"1 7", 0},
	} {
		put(4242, c.content)
		if got := auditSessionOf(4242); got != c.want {
			t.Errorf("sessionid %q: Audit=%d, want %d", c.content, got, c.want)
		}
	}
	if got := auditSessionOf(5151); got != 0 {
		t.Errorf("no /proc entry: Audit=%d", got)
	}
	if got := auditSessionOf(0); got != 0 {
		t.Errorf("no leader: Audit=%d", got)
	}
	// In a container audit is the host's, as systemd says: not used.
	put(4242, "17")
	auditInContainer = func() bool { return true }
	if got := auditSessionOf(4242); got != 0 {
		t.Errorf("in a container: Audit=%d", got)
	}
}

// The recorded id is what Session.Audit, the Varlink runtime and the
// /run/systemd/sessions record carry; 0 is left out of the latter two,
// as systemd leaves an invalid one out.
func TestAuditExported(t *testing.T) {
	m, h := exportBus(t)
	origCompat, origState := compatRoot, stateRoot
	compatRoot, stateRoot = t.TempDir(), t.TempDir()
	t.Cleanup(func() { compatRoot, stateRoot = origCompat, origState })
	if err := os.MkdirAll(filepath.Join(stateRoot, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := SessionRecord{ID: "c1", UserID: 1000, Audit: 17}
	putSession(t, rec)
	m.registerSessionObject(rec)
	if got := objProp(t, h, sessionPath("c1"), sessionIface, "Audit"); got != uint32(17) {
		t.Errorf("Session.Audit=%v, want 17", got)
	}
	if err := writeCompatSessionFile(rec); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(compatSessionFile("c1")); !strings.Contains(string(b), "\nAUDIT=17\n") {
		t.Errorf("record without AUDIT=17:\n%s", b)
	}
	x := &vlListCtx{m: m}
	if got := x.session(rec).Runtime.Audit; got == nil || *got != 17 {
		t.Errorf("Varlink runtime Audit=%v, want 17", got)
	}

	rec = SessionRecord{ID: "c2", UserID: 1000}
	putSession(t, rec)
	m.registerSessionObject(rec)
	if got := objProp(t, h, sessionPath("c2"), sessionIface, "Audit"); got != uint32(0) {
		t.Errorf("Session.Audit=%v for none, want 0", got)
	}
	if err := writeCompatSessionFile(rec); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(compatSessionFile("c2")); strings.Contains(string(b), "AUDIT=") {
		t.Errorf("AUDIT= written for none:\n%s", b)
	}
	if got := x.session(rec).Runtime.Audit; got != nil {
		t.Errorf("Varlink runtime Audit=%v for none", *got)
	}
}

// CreateSession records its leader's audit session. In a user
// namespace, as CreateSession needs root.
func TestCreateSessionRecordsAudit(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	recordCtl(t)
	t.Cleanup(func() { m.userMgrs.inflight.Wait() })
	put := auditWorld(t)
	leader := nsLeader(t)
	put(leader, "42\n")
	id, _, _, _, _, _, _, _, derr := m.CreateSession(root, 0, leader,
		"login", "tty", "background", "", "", 0, "", "", false, "", "", nil)
	if derr != nil {
		t.Fatalf("CreateSession: %v", derr)
	}
	t.Cleanup(func() { _ = m.releaseSession(id) })
	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) {
		t.Fatalf("no record of %s", id)
	}
	if rec.Audit != 42 {
		t.Errorf("recorded Audit=%d, want 42", rec.Audit)
	}
}
