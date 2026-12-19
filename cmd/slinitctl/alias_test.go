package main

import (
	"strings"
	"testing"
)

// systemctl verbs with an exact slinitctl equivalent are rewritten to it,
// and every target is a known command.
func TestSystemctlAlias(t *testing.T) {
	for in, want := range map[string]string{
		"daemon-reload":         "reload-all",
		"show-environment":      "getallenv-global",
		"hibernate":             "suspend disk",
		"hybrid-sleep":          "suspend hybrid",
		"force-reload":          "try-reload-or-restart sshd",
		"condreload":            "try-reload-or-restart sshd",
		"reload-or-try-restart": "try-reload-or-restart sshd",
		"check":                 "is-active sshd",
		"restart":               "restart sshd",
	} {
		var args []string
		if in == "force-reload" || in == "restart" || in == "condreload" || in == "reload-or-try-restart" || in == "check" {
			args = []string{"sshd"}
		}
		cmd, rest := systemctlAlias(in, args)
		if got := strings.TrimSpace(cmd + " " + strings.Join(rest, " ")); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
		if _, ok := commands[cmd]; !ok {
			t.Errorf("%s maps to %q, not a command", in, cmd)
		}
	}
	for _, c := range []string{"reload-or-restart", "try-reload-or-restart", "set-environment", "unset-environment"} {
		if _, ok := commands[c]; !ok {
			t.Errorf("%s is not a command", c)
		}
	}
	if msg := arityError("set-environment", nil); msg == "" {
		t.Error("set-environment without arguments accepted")
	}
}

// systemctl kill becomes signal: -s/--signal, SIGTERM by default,
// --kill-whom joined with its value.
func TestKillArgs(t *testing.T) {
	for in, want := range map[string]string{
		"sshd":                        "TERM sshd",
		"-s HUP sshd":                 "HUP sshd",
		"--signal=USR1 sshd":          "USR1 sshd",
		"-sKILL --kill-whom=all sshd": "KILL --kill-whom=all sshd",
		"--kill-whom=main sshd":       "TERM --kill-whom=main sshd",
		"--kill-whom all sshd":        "TERM --kill-whom=all sshd",
		"--kill-who all -s HUP sshd":  "HUP --kill-who=all sshd",
		"--kill-whom main sshd":       "TERM --kill-whom=main sshd",
		"--kill-whom control sshd":    "TERM --kill-whom=control sshd",
	} {
		if got := strings.Join(killArgs(strings.Fields(in)), " "); got != want {
			t.Errorf("kill %s -> %q, want %q", in, got, want)
		}
	}
}

// show -p/--value/-P, as systemctl show.
func TestShowFilter(t *testing.T) {
	body := "Id=sshd\nState=STARTED\nMainPID=42\n"
	for args, want := range map[string]string{
		"sshd":                          body,
		"-p State sshd":                 "State=STARTED\n",
		"--property=State,MainPID sshd": "State=STARTED\nMainPID=42\n",
		"-P MainPID sshd":               "42\n",
		"-pState --value sshd":          "STARTED\n",
	} {
		f, rest := parseShowArgs(strings.Fields(args))
		if len(rest) != 1 || rest[0] != "sshd" {
			t.Errorf("%s: rest %v", args, rest)
		}
		if got := f.apply(body); got != want {
			t.Errorf("%s: %q, want %q", args, got, want)
		}
	}
}
