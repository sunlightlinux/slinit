package config

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// loadSystemdDirect loads unit the way PID 1 does when no native
// description exists: through the DirLoader's systemd fallback. It
// returns the description and every conversion warning, "LEVEL: msg".
func loadSystemdDirect(t *testing.T, unit string) (*ServiceDescription, []string) {
	t.Helper()
	root := t.TempDir()
	units := filepath.Join(root, "systemd")
	writeUnit(t, units, "probe.service", unit)
	var got []string
	OnSystemdUnitWarning = func(svc, path, level, msg string) {
		got = append(got, level+": "+msg)
	}
	t.Cleanup(func() { OnSystemdUnitWarning = nil })
	dl := NewDirLoader(service.NewServiceSet(&testConsumerLogger{}), []string{filepath.Join(root, "slinit.d")})
	dl.SetSystemdDirs([]string{units})
	desc, _, err := dl.findAndParse("probe")
	if err != nil {
		t.Fatal(err)
	}
	return desc, got
}

// argvIs compares an argv exactly, empty words and all.
func argvIs(t *testing.T, what string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s = %q, want %q", what, got, want)
		return
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("%s = %q, want %q", what, got, want)
			return
		}
	}
}

// systemd skips a comment line inside a backslash continuation
// (conf-parser.c checks for a comment before it looks at the open
// continuation). Joining it in ran the service with "#", "--debug" and
// "--insecure" for arguments: the line an administrator had commented
// out, switched back on.
func TestSystemdContinuationSkipsComments(t *testing.T) {
	unit := "[Service]\n" +
		"ExecStart=/usr/bin/foo \\\n" +
		"#  --debug --insecure \\\n" +
		"   ; --also-commented \\\n" +
		"  --bar\n" +
		// A comment ending in a backslash does not continue into the
		// next line, which is a key of its own.
		"# old: ExecStop=/bin/false \\\n" +
		"ExecStop=/usr/bin/foo-stop\n" +
		// An even run of backslashes is an escaped backslash, not a
		// continuation; the next line stands alone.
		"ExecStartPre=/usr/bin/pre a\\\\\n" +
		"ExecStartPost=/usr/bin/post\n"
	want := []string{"/usr/bin/foo", "--bar"}
	for name, desc := range map[string]*ServiceDescription{
		"converted": parseEmitted(t, unit),
		"direct":    func() *ServiceDescription { d, _ := loadSystemdDirect(t, unit); return d }(),
	} {
		argvIs(t, name+": command", desc.Command, want)
		argvIs(t, name+": stop-command", desc.StopCommand, []string{"/usr/bin/foo-stop"})
		argvIs(t, name+": pre-start-command", desc.PreStartCommand, []string{"/usr/bin/pre", `a\`})
		argvIs(t, name+": post-start-command", desc.PostStartCommand, []string{"/usr/bin/post"})
	}
}

func TestJoinSystemdLines(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"A=1 \\\n  2\n", []string{"A=1    2"}},
		{"A=1 \\\n# c\n2\n", []string{"A=1  2"}},
		{"A=1 \\\n\nB=2\n", []string{"A=1  ", "B=2"}},
		// A blank after the backslash: no continuation, as in systemd.
		{"A=1 \\ \nB=2\n", []string{"A=1 \\ ", "B=2"}},
		{"A=1\\\\\nB=2\n", []string{"A=1\\\\", "B=2"}},
		{"A=1\\\\\\\nB\n", []string{"A=1\\\\ B"}},
		// Still open at the end of the file.
		{"A=1 \\\n", []string{"A=1  "}},
	}
	for _, c := range cases {
		got := joinSystemdLines(c.in)
		if strings.Join(got, "|") != strings.Join(c.want, "|") || len(got) != len(c.want) {
			t.Errorf("joinSystemdLines(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TimeoutStartSec= was a note only, hidden without --verbose, so every
// converted unit got slinit's 60 s start-timeout: a oneshot, which
// systemd gives no start timeout at all, and a unit asking for
// infinity, were interrupted after a minute. TimeoutSec= sets both
// directions, as in systemd.
func TestSystemdStartTimeout(t *testing.T) {
	cases := []struct {
		name, unit  string
		start, stop time.Duration
	}{
		{"oneshot-default", "[Service]\nType=oneshot\nExecStart=/usr/bin/fsck-all\n", 0, service.DefaultStopTimeout},
		{"oneshot-set", "[Service]\nType=oneshot\nTimeoutStartSec=10\nExecStart=/usr/bin/x\n", 10 * time.Second, service.DefaultStopTimeout},
		// Type= after the timeout: the default depends on the type read
		// at the end, not where the line is.
		{"oneshot-timeoutsec", "[Service]\nTimeoutSec=30\nType=oneshot\nExecStart=/usr/bin/x\n", 30 * time.Second, 30 * time.Second},
		{"simple-infinity", "[Service]\nExecStart=/usr/bin/x\nTimeoutStartSec=infinity\n", 0, service.DefaultStopTimeout},
		// systemd reads 0 as infinity (parse_sec_fix_0); so does slinit.
		{"simple-zero", "[Service]\nExecStart=/usr/bin/x\nTimeoutStartSec=0\n", 0, service.DefaultStopTimeout},
		{"simple-span", "[Service]\nExecStart=/usr/bin/x\nTimeoutStartSec=5min 30s\n", 330 * time.Second, service.DefaultStopTimeout},
		{"simple-default", "[Service]\nExecStart=/usr/bin/x\n", service.DefaultStartTimeout, service.DefaultStopTimeout},
		// Later lines win, whichever key they are.
		{"timeoutsec-then-stop", "[Service]\nExecStart=/usr/bin/x\nTimeoutSec=20\nTimeoutStopSec=7\n", 20 * time.Second, 7 * time.Second},
		{"start-then-timeoutsec", "[Service]\nExecStart=/usr/bin/x\nTimeoutStartSec=3\nTimeoutSec=infinity\n", 0, 0},
		// A value that is no time span, or none, systemd logs and
		// ignores: the setting before it, or the default, stays, and a
		// oneshot keeps no start timeout. It used to fail the unit.
		{"start-garbage", "[Service]\nExecStart=/usr/bin/x\nTimeoutStartSec=garbage\n", service.DefaultStartTimeout, service.DefaultStopTimeout},
		{"start-negative", "[Service]\nExecStart=/usr/bin/x\nTimeoutStartSec=4\nTimeoutStartSec=-1\n", 4 * time.Second, service.DefaultStopTimeout},
		{"oneshot-start-empty", "[Service]\nType=oneshot\nExecStart=/usr/bin/x\nTimeoutStartSec=\n", 0, service.DefaultStopTimeout},
		{"oneshot-timeoutsec-bogus", "[Service]\nType=oneshot\nExecStart=/usr/bin/x\nTimeoutSec=bogus\n", 0, service.DefaultStopTimeout},
		{"timeoutsec-empty", "[Service]\nExecStart=/usr/bin/x\nTimeoutSec=\n", service.DefaultStartTimeout, service.DefaultStopTimeout},
		{"stop-bogus", "[Service]\nExecStart=/usr/bin/x\nTimeoutStopSec=9\nTimeoutStopSec=bogus\n", service.DefaultStartTimeout, 9 * time.Second},
		{"stop-unit-garbage", "[Service]\nExecStart=/usr/bin/x\nTimeoutStopSec=5x\n", service.DefaultStartTimeout, service.DefaultStopTimeout},
	}
	ignoredValue := map[string]bool{"start-garbage": true, "start-negative": true, "oneshot-start-empty": true,
		"oneshot-timeoutsec-bogus": true, "timeoutsec-empty": true, "stop-bogus": true, "stop-unit-garbage": true}
	for _, c := range cases {
		direct, got := loadSystemdDirect(t, c.unit)
		for name, d := range map[string]*ServiceDescription{"converted": parseEmitted(t, c.unit), "direct": direct} {
			if d.StartTimeout != c.start || d.StopTimeout != c.stop {
				t.Errorf("%s %s: start-timeout = %v, stop-timeout = %v; want %v, %v",
					c.name, name, d.StartTimeout, d.StopTimeout, c.start, c.stop)
			}
		}
		ignored := false
		for _, g := range got {
			ignored = ignored || strings.HasPrefix(g, "WARN") && strings.Contains(g, "is no time span — ignored")
		}
		if want := ignoredValue[c.name]; ignored != want {
			t.Errorf("%s: WARN that the value is ignored = %v, want %v: %v", c.name, ignored, want, got)
		}
	}
}

// An Exec*= value used to be copied as written and split by slinit's
// command parser: "" vanished, \t became t, \x41 became x41, and a lone
// ";" (systemd's separator between commands) became an argument. It is
// split as systemd's config_parse_exec splits it now, and written back
// so that slinit's parser yields the same argv.
func TestSystemdExecWordsAsSystemd(t *testing.T) {
	unit := `[Service]
ExecStart=/usr/bin/foo "" "a\tb" 'x y' \x41 "q\"uote" back\\slash \; end\s1 %n "\x25n"
ExecStartPre=/usr/bin/a 1 ; /usr/bin/b 2
ExecStartPost=/usr/bin/post "a\nb"
ExecStop=/usr/bin/stop it ; /usr/bin/stop2 ""
`
	direct, got := loadSystemdDirect(t, unit)
	for name, d := range map[string]*ServiceDescription{"converted": parseEmitted(t, unit), "direct": direct} {
		argvIs(t, name+": command", d.Command, []string{"/usr/bin/foo", "", "a\tb", "x y", "A", `q"uote`, `back\slash`,
			";", "end 1", "probe.service", "probe.service"})
		// Two commands on one line run in turn, from one shell.
		argvIs(t, name+": pre-start-command", d.PreStartCommand, []string{"/bin/sh", "-c", "set -f; '/usr/bin/a' '1' && '/usr/bin/b' '2'"})
		// A newline cannot be written in a slinit value: dropped, warned.
		argvIs(t, name+": post-start-command", d.PostStartCommand, nil)
		// Two stop commands run in turn, from one shell, as systemd runs them.
		argvIs(t, name+": stop-command", d.StopCommand, []string{"/bin/sh", "-c", "set -f; '/usr/bin/stop' 'it' && '/usr/bin/stop2' ''"})
	}
	for _, want := range []string{"newline"} {
		found := false
		for _, g := range got {
			found = found || (strings.HasPrefix(g, "WARN") && strings.Contains(g, want))
		}
		if !found {
			t.Errorf("no WARN mentioning %q: %v", want, got)
		}
	}
}

func TestExtractSystemdWord(t *testing.T) {
	cases := []struct {
		in    string
		words []string
		err   bool
	}{
		{`a "b c" d`, []string{"a", "b c", "d"}, false},
		{`a"b c"d`, []string{"ab cd"}, false},
		{`'a\'b'`, []string{"a'b"}, false},
		{`"" ''`, []string{"", ""}, false},
		{`é\U0001F600\101`, []string{"é😀A"}, false},
		{`\x00`, []string{`\x00`}, false}, // NUL refused, kept as written
		{`\q`, []string{`\q`}, false},     // unknown escape, kept
		{`tail\`, []string{`tail\`}, false},
		{`"open`, nil, true},
		{`"open\`, nil, true},
	}
	for _, c := range cases {
		var words []string
		p := c.in
		var err error
		for {
			var w string
			var found bool
			w, p, found, _, err = extractSystemdWordAndWarn("ExecStart", p)
			if err != nil || !found {
				break
			}
			words = append(words, w)
		}
		if (err != nil) != c.err || (!c.err && strings.Join(words, "|") != strings.Join(c.words, "|")) || len(words) != len(c.words) {
			t.Errorf("%q: words %q err %v, want %q err %v", c.in, words, err, c.words, c.err)
		}
	}
}

// A line systemd refuses with ENOEXEC fails the unit; with "-" it is
// ignored instead. An unreadable first word ignores the line.
func TestParseExecLineRefusals(t *testing.T) {
	cfg := &SystemdConfig{svcName: "t"}
	if _, _, err := parseExecLine(cfg, "ExecStart", `/bin/x "open`); err == nil {
		t.Error("unbalanced quote after the path: want the unit refused")
	}
	if cmds, _, err := parseExecLine(cfg, "ExecStart", `-/bin/x "open`); err != nil || len(cmds) != 0 {
		t.Errorf("with -: want the line ignored, got %v, %v", cmds, err)
	}
	if cmds, w, err := parseExecLine(cfg, "ExecStart", `"/bin/x`); err != nil || len(cmds) != 0 || len(w) == 0 {
		t.Errorf("bad first word: want the line ignored with a warning, got %v, %v, %v", cmds, w, err)
	}
	if _, _, err := parseExecLine(cfg, "ExecStart", `@/bin/x`); err == nil {
		t.Error("@ with no argv[0]: want the unit refused")
	}
	// A leading ";" is skipped; ";;" is a word, not a separator.
	cmds, _, err := parseExecLine(cfg, "ExecStartPre", `; /bin/a ;; /bin/b`)
	if err != nil || len(cmds) != 1 || strings.Join(cmds[0].cmd.argv, "|") != "/bin/a|;;|/bin/b" {
		t.Errorf("separators: %+v, %v", cmds, err)
	}
	cmds, _, err = parseExecLine(cfg, "ExecStartPre", `/bin/a ; /bin/b x;`)
	if err != nil || len(cmds) != 2 || strings.Join(cmds[0].cmd.argv, "|") != "/bin/a" ||
		strings.Join(cmds[1].cmd.argv, "|") != "/bin/b|x;" {
		t.Errorf("two commands: %+v, %v", cmds, err)
	}
}

// The Exec prefixes used to be stripped with a note that only --verbose
// shows. "-" on ExecStartPre= is the common one, and stripped it made a
// pre-start that may fail (ExecStartPre=-/bin/mkdir ...) fail the whole
// start. ":" let slinit expand what the unit asked to keep literal, and
// "|" was left in the path, which then did not exist.
func TestSystemdExecPrefixes(t *testing.T) {
	// The start hooks are a process service's: on a oneshot they run
	// from the command (TestSystemdStartHooksOfOneshotAndForking).
	unit := `[Service]
User=nobody
ExecStartPre=-/nonexistent/prog "a b"
ExecStart=/bin/true
ExecStartPost=+/bin/true
ExecStop=:/bin/echo $HOME ${X} $$
`
	oneshot := "[Service]\nType=oneshot\nExecStart=-/bin/sh -c \"exit 3\"\n"
	direct, got := loadSystemdDirect(t, unit)
	directOneshot, _ := loadSystemdDirect(t, oneshot)
	for name, d := range map[string]*ServiceDescription{"converted": parseEmitted(t, unit), "direct": direct} {
		command := parseEmitted(t, oneshot).Command
		if name == "direct" {
			command = directOneshot.Command
		}
		for what, argv := range map[string][]string{"pre-start-command": d.PreStartCommand, "command": command} {
			if len(argv) == 0 {
				t.Errorf("%s: %s missing", name, what)
				continue
			}
			if err := exec.Command(argv[0], argv[1:]...).Run(); err != nil {
				t.Errorf("%s: %s %q failed (%v); \"-\" asks for its failure to be ignored", name, what, argv, err)
			}
		}
		argvIs(t, name+": pre-start-command", d.PreStartCommand,
			[]string{"/bin/sh", "-c", `"$@" || :`, "sh", "/nonexistent/prog", "a b"})
		// ":": no variable is expanded, $$ stays $$.
		argvIs(t, name+": stop-command", d.StopCommand, []string{"/bin/echo", "$HOME", "${X}", "$$"})
		// slinit runs the start hooks as run-as, as systemd runs them
		// as User=; the "+" of ExecStartPost= becomes slinit's "+".
		argvIs(t, name+": post-start-command", d.PostStartCommand, []string{"/bin/true"})
		if p := d.Privileged; p.PreStart || !p.PostStart || p.Stop {
			t.Errorf("%s: privileged = %+v; want post-start only", name, p)
		}
	}
	for _, g := range got {
		// The WARN that slinit ran the hooks as root, not User=, is
		// gone with the reason for it.
		if strings.Contains(g, "runs as nobody under systemd") {
			t.Errorf("stale WARN: %s", g)
		}
	}

	// "|": the rest runs as one /bin/sh -c script; "@|" a login shell.
	d, _ := loadSystemdDirect(t, "[Service]\nExecStart=@|echo \"a b\" $$HOME\n")
	argvIs(t, "|: command", d.Command, []string{"/bin/sh", "-c", "echo a b $HOME"})
	// exec-invoke.c: "-" and the shell's path, not "-sh".
	if d.Argv0 != "-/bin/sh" {
		t.Errorf("@|: command-argv0 = %q, want -/bin/sh", d.Argv0)
	}

	// What slinit cannot carry is a WARN, which prints without --verbose.
	for _, c := range []struct{ unit, want string }{
		{"[Service]\nExecStart=+/usr/bin/daemon\nUser=x\n", `"+" (full privileges, no sandbox) not carried`},
		{"[Service]\nExecStart=!/usr/bin/daemon\nUser=x\n", `"!" (sandbox, but no User=/Group=) not carried`},
	} {
		d, got := loadSystemdDirect(t, c.unit)
		found := false
		for _, g := range got {
			found = found || (strings.HasPrefix(g, "WARN") && strings.Contains(g, c.want))
		}
		if !found {
			t.Errorf("%q: no WARN %q: %v", c.unit, c.want, got)
		}
		if d.Command[0] != "/usr/bin/daemon" {
			t.Errorf("%q: command = %q", c.unit, d.Command)
		}
	}
}

// systemd's "+" on ExecStartPre=, ExecStartPost= and ExecStop= becomes
// slinit's "+": the command runs as root while the rest of the service
// runs as User=. "!" on a start hook, which systemd runs as root, gets
// it too; "!" on ExecStop= stays a WARN (slinit would drop the sandbox).
func TestSystemdExecPrivilegedPrefix(t *testing.T) {
	unit := `[Service]
User=nobody
ExecStartPre=+/bin/mkdir -p /run/foo
ExecStartPost=/bin/true post
ExecStart=/usr/bin/daemon
ExecStop=+/bin/stopper now
`
	direct, got := loadSystemdDirect(t, unit)
	for name, d := range map[string]*ServiceDescription{"converted": parseEmitted(t, unit), "direct": direct} {
		argvIs(t, name+": pre-start-command", d.PreStartCommand, []string{"/bin/mkdir", "-p", "/run/foo"})
		argvIs(t, name+": stop-command", d.StopCommand, []string{"/bin/stopper", "now"})
		if p := d.Privileged; !p.PreStart || p.PostStart || !p.Stop {
			t.Errorf("%s: privileged = %+v; want pre-start and stop", name, p)
		}
	}
	for _, g := range got {
		if strings.HasPrefix(g, "WARN") {
			t.Errorf("unexpected WARN: %s", g)
		}
	}
	path := filepath.Join(t.TempDir(), "u.service")
	if err := os.WriteFile(path, []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := ConvertSystemdUnit(path)
	if err != nil {
		t.Fatal(err)
	}
	var conv bytes.Buffer
	EmitSlinitFile(&conv, cfg)
	for _, want := range []string{"pre-start-command = +/bin/mkdir -p /run/foo\n", "stop-command = +/bin/stopper now\n", "post-start-command = /bin/true post\n"} {
		if !strings.Contains(conv.String(), want) {
			t.Errorf("converted output lacks %q:\n%s", want, conv.String())
		}
	}

	d, _ := loadSystemdDirect(t, "[Service]\nUser=x\nExecStart=/usr/bin/daemon\nExecStartPre=!/usr/bin/pre\n")
	if !d.Privileged.PreStart {
		t.Errorf("ExecStartPre=! is not run as root: %+v", d.Privileged)
	}
	d, got = loadSystemdDirect(t, "[Service]\nUser=x\nExecStart=/usr/bin/daemon\nExecStop=!/usr/bin/stop\n")
	warned := false
	for _, g := range got {
		warned = warned || strings.HasPrefix(g, "WARN") && strings.Contains(g, `"!" (sandbox, but no User=/Group=) not carried`)
	}
	if d.Privileged.Stop || !warned {
		t.Errorf("ExecStop=!: privileged %v, warned %v: %v", d.Privileged.Stop, warned, got)
	}

	// A path that starts with "+" after systemd's own "!" cannot be
	// written for slinit without becoming its "+".
	d, got = loadSystemdDirect(t, "[Service]\nUser=x\nExecStart=/usr/bin/daemon\nExecStop=!+odd\n")
	warned = false
	for _, g := range got {
		warned = warned || strings.HasPrefix(g, "WARN") && strings.Contains(g, "command dropped")
	}
	if len(d.StopCommand) != 0 || !warned {
		t.Errorf("ExecStop=!+odd: stop-command %q, warned %v", d.StopCommand, warned)
	}
}

// slinit runs pre-start-command and post-start-command for type =
// process only; a Type=oneshot or Type=forking unit's ExecStartPre= and
// ExecStartPost= were written into those settings and never ran. They
// run from the command now, in systemd's order.
func TestSystemdStartHooksOfOneshotAndForking(t *testing.T) {
	run := func(t *testing.T, d *ServiceDescription) (string, error) {
		t.Helper()
		if len(d.PreStartCommand) > 0 || len(d.PostStartCommand) > 0 {
			t.Errorf("start hooks slinit would ignore: pre %q post %q", d.PreStartCommand, d.PostStartCommand)
		}
		if len(d.Command) == 0 {
			t.Fatal("no command")
		}
		out, err := exec.Command(d.Command[0], d.Command[1:]...).CombinedOutput()
		return string(out), err
	}
	for _, typ := range []string{"oneshot", "forking"} {
		unit := "[Service]\nType=" + typ + "\nExecStartPre=/bin/echo pre1\nExecStartPre=-/bin/false\n" +
			"ExecStart=/bin/echo main\nExecStartPost=/bin/echo post 'a b'\n"
		direct, _ := loadSystemdDirect(t, unit)
		for name, d := range map[string]*ServiceDescription{"converted": parseEmitted(t, unit), "direct": direct} {
			out, err := run(t, d)
			if err != nil || out != "pre1\nmain\npost a b\n" {
				t.Errorf("%s %s: ran %q, %v; want pre1, main, post a b", typ, name, out, err)
			}
		}
		// A failing step without "-" fails the start and ends the run.
		d := parseEmitted(t, "[Service]\nType="+typ+"\nExecStartPre=/bin/false\nExecStart=/bin/echo main\nExecStartPost=/bin/echo post\n")
		if out, err := run(t, d); err == nil || out != "" {
			t.Errorf("%s: failing ExecStartPre=: ran %q, %v; want a failure before the command", typ, out, err)
		}
		d = parseEmitted(t, "[Service]\nType="+typ+"\nExecStart=/bin/echo main\nExecStartPost=/bin/false\n")
		if out, err := run(t, d); err == nil || out != "main\n" {
			t.Errorf("%s: failing ExecStartPost=: ran %q, %v; want the command, then a failure", typ, out, err)
		}
	}
	// Every ExecStart= of a oneshot runs between the hooks.
	d := parseEmitted(t, "[Service]\nType=oneshot\nExecStartPre=/bin/echo pre\nExecStart=/bin/echo one\nExecStart=-/bin/false\nExecStart=/bin/echo two\n")
	if out, err := run(t, d); err != nil || out != "pre\none\ntwo\n" {
		t.Errorf("oneshot with three ExecStart=: ran %q, %v", out, err)
	}
	// A process service keeps its hooks.
	d = parseEmitted(t, "[Service]\nExecStartPre=/bin/echo pre\nExecStart=/bin/echo main\nExecStartPost=/bin/echo post\n")
	if len(d.PreStartCommand) == 0 || len(d.PostStartCommand) == 0 || strings.Join(d.Command, " ") != "/bin/echo main" {
		t.Errorf("Type=simple: pre %q command %q post %q", d.PreStartCommand, d.Command, d.PostStartCommand)
	}
	// What one shell cannot run as the unit asks is dropped with a
	// warning, not written where slinit ignores it.
	for _, unit := range []string{
		"[Service]\nType=oneshot\nUser=nobody\nExecStartPre=+/bin/echo pre\nExecStart=/bin/echo main\n",
		"[Service]\nType=forking\nExecStart=/bin/echo main\nExecStartPost=/bin/echo $MAINPID\n",
	} {
		d, warns := convertWarns(t, unit)
		if len(d.PreStartCommand) > 0 || len(d.PostStartCommand) > 0 || strings.Join(d.Command, " ") != "/bin/echo main" {
			t.Errorf("%q: pre %q command %q post %q", unit, d.PreStartCommand, d.Command, d.PostStartCommand)
		}
		if !slices.ContainsFunc(warns, func(w SystemdWarning) bool {
			return w.Level == "WARN" && strings.Contains(w.Msg, "ExecStartPre=/ExecStartPost= dropped")
		}) {
			t.Errorf("%q: no warning that the hook is dropped: %v", unit, warns)
		}
	}
}
