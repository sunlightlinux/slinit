package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
)

func TestReplyWord(t *testing.T) {
	for rply, want := range map[uint8]string{
		control.RplyBadReq:       "52 (the daemon does not know this request",
		control.RplyShuttingDown: "69 (the system is shutting down)",
		control.RplyNoService:    "60 (no such service)",
	} {
		if got := replyWord(rply); !strings.HasPrefix(got, want) {
			t.Errorf("replyWord(%d) = %q, want %q...", rply, got, want)
		}
	}
	// A reply that is no refusal has only its number.
	if got := replyWord(control.RplySvcInfo); got != "62" {
		t.Errorf("replyWord(SvcInfo) = %q", got)
	}
}

// TestNoBareReplyNumber keeps a new command from printing the number of
// a reply without its meaning.
func TestNoBareReplyNumber(t *testing.T) {
	bare := regexp.MustCompile(`unexpected reply:? %d`)
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no sources: %v", err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if bare.MatchString(line) && !strings.Contains(line, "Sprintf") {
				t.Errorf("%s:%d: use %%s with replyWord(rply): %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
