package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// control is a control-command-SIGNAL setting.
type control struct{ signal, command string }

// controlSignals are the letters runsv takes, control/LETTER, for which it
// sends a signal.
var controlSignals = map[string]string{
	"t": "TERM", "h": "HUP", "a": "ALRM", "i": "INT", "q": "QUIT", "k": "KILL",
	"1": "USR1", "2": "USR2", "p": "STOP", "c": "CONT",
}

// controlScripts maps the scripts in control/. runsv runs one before it
// sends the signal, and sends none when the script exits 0; slinit's
// control-command takes the signal's place, so the command written sends
// it when the script fails. The process id is its last argument.
func controlScripts(dir string) (out []control, warns []warning) {
	entries, _ := os.ReadDir(filepath.Join(dir, "control")) // sorted
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(dir, "control", name)
		fi, err := os.Stat(path)
		if err != nil || !fi.Mode().IsRegular() || fi.Mode()&0o111 == 0 {
			continue // runsv runs executable files
		}
		sig, ok := controlSignals[name]
		if !ok {
			warns = append(warns, warning{"WARN", fmt.Sprintf(
				"control/%s not mapped: slinit runs a command in place of a signal only", name)})
			continue
		}
		b, _ := os.ReadFile(path)
		if strings.Contains(string(b), "supervise/") {
			warns = append(warns, warning{"WARN", fmt.Sprintf(
				"control/%s reads supervise/, which runsv keeps and slinit does not — edit the script", name)})
		}
		out = append(out, control{sig, joinCommand([]string{"/bin/sh", "-c",
			`"$0" || kill -` + sig + ` "$1"`, path})})
		warns = append(warns, warning{"NOTE", fmt.Sprintf("control/%s → control-command-%s", name, sig)})
	}
	return out, warns
}
