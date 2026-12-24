package main

import (
	"bytes"
	"os"
	"os/exec"
	"testing"
)

// Set in the test binary's environment, it makes the binary run its
// arguments as slinit-inhibit runs its command.
const runCommandEnv = "SLINIT_INHIBIT_TEST_RUN"

func TestMain(m *testing.M) {
	if os.Getenv(runCommandEnv) != "" {
		os.Exit(runCommand(os.Args[1:], os.Stderr, nil, 0))
	}
	os.Exit(m.Run())
}

// A signal ignored when slinit-inhibit starts, as nohup leaves SIGHUP and
// a script's "cmd &" leaves SIGINT, has to be ignored in the command too.
// Asking to be told of it gave the command the default action, and it died
// of the signal.
func TestIgnoredSignalsStayIgnored(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	cmd := exec.Command("/bin/sh", "-c", `trap '' HUP INT; exec "$0" "$@"`, self,
		"/bin/sh", "-c", "kill -HUP $$; kill -INT $$; echo survived")
	cmd.Env = append(os.Environ(), runCommandEnv+"=1")
	cmd.Stdout, cmd.Stderr = &out, &errw
	if err := cmd.Run(); err != nil || out.String() != "survived\n" {
		t.Errorf("error %v, stdout %q, stderr %q", err, out.String(), errw.String())
	}
}
