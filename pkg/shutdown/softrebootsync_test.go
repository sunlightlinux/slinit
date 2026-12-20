package shutdown

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
)

// The journal's tail is synced within a fixed time, so what others left to
// be written goes out before it, for as long as that makes progress.
func TestSoftRebootSyncsBeforeTheJournalTail(t *testing.T) {
	shortLateWrites(t)
	origExec, origCmd := execFunc, syncChildCmd
	t.Cleanup(func() { execFunc, syncChildCmd = origExec, origCmd })
	journalTailTimeout = 30 * time.Second
	var order []string
	syncChildCmd = func() *exec.Cmd { order = append(order, "sync"); return origCmd() }
	persistJournalTail = func(*logging.Logger) { order = append(order, "tail") }
	execFunc = func(string, []string, []string) error { order = append(order, "exec"); return nil }
	if err := SoftReboot(testLogger(), nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(order, " "); got != "sync tail sync exec" {
		t.Errorf("order %q", got)
	}
}
