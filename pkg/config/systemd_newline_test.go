package config

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// newlineArgv is what a command made by newlineShellArgv hands its
// program when it runs with env: the shell is run with the program
// replaced by one that prints its arguments, one per NUL.
func newlineArgv(t *testing.T, cmd []string, env ...string) []string {
	t.Helper()
	if len(cmd) != 3 || cmd[0] != "/bin/sh" || cmd[1] != "-c" || !strings.Contains(cmd[2], "; exec ") {
		t.Errorf("%q is not run through the shell that makes the newline", cmd)
		return cmd
	}
	before, words, _ := strings.Cut(cmd[2], "; exec ")
	c := exec.Command("/bin/sh", "-c", before+"; set -- "+words+`; printf '%s\0' "$@"`)
	c.Env = env
	out, err := c.Output()
	if err != nil {
		t.Fatalf("run %q: %v", cmd, err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

// systemd turns \n in an Exec line into a newline. slinit's settings are
// lines of text, and a command with one was dropped: the usual
// sh -c 'printf "...\n"' left a service without its command.
func TestSystemdExecNewline(t *testing.T) {
	unit := `[Service]
ExecStart=/bin/sh -c 'printf "a\nb\n"; echo $HOME $$ "it\'s"' "\n" "x\n\n" "" $SDN "${SDN}\n$x"
ExecStartPre=-/bin/a "1\n2"
ExecReload=/bin/r "${MAINPID}\n"
ExecStop=/bin/s1 "p\nq"
ExecStop=/bin/s2
`
	direct, got := loadSystemdDirect(t, unit)
	env := []string{"SDN=two words", "MAINPID=42"}
	for name, d := range map[string]*ServiceDescription{"converted": parseEmitted(t, unit), "direct": direct} {
		// $SDN alone is split into words, as systemd splits it.
		argvIs(t, name+": command", newlineArgvNested(t, d.Command, env...), []string{"/bin/sh", "-c",
			"printf \"a\nb\n\"; echo $HOME $ \"it's\"", "\n", "x\n\n", "", "two", "words", "two words\n$x"})
		argvIs(t, name+": pre-start-command", newlineArgv(t, d.PreStartCommand),
			[]string{"/bin/sh", "-c", `"$@" || :`, "sh", "/bin/a", "1\n2"})
		argvIs(t, name+": reload-command", newlineArgvNested(t, d.ReloadCommand, env...), []string{"/bin/r", "42\n"})
		argvIs(t, name+": stop-command", newlineArgv(t, d.StopCommand), []string{"/bin/sh", "-c", "set -f; '/bin/s1' 'p\nq' && '/bin/s2'"})
	}
	for _, g := range got {
		if strings.Contains(g, "dropped") {
			t.Errorf("warned: %s", g)
		}
	}

	// A oneshot's steps, and a condition.
	unit = `[Service]
Type=oneshot
ExecCondition=/bin/sh -c 'test "$$0" = "a\nb"' "a\nb"
ExecStartPre=/bin/sh -c 'x="1\n2"; test "$${#x}" = 3'
ExecStart=/bin/sh -c 'printf "a\nb\n"'
`
	direct, _ = loadSystemdDirect(t, unit)
	out, err := exec.Command(direct.Command[0], direct.Command[1:]...).Output()
	if err != nil || string(out) != "a\nb\n" {
		t.Errorf("oneshot %q printed %q, %v", direct.Command, out, err)
	}
	var conds []string
	for _, p := range direct.Predicates {
		if p.Kind == service.PredExecCondition {
			conds = append(conds, p.Param)
		}
	}
	if len(conds) != 1 {
		t.Fatalf("exec-condition = %q, want one", conds)
	}
	if out, err := exec.Command("/bin/sh", "-c", conds[0]).CombinedOutput(); err != nil {
		t.Errorf("exec-condition %q: %v, %s", conds[0], err, out)
	}

	// slinit appends the exit code and the signal to a finish-command;
	// systemd passes ExecStopPost= no argument.
	direct, _ = loadSystemdDirect(t, "[Service]\nExecStart=/bin/d\nExecStopPost=/bin/sh -c 'printf \"%%s|\" \"$$@\"' x \"a\\nb\" c\n")
	fin := append(append([]string(nil), direct.FinishCommand...), "0", "15")
	if out, err := exec.Command(fin[0], fin[1:]...).Output(); err != nil || string(out) != "a\nb|c|" {
		t.Errorf("finish-command %q printed %q, %v", direct.FinishCommand, out, err)
	}

	// With "@" the shell would take the argv[0]: dropped, with a warning.
	direct, got = loadSystemdDirect(t, "[Service]\nExecStart=@/bin/p name \"a\\nb\"\n")
	if len(direct.Command) != 0 || !strings.Contains(strings.Join(got, " "), "command dropped") {
		t.Errorf("@ with a newline: command %q, warnings %q", direct.Command, got)
	}
}

// newlineArgvNested is newlineArgv for a command whose variables a shell
// expands as well (runtimeShellArgv): the inner shell's words.
func newlineArgvNested(t *testing.T, cmd []string, env ...string) []string {
	t.Helper()
	return newlineArgv(t, newlineArgv(t, cmd, env...), env...)
}
