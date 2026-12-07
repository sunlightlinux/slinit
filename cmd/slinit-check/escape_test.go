package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain runs main itself when re-executed by runCheck, so the output
// checks exercise the real printing.
func TestMain(m *testing.M) {
	if os.Getenv("SLINIT_CHECK_RUN_MAIN") == "1" {
		os.Args = append([]string{"slinit-check"}, strings.Split(os.Getenv("SLINIT_CHECK_ARGS"), "\n")...)
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// A description's lines are its author's, and slinit-check prints every
// bad one: an escape sequence or a carriage return in it acted on the
// terminal of whoever checked the file, root's checking one of doubtful
// origin. Both streams are escaped as journalctl escapes a message;
// printable text, UTF-8 included, and the tool's own line breaks are
// kept.
func TestCheckEscapesWhatTheFileSays(t *testing.T) {
	dir := t.TempDir()
	body := "type = process\ncommand = /bin/true\n" +
		"\x1b]0;pwned\x07title = 1\n" +
		"foo\rbar = 1\n" +
		"x\u009b31m = y\n" +
		"ăîșț漢字 = 1\n"
	if err := os.WriteFile(filepath.Join(dir, "svc"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "SLINIT_CHECK_RUN_MAIN=1", "SLINIT_CHECK_ARGS=-d\n"+dir+"\nsvc")
	out, _ := cmd.CombinedOutput() // the file has errors: exit 1
	s := string(out)
	for _, bad := range []string{"\x1b", "\x07", "\r", "\u009b"} {
		if strings.Contains(s, bad) {
			t.Errorf("output holds %q:\n%s", bad, s)
		}
	}
	for _, want := range []string{`\x1b]0;pwned\x07title`, `setting 'foo\x0dbar'`, "setting 'ăîșț漢字'", `x\xc2\x9b31m`, "Checking service: svc...\n"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
}
