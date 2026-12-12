package control

import (
	"strings"
	"testing"
)

// The server refuses -u names past the bounds of journal.CompileUnits
// with the journal error reply, before it looks at the ring: thousands
// of glob patterns in one request kept a PID 1 core busy for seconds.
func TestJournalQueryUnitsBounded(t *testing.T) {
	buf := setJournalGlobalForTest(t, 32)
	pushMatchEvents(buf)
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	many := make([]string, 6000)
	for i := range many {
		many[i] = "a*a*a*b"
	}
	for _, units := range [][]string{many, {strings.Repeat("a", 300)}, {"x[y"}} {
		got, term, errp := queryMsgs(t, sockPath, JournalQueryRequest{Units: units})
		if term != RplyJournalErr || got != "" || !strings.Contains(errp, "bad unit") {
			t.Errorf("%d units (%.20q): %q, term %d %q; want RplyJournalErr bad unit", len(units), units[0], got, term, errp)
		}
	}
	if _, term, errp := queryMsgs(t, sockPath, JournalQueryRequest{Units: []string{"sshd.service", "c*"}}); term != RplyJournalDone {
		t.Errorf("ordinary units: term %d %q", term, errp)
	}
}
