package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// locks is a list in the order logind might send it, not sorted.
var locks = []inhibitor{
	{What: "sleep", Who: "player", Why: "Playing a movie", Mode: "delay", UID: 1000, PID: 4294967290},
	{What: "shutdown:sleep", Who: "backup", Why: "Copying /home", Mode: "block", UID: 0, PID: 4294967291},
	{What: "idle", Who: "player", Why: "Playing a movie", Mode: "block", UID: 1000, PID: 4294967292},
	{What: "handle-lid-switch", Who: "GNOME Shell", Why: "External monitor", Mode: "block", UID: 1000, PID: 4294967293},
	{What: "sleep", Who: "NetworkManager", Why: "NetworkManager needs to turn off networks", Mode: "delay", UID: 0, PID: 4294967294},
	{What: "idle:sleep:shutdown", Who: "player", Why: "Encoding", Mode: "block-weak", UID: 1000, PID: 4294967295},
}

// whos lists the rows --list --json=short prints, by who and what.
func whos(t *testing.T, args ...string) []string {
	t.Helper()
	var out bytes.Buffer
	if code := run(append([]string{"--list", "--json=short"}, args...), &out, io.Discard, connectTo(&fakeBus{inhibits: locks})); code != 0 {
		t.Fatalf("%q: exit %d", args, code)
	}
	if out.Len() == 0 {
		return nil
	}
	var rows []struct{ Who, What string }
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatalf("%q: %v\n%s", args, err, out.String())
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.Who+"/"+r.What)
	}
	return got
}

// systemd-inhibit sorts the list by uid, then who, what and why
// (table_set_sort(table, 1, 0, 5, 6)), bytewise.
func TestListSorted(t *testing.T) {
	want := []string{
		"NetworkManager/sleep", "backup/shutdown:sleep", // uid 0; 'N' < 'b'
		"GNOME Shell/handle-lid-switch", "player/idle", "player/idle:sleep:shutdown", "player/sleep",
	}
	if got := whos(t); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("order\n%v\nwant\n%v", got, want)
	}
	// And the table, in the same order.
	var out bytes.Buffer
	run([]string{"--list", "--no-legend"}, &out, io.Discard, connectTo(&fakeBus{inhibits: locks}))
	var firsts []string
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		firsts = append(firsts, strings.Fields(l)[0])
	}
	if got := strings.Join(firsts, ","); got != "NetworkManager,backup,GNOME,player,player,player" {
		t.Errorf("table order %s", got)
	}
}

// The filters, as systemd-inhibit applies them to --list: --what keeps a
// lock whose what has every listed word; --who and --mode are exact;
// --why is a case-insensitive shell pattern.
func TestListFilters(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--what=sleep"}, "NetworkManager/sleep,backup/shutdown:sleep,player/idle:sleep:shutdown,player/sleep"},
		{[]string{"--what=shutdown:sleep"}, "backup/shutdown:sleep,player/idle:sleep:shutdown"},
		{[]string{"--what=sleep:shutdown"}, "backup/shutdown:sleep,player/idle:sleep:shutdown"},
		{[]string{"--what=shut"}, ""}, // a word, not a substring
		{[]string{"--what=handle-lid-switch"}, "GNOME Shell/handle-lid-switch"},
		{[]string{"--what=sleep::"}, "NetworkManager/sleep,backup/shutdown:sleep,player/idle:sleep:shutdown,player/sleep"},
		{[]string{"--who=player"}, "player/idle,player/idle:sleep:shutdown,player/sleep"},
		{[]string{"--who=Player"}, ""}, // exact
		{[]string{"--who=play"}, ""},
		{[]string{"--mode=delay"}, "NetworkManager/sleep,player/sleep"},
		{[]string{"--mode=block"}, "backup/shutdown:sleep,GNOME Shell/handle-lid-switch,player/idle"},
		{[]string{"--why=playing*"}, "player/idle,player/sleep"},
		{[]string{"--why=*NETWORK*"}, "NetworkManager/sleep"},
		{[]string{"--why=copying /home"}, "backup/shutdown:sleep"}, // '*' and '/' are plain here
		{[]string{"--why=*/home"}, "backup/shutdown:sleep"},        // no FNM_PATHNAME
		{[]string{"--why=Encodin?"}, "player/idle:sleep:shutdown"},
		{[]string{"--why=[EP]*"}, "GNOME Shell/handle-lid-switch,player/idle:sleep:shutdown,player/idle,player/sleep"},
		{[]string{"--why=[!EP]*"}, "NetworkManager/sleep,backup/shutdown:sleep"},
		{[]string{"--why=Playing"}, ""}, // a pattern matches all of it
		{[]string{"--who=player", "--mode=block", "--what=idle"}, "player/idle"},
	} {
		// The order is TestListSorted's business.
		got := strings.Join(whos(t, c.args...), ",")
		if !sameSet(got, c.want) {
			t.Errorf("%q: %q, want %q", c.args, got, c.want)
		}
	}
}

func sameSet(a, b string) bool {
	as, bs := strings.Split(a, ","), strings.Split(b, ",")
	if len(as) != len(bs) {
		return false
	}
	seen := map[string]int{}
	for _, x := range as {
		seen[x]++
	}
	for _, x := range bs {
		seen[x]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

// Without a filter nothing is left out, whatever the lock-taking
// defaults (--what=idle:sleep:shutdown, --why="Unknown reason",
// --mode=block) are; and filtering to nothing is "No inhibitors.".
func TestListUnfilteredKeepsAll(t *testing.T) {
	if got := whos(t); len(got) != len(locks) {
		t.Errorf("%d rows, want %d", len(got), len(locks))
	}
	var out bytes.Buffer
	run([]string{"--list", "--who=nobody"}, &out, io.Discard, connectTo(&fakeBus{inhibits: locks}))
	if out.String() != "No inhibitors.\n" {
		t.Errorf("filtered to nothing: %q", out.String())
	}
	out.Reset()
	run([]string{"--list", "--who=nobody", "--json=short"}, &out, io.Discard, connectTo(&fakeBus{inhibits: locks}))
	if out.String() != "" {
		t.Errorf("filtered to nothing, JSON: %q", out.String())
	}
	out.Reset()
	run([]string{"--list", "--mode=delay"}, &out, io.Discard, connectTo(&fakeBus{inhibits: locks}))
	if !strings.Contains(out.String(), "\n2 inhibitors listed.\n") {
		t.Errorf("footer counts the filtered rows: %q", out.String())
	}
}

func TestFnmatchCasefold(t *testing.T) {
	for _, c := range []struct {
		pat, s string
		want   bool
	}{
		{"", "", true},
		{"*", "", true},
		{"a*b", "a/x/b", true},
		{`\*`, "*", true},
		{`\*`, "x", false},
		{"[a-c]x", "Bx", true},
		{"[^a-c]x", "dx", true},
		{"[!a-c]x", "bx", false},
		{"[]]", "]", true},
		{"[", "[", true}, // no closing bracket: a plain '['
		{"[[:digit:]]*", "4 locks", true},
		{"[[:digit:]]*", "four", false},
		{"ünïcode", "ÜNÏCODE", true},
		{"?", "é", true},
		{"a?", "a", false},
		// Measured against glibc's fnmatch(FNM_CASEFOLD) in C.UTF-8:
		{`a\`, `a\`, false}, // a trailing backslash matches nothing
		{`\`, `\`, false},
		{"[[:bogus:]]", "a", false}, // an unknown class fails the pattern
		{"[[:bogus:]]*", "abc", false},
		{"[[:bogus:]a]", "a", false},
		{"[[:upper:]]", "a", false}, // classes see the rune unfolded
		{"[[:upper:]]", "A", true},
		{"[[:lower:]]", "A", false},
		{"[[:lower:]]", "a", true},
		{"[Z-a]", "_", false}, // range ends fold: z-a is empty
		{"[Z-a]", "z", false},
		{"[Z-a]", "Z", false},
		{"[a-c]", "B", true},
		{"[A-C]", "b", true},
		{"[!a-c]", "B", false},
		{"[ab", "[ab", true},
		{"a[", "a[", true},
		{"[a-]", "-", true},
		{`[\]]`, "]", true},
		{"[[:alpha:]]", "é", true},
	} {
		if got := fnmatchFold(c.pat, c.s); got != c.want {
			t.Errorf("fnmatchFold(%q, %q) = %v", c.pat, c.s, got)
		}
	}
}

// Who and Why are the lock taker's: a user's lock must not paint
// escape sequences on the terminal of whoever lists the locks. The
// text table escapes them, a tab and a newline too (they would break
// the row); --json is encoding/json's, escaped already.
func TestListEscapesControls(t *testing.T) {
	bus := &fakeBus{inhibits: []inhibitor{
		{What: "sleep", Who: "evil\x1b]0;owned\x07", Why: "line\nbreak\ttab \x9b2J ünï", Mode: "block", UID: 1000, PID: 4294967295},
	}}
	var out bytes.Buffer
	run([]string{"--list", "--no-legend"}, &out, io.Discard, connectTo(bus))
	got := out.String()
	for _, c := range []string{"\x1b", "\x07", "\x9b", "\t"} {
		if strings.Contains(got, c) {
			t.Errorf("raw %q in %q", c, got)
		}
	}
	if strings.Count(got, "\n") != 1 {
		t.Errorf("a newline in Why split the row: %q", got)
	}
	for _, want := range []string{`evil\x1b]0;owned\x07`, `line\x0abreak\x09tab \x9b2J ünï`} {
		if !strings.Contains(got, want) {
			t.Errorf("%q not in %q", want, got)
		}
	}
	out.Reset()
	run([]string{"--list", "--json=short"}, &out, io.Discard, connectTo(bus))
	if !strings.Contains(out.String(), `"who":"evil\u001b]0;owned\u0007"`) {
		t.Errorf("--json changed: %s", out.String())
	}
}
