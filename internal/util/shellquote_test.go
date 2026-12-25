package util

import (
	"os/exec"
	"testing"
)

func TestQuoteEnvValue(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "plain": "plain", "a b\tc": "a b\tc", `it's $HOME "x" \n`: `it's $HOME "x" \n`, "é=1": "é=1",
		"a\nB=2":     `$'a\nB=2'`,
		"\x1b[1m\r'": `$'\033[1m\r\''`,
		"a\\\né\x7f": `$'a\\\né\177'`,
		"\xff1":      `$'\3771'`,
		"$'x'":       `$'$\'x\''`,
	} {
		got := QuoteEnvValue(in)
		if got != want {
			t.Errorf("QuoteEnvValue(%q) = %s, want %s", in, got, want)
		}
		bash, err := exec.LookPath("bash")
		if got == in || err != nil {
			continue
		}
		cmd := exec.Command(bash, "-c", "printf %s "+got)
		cmd.Env = []string{"LC_ALL=C"}
		if out, err := cmd.Output(); err != nil || string(out) != in {
			t.Errorf("the shell reads %s as %q (%v), want %q", got, out, err, in)
		}
	}
	if got := QuoteEnvName("A\nB"); got != `A\nB` {
		t.Errorf("QuoteEnvName: %s", got)
	}
}
