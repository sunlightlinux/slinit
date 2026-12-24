package control

import (
	"strings"
	"testing"
)

// PID 1 refuses identifier patterns past the bound before it looks at the
// ring; within it, it answers.
func TestJournalQueryIdentifierPatternsBounded(t *testing.T) {
	buf := setJournalGlobalForTest(t, 32)
	pushMatchEvents(buf)
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	many := []string{strings.Repeat("a*", 5000)}
	for _, req := range []JournalQueryRequest{{Identifiers: many}, {ExcludeIdentifiers: many}} {
		if _, term, errp := queryMsgs(t, sockPath, req); term != RplyJournalErr || !strings.Contains(errp, "bad identifier") {
			t.Errorf("term %d %q; want RplyJournalErr bad identifier", term, errp)
		}
	}
	if got, term, errp := queryMsgs(t, sockPath, JournalQueryRequest{Identifiers: []string{"*"}}); term != RplyJournalDone || got == "" {
		t.Errorf("-t '*': %q, term %d %q", got, term, errp)
	}
}
