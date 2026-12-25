package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// A script with functions of its own was wrapped in /usr/sbin/openrc-run,
// which is elsewhere on Alpine and refuses to run where OpenRC did not
// boot. The converted service runs without OpenRC.
func TestWrappedScriptRunsWithoutOpenRC(t *testing.T) {
	if _, err := os.Stat("/etc/conf.d/slinit-test-food"); err == nil {
		t.Skip("a real conf.d file")
	}
	script := filepath.Join(t.TempDir(), "slinit-test-food")
	os.WriteFile(script, []byte(`#!/sbin/openrc-run
description="Food"
start_pre() { yesno yes && echo "pre $RC_SVCNAME"; }
start() { echo "start $RC_CMD"; }
stop() { echo stop; }
`), 0o755)
	cfg, _, err := convertScript(script, defaultWrapper())
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	emitSlinitFile(&buf, cfg)
	desc, err := config.Parse(&buf, "food", "food")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		argv []string
		want string
	}{
		{desc.Command, "pre slinit-test-food\nstart start\n"},
		{desc.StopCommand, "stop\n"},
	} {
		// The program is this test binary, which TestMain runs as main.
		cmd := exec.Command(c.argv[0], c.argv[1:]...)
		cmd.Env = append(os.Environ(), "SLINIT_CONVERT_RUN_MAIN=1")
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != c.want {
			t.Errorf("%q: %v, %q; want %q", c.argv, err, out, c.want)
		}
	}
}

func TestOpenRCRunArguments(t *testing.T) {
	for _, args := range []string{"", "/etc/init.d/x", "relative start", "/etc/init.d/x depend", "/etc/init.d/x start more"} {
		err := runMain(append([]string{"--openrc-run"}, strings.Fields(args)...)...)
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
			t.Errorf("%q: %v, want exit 1", args, err)
		}
	}
}
