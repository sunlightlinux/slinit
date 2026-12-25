package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// convertDir converts a service directory with these files, all of them
// executable, and gives the description of the service, as slinit reads it,
// and of its log service.
func convertDir(t *testing.T, files map[string]string) (dir string, desc, log *config.ServiceDescription, warns []warning) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "svc")
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg, warns, err := convertService(dir)
	if err != nil {
		t.Fatal(err)
	}
	read := func(c *slinitConfig) *config.ServiceDescription {
		var buf bytes.Buffer
		emitSlinitFile(&buf, c)
		d, err := config.Parse(&buf, "svc", "svc")
		if err != nil {
			t.Fatalf("does not parse: %v", err)
		}
		return d
	}
	if cfg.logChild != nil {
		log = read(cfg.logChild)
	}
	return dir, read(cfg), log, warns
}

// A conf file is shell code. Read as an environment file, void-getty's gave
// every tty what it has in an "if" for the first.
func TestConfIsReadByTheShell(t *testing.T) {
	dir, desc, _, _ := convertDir(t, map[string]string{
		"run":  "#!/bin/sh\n[ -r conf ] && . ./conf\nexec echo $OPTS\n",
		"conf": "if [ -e /none ]; then\n  OPTS=wrong\nelse\n  OPTS=right\nfi\n",
	})
	cmd := exec.Command(desc.Command[0], desc.Command[1:]...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "right\n" {
		t.Errorf("%q: %v %q", desc.Command, err, out)
	}
	// Also where nothing but the conf makes it need a shell.
	_, desc, _, _ = convertDir(t, map[string]string{
		"run": "#!/bin/sh\n[ -r conf ] && . ./conf\nexec sleep 1\n", "conf": "umask 077\n",
	})
	if desc.Command[0] != "/bin/sh" {
		t.Errorf("command %q does not read the conf", desc.Command)
	}
}

// The log service was made and nothing started it: the daemon's output
// went into a pipe nobody read.
func TestLogServiceIsStarted(t *testing.T) {
	_, desc, log, _ := convertDir(t, map[string]string{
		"run": "#!/bin/sh\nexec sleep 1\n", "log/run": "#!/bin/sh\nexec cat\n",
	})
	if !slices.Contains(desc.WaitsFor, "svc-log") {
		t.Errorf("waits-for %v, want svc-log", desc.WaitsFor)
	}
	if log == nil || log.ConsumerOf != "svc" {
		t.Errorf("log service %+v", log)
	}
}

// runsv starts a service again for ever; three failures in ten seconds
// ended the converted one.
func TestRestartsAreNotLimited(t *testing.T) {
	cfg, _, _ := convertService(func() string {
		dir, _, _, _ := convertDir(t, map[string]string{"run": "#!/bin/sh\nexec sleep 1\n"})
		return dir
	}())
	var buf bytes.Buffer
	emitSlinitFile(&buf, cfg)
	if !strings.Contains(buf.String(), "\nrestart-limit-count = 0\n") {
		t.Errorf("no restart-limit-count = 0 in:\n%s", buf.String())
	}
}
