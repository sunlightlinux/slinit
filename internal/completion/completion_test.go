package completion

import (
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
