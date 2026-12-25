package config

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A script that sets command and has no start of its own, with LSB
// headers besides, runs, and not through the openrc-run its first line
// names.
func TestInitDCommandScriptRuns(t *testing.T) {
	const lsb = "### BEGIN INIT INFO\n# Provides: food\n# Required-Start: $network\n### END INIT INFO\n"
	requireSh(t)
	oldRC, oldConf := openrcRCConf, openrcConfDDir
	t.Cleanup(func() { openrcRCConf, openrcConfDDir = oldRC, oldConf })
	for _, headers := range []string{"", lsb} {
		dir := t.TempDir()
		openrcRCConf, openrcConfDDir = filepath.Join(dir, "none"), filepath.Join(dir, "none")
		writeScript(t, dir, "food", "#!/sbin/openrc-run\n"+headers+"command=/usr/sbin/food\npidfile=/run/$RC_SVCNAME.pid\n")
		writeScript(t, dir, "slinit-start-stop-daemon", "#!/bin/sh\necho \"$@\"\n")
		desc, err := InitDToServiceDescription(filepath.Join(dir, "food"))
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			argv []string
			want string
		}{
			{desc.Command, "--start --exec /usr/sbin/food --pidfile /run/food.pid --"},
			{desc.StopCommand, "--stop --exec /usr/sbin/food --pidfile /run/food.pid"},
		} {
			cmd := exec.Command(c.argv[0], c.argv[1:]...)
			cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "RC_SVCDIR=" + dir}
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), c.want) {
				t.Errorf("%v\n%s\nwant %s", err, out, c.want)
			}
		}
	}
}
