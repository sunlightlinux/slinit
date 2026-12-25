package main

import "testing"

// The daemon got the pattern itself.
func TestFileNamePatternNeedsTheShell(t *testing.T) {
	for args, shell := range map[string]bool{
		`/etc/foo.d/*.conf`: true, `/dev/tty?`: true, `[ab]`: true, `"a"*`: true,
		`'*.conf'`: false, `"what?"`: false, `\*`: false, `plain`: false,
	} {
		desc, _ := convertScriptOf(t, "#!/bin/sh\nexec /bin/echo "+args+"\n")
		if got := desc.Command[0] == "/bin/sh"; got != shell {
			t.Errorf("%s: command %q, through the shell: %v, want %v", args, desc.Command, got, shell)
		}
	}
}
