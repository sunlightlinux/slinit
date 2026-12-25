package control

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestReplyWord(t *testing.T) {
	for rply, want := range map[uint8]string{
		RplyBadReq:       "52 (the daemon does not know this request",
		RplyShuttingDown: "69 (the system is shutting down)",
		RplyNoService:    "60 (no such service)",
	} {
		if got := ReplyWord(rply); !strings.HasPrefix(got, want) {
			t.Errorf("ReplyWord(%d) = %q, want %q...", rply, got, want)
		}
	}
	// A reply that is no refusal has only its number.
	if got := ReplyWord(RplySvcInfo); got != "62" {
		t.Errorf("ReplyWord(SvcInfo) = %q", got)
	}
}

// TestNoBareReplyNumber keeps the commands from printing the number of a
// reply without its meaning.
func TestNoBareReplyNumber(t *testing.T) {
	bare := regexp.MustCompile(`\brepl(y|ied)[^%"]*%d.*\brply\b`)
	files, err := filepath.Glob("../../cmd/*/*.go")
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
				t.Errorf("%s:%d: use %%s with ReplyWord(rply): %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
