package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestMain runs main itself when re-executed by runConverter, so the
// stderr checks exercise the real flag handling and printing.
func TestMain(m *testing.M) {
	if os.Getenv("SLINIT_CONVERT_RUN_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// runConverter runs the converter's main with args and returns stderr.
func runConverter(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "SLINIT_CONVERT_RUN_MAIN=1")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("converter %v: %v\n%s", args, err, stderr.String())
	}
	return stderr.String()
}

// checkWarnsByDefault: a warning is printed without --verbose, a note
// only with it. Both used to be --verbose only, so a plain conversion
// that lost something said nothing at all.
func checkWarnsByDefault(t *testing.T, args ...string) {
	t.Helper()
	quiet := runConverter(t, args...)
	if !strings.Contains(quiet, "[WARN]") {
		t.Errorf("no [WARN] without --verbose:\n%s", quiet)
	}
	if strings.Contains(quiet, "[NOTE]") {
		t.Errorf("[NOTE] printed without --verbose:\n%s", quiet)
	}
	loud := runConverter(t, append([]string{"--verbose"}, args...)...)
	if !strings.Contains(loud, "[WARN]") || !strings.Contains(loud, "[NOTE]") {
		t.Errorf("--verbose must print both levels:\n%s", loud)
	}
}

func TestWarningsPrintByDefault(t *testing.T) {
	dir := t.TempDir()
	unit := dir + "/w.service"
	// NFTSet= is a WARN (no equivalent), ExecReload= a NOTE.
	os.WriteFile(unit, []byte("[Service]\nExecStart=/usr/bin/w\nNFTSet=cgroup:inet:filter:w\nExecReload=/bin/kill -HUP $MAINPID\n"), 0o644)
	checkWarnsByDefault(t, "--output-dir", dir+"/out", unit)
}

// Units that pull the same target in have one note about it in a run.
func TestTargetNoteOnce(t *testing.T) {
	dir := t.TempDir()
	const svc = "[Service]\nExecStart=/bin/true\n"
	for name, text := range map[string]string{
		"online.target": "[Unit]\nWants=wait.service\n", "wait.service": svc,
		"a.service": "[Unit]\nWants=online.target\n" + svc, "b.service": "[Unit]\nWants=online.target\n" + svc,
	} {
		if err := os.WriteFile(dir+"/"+name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := runConverter(t, "--verbose", "--output-dir", dir+"/out", dir+"/a.service", dir+"/b.service")
	if n := strings.Count(out, "online.target also starts wait,"); n != 1 {
		t.Errorf("%d notes, want 1:\n%s", n, out)
	}
}
