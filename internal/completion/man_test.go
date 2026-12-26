package completion

import (
	"os"
	"testing"
)

// Every flag a program under cmd/ registers is in its man page. The
// tools with a completion test are checked there too, with their verbs;
// this covers the daemons and helpers that have no completions.
func TestEveryFlagIsInTheManPage(t *testing.T) {
	// checkMan finds doc/man from a tool's own directory.
	dirs, err := os.ReadDir("../../cmd")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		opts, err := FlagsFromSource("../../cmd/" + d.Name())
		if err != nil {
			t.Fatal(err)
		}
		checkMan(t, d.Name(), opts, nil)
	}
}

// A description that starts with another option does not rename the one
// it describes (--smart-relinquish-var was offered as --relinquish-var).
func TestParseHelpDescriptionStartsWithAnOption(t *testing.T) {
	opts, _ := ParseHelp("t", "Options:\n      --smart-x      --x only when needed\n  -q, --quiet        Quiet\n")
	if len(opts) != 2 || opts[0].Long != "--smart-x" || opts[1].Long != "--quiet" {
		t.Errorf("options %+v", opts)
	}
}
