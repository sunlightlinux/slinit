package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// convertRun converts an sv directory called name whose run script is
// run, and returns what slinit's parser reads from the output.
func convertRun(t *testing.T, name, run string, extra map[string]string) (*config.ServiceDescription, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "run"), []byte("#!/bin/sh\n"+run+"\n"), 0o755)
	for f, body := range extra {
		os.WriteFile(filepath.Join(dir, f), []byte(body), 0o755)
	}
	cfg, _, err := convertService(dir)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	emitSlinitFile(&buf, cfg)
	desc, err := config.Parse(bytes.NewReader(buf.Bytes()), "x", "x")
	if err != nil {
		t.Fatalf("output does not parse: %v\n%s", err, buf.String())
	}
	return desc, buf.String()
}

// A comment after the exec line is the shell's, not an argument of the
// daemon; an empty argument is an argument.
func TestExecLineCommentAndEmptyWord(t *testing.T) {
	for _, tc := range []struct {
		run  string
		argv []string
	}{
		{"exec /usr/bin/foo -a # why", []string{"/usr/bin/foo", "-a"}},
		{"exec chpst -u nobody /usr/bin/foo '#x' \"a # b\" # why", []string{"/usr/bin/foo", "#x", "a # b"}},
		{"exec /usr/bin/foo \"\" x", []string{"/usr/bin/foo", "", "x"}},
		{"exec chpst -u nobody /usr/bin/foo '' x", []string{"/usr/bin/foo", "", "x"}},
	} {
		desc, out := convertRun(t, "svc", tc.run, nil)
		if !reflect.DeepEqual(desc.Command, tc.argv) {
			t.Errorf("%q: argv = %q, want %q\n%s", tc.run, desc.Command, tc.argv, out)
		}
	}
}

// The directory of a service can hold a blank or a $; the wrapper the
// converter writes names it in a command and in path settings, where a
// blank splits and a $ is expanded when slinit loads the file.
func TestServiceDirWithBlankAndDollar(t *testing.T) {
	desc, out := convertRun(t, "my svc$HOME", "echo hi\nexec /usr/bin/foo",
		map[string]string{"finish": "#!/bin/sh\n", "check": "#!/bin/sh\n"})
	if len(desc.Command) != 2 || desc.Command[0] != "/bin/sh" || filepath.Base(desc.Command[1]) != "run" ||
		filepath.Base(filepath.Dir(desc.Command[1])) != "my svc$HOME" {
		t.Errorf("command = %q\n%s", desc.Command, out)
	}
	if filepath.Base(desc.WorkingDir) != "my svc$HOME" {
		t.Errorf("working-dir = %q\n%s", desc.WorkingDir, out)
	}
	for name, got := range map[string][]string{"finish-command": desc.FinishCommand, "ready-check-command": desc.ReadyCheckCommand} {
		if len(got) != 2 || filepath.Base(filepath.Dir(got[1])) != "my svc$HOME" {
			t.Errorf("%s = %q\n%s", name, got, out)
		}
	}
}
