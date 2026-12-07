package completion

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const sampleHelp = `Usage: tool [OPTIONS] COMMAND

Session commands:
  list-sessions            List sessions
  kill-session ID...       Send signal to a session
  set-x11 LAYOUT [MODEL]
                           Set the layout

Options:
  -n, --lines=N            Last N lines
  -h --help                Show this help
  -b, --boot [ID]          Restrict to a boot
  -P NAME                  Like --value
  -l|--list                A synopsis alternative
      --diff[=1|0]         Optional value

Not supported (accepted, rejected):
  -H, --host=HOST          Remote
  remote-verb              Nope

Actions: start, stop

  tool add    <svc> [lvl]  Register
  tool restart             # an example, not a verb
`

func TestParseHelp(t *testing.T) {
	opts, verbs := ParseHelp("tool", sampleHelp)
	var vn []string
	for _, v := range verbs {
		vn = append(vn, v.Name)
	}
	if want := []string{"list-sessions", "kill-session", "set-x11", "start", "stop", "add"}; !slices.Equal(vn, want) {
		t.Errorf("verbs %v, want %v", vn, want)
	}
	if verbs[2].Desc != "Set the layout" || verbs[5].Desc != "Register" {
		t.Errorf("descriptions %+v", verbs)
	}
	var on []string
	for _, o := range opts {
		on = append(on, strings.Join(o.words(), "/"))
	}
	want := []string{"-n/--lines=", "-h/--help", "-b/--boot", "-P", "-l/--list", "--diff="}
	if !slices.Equal(on, want) {
		t.Errorf("options %v, want %v", on, want)
	}
}

func TestFlagsFromSource(t *testing.T) {
	opts, err := FlagsFromSource("testdata")
	if err != nil {
		t.Fatal(err)
	}
	var on []string
	for _, o := range opts {
		on = append(on, strings.Join(o.words(), "/")+":"+o.Desc)
	}
	want := []string{"--name=:the name", "--dry-run:no writes", "-E:short for setenv"}
	if !slices.Equal(on, want) {
		t.Errorf("flags %v, want %v", on, want)
	}
}

func TestGenerateRefusesWhatIsNotThere(t *testing.T) {
	for name, s := range map[string]Spec{
		"empty help": {Name: "tool"},
		"verb":       {Name: "tool", Help: sampleHelp, VerbArgs: map[string]string{"nope": "user"}},
		"option":     {Name: "tool", Help: sampleHelp, OptArgs: map[string]string{"--nope": "file"}},
	} {
		if _, err := Generate(s); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	files, err := Generate(Spec{Name: "tool", Aliases: []string{"t"}, Help: sampleHelp,
		VerbArgs: map[string]string{"kill-session": "session"}, OptArgs: map[string]string{"--lines": "file"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(files["bash"], "complete -F _comp_tool tool t") || !strings.HasPrefix(files["zsh"], "#compdef tool t\n") ||
		!strings.Contains(files["fish"], "for __c in tool t\n") {
		t.Error("the alias is not registered in every shell")
	}
}

// fakeLister writes a tool to dir that lists Hostile: as slinitctl list
// does for "list", as loginctl's two columns otherwise (where a name
// with a space cannot be one column, so is left out).
func fakeLister(t *testing.T, dir string) string {
	names := filepath.Join(dir, "names")
	if err := os.WriteFile(names, []byte(strings.Join(Hostile, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(dir, "fake-tool")
	script := "#!/bin/sh\nwhile IFS= read -r n; do\n  case \"$1\" in\n" +
		"  list) printf '[{+}     ] %s (pid 1)\\n' \"$n\" ;;\n" +
		"  *) case \"$n\" in *' '*) continue ;; esac; printf '%s %s\\n' \"$n\" \"$n\" ;;\n" +
		"  esac\ndone < " + names + "\n"
	if err := os.WriteFile(tool, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return tool
}

// A name the list commands print is offered as it is and never run:
// compgen -W expanded every word of its list, so a service, session or
// user named $(cmd) ran cmd as the user pressing Tab; and a name went
// onto the command line unquoted, to run or split when the line ran.
func TestBashOffersNamesAsTheyAre(t *testing.T) {
	var all, oneCol []string
	for _, n := range Hostile {
		all = append(all, n)
		if !strings.Contains(n, " ") {
			oneCol = append(oneCol, n)
		}
	}
	operandHelp := "Usage: t [OPTIONS] SERVICE\n\nOptions:\n  -q, --quiet              Quiet\n"
	for _, c := range []struct {
		name   string
		spec   Spec
		words  []string
		want   []string
		static bool // verbs or options, inserted as they are
	}{
		{"verb argument", Spec{Name: "tool", Help: sampleHelp, VerbArgs: map[string]string{"kill-session": "session"}}, []string{"kill-session", ""}, oneCol, false},
		{"option argument", Spec{Name: "tool", Help: sampleHelp, OptArgs: map[string]string{"-P": "user"}}, []string{"-P", ""}, oneCol, false},
		{"operand before a verb", Spec{Name: "tool", Help: sampleHelp, Operand: "service"}, []string{""}, all, false},
		{"operand", Spec{Name: "tool", Help: operandHelp, Operand: "service"}, []string{""}, all, false},
		{"prefix is a string", Spec{Name: "tool", Help: operandHelp, Operand: "service"}, []string{"$("}, []string{"$(touch${IFS}PWNED1)", "$(touch PWNED3)"}, false},
		{"a glob is a string", Spec{Name: "tool", Help: operandHelp, Operand: "service"}, []string{"*"}, []string{"*"}, false},
		{"a quoted prefix", Spec{Name: "tool", Help: operandHelp, Operand: "service"}, []string{`a\ `}, []string{"a b"}, false},
		{"verbs", Spec{Name: "tool", Help: sampleHelp}, []string{"kill"}, []string{"kill-session"}, true},
		{"options", Spec{Name: "tool", Help: sampleHelp}, []string{"--li"}, []string{"--lines=", "--list"}, true},
	} {
		dir := t.TempDir()
		tool := fakeLister(t, dir)
		files, err := Generate(c.spec)
		if err != nil {
			t.Fatal(err)
		}
		got := BashComplete(t, files["bash"], "_comp_tool", dir, []string{"SLINITCTL=" + tool}, append([]string{tool}, c.words...)...)
		ents, _ := filepath.Glob(filepath.Join(dir, "PWNED*"))
		if len(ents) > 0 {
			t.Errorf("%s: completing ran a name: %v", c.name, ents)
		}
		if !c.static {
			t.Run(c.name, func(t *testing.T) { CheckNameReply(t, dir, got, c.want) })
			continue
		}
		slices.Sort(got)
		want := slices.Clone(c.want)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: COMPREPLY %q, want %q", c.name, got, want)
		}
	}
}
