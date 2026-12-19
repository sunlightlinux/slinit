package envfile

import (
	"reflect"
	"testing"
)

// The wanted values are systemd 257's: its environment.d generator, which
// reads files with the same parser as EnvironmentFile=, printed them.
func TestParse(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"A=x y  \nB = z\n", []string{"A=x y", "B=z"}},
		{"OPTIONS=\"\"\nB='-x -y'\n", []string{"OPTIONS=", "B=-x -y"}},
		{"# c\n ;c\nA=1\n#B=2", []string{"A=1"}},
		{"# a \\\nA=1\n", []string{"A=1"}},
		{"A=\"c\\d \\\" \\$x \\\\\"\n", []string{`A=c\d " $x \`}},
		{"A='c\\d'\"e\" 'f'\n", []string{`A=c\def`}},
		{"A=a\"b\" 'c'\n", []string{`A=a"b" 'c'`}},
		{"A=\"a\" b  \n", []string{"A=ab"}},
		{"A=a\\\nb\\ \\\\ \nB=1", []string{`A=ab \`, "B=1"}},
		{"A=\"one\ntwo\\\nthree\"\nB=1\n", []string{"A=one\ntwothree", "B=1"}},
		{"A=\"open\nB=1\n", []string{"A=open\nB=1\n"}},
		{"1A=x\nA-B=y\nexport C=z\nno equals\nD=", []string{"D="}},
		{"A=1\r\nA=2\r\n", []string{"A=1", "A=2"}},
		{"A=\xff\nB=é\n", []string{"B=é"}},
		{"A=x # y\n", []string{"A=x # y"}},
	} {
		if got := Parse([]byte(c.in)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
	if m := Map([]byte("A=1\nB=x\nA=2\n")); m["A"] != "2" || m["B"] != "x" || len(m) != 2 {
		t.Errorf("Map: %v", m)
	}
}

// Split keeps every byte of a file, and reads values as Parse does but for
// comments after them.
func TestSplit(t *testing.T) {
	in := "# c\n\n  A=x y  \nB=Ionut's PC # mine\n;D=1\nno equals\n" +
		"E=\"one\ntwo\" # tail\nF=a#b\nG='q' \nH= # none\nI=1\\\n2\nJ-K=z"
	want := []Entry{
		{Raw: "# c"}, {Raw: ""}, {"  A=x y  ", "A", "x y"}, {"B=Ionut's PC # mine", "B", "Ionut's PC"},
		{Raw: ";D=1"}, {Raw: "no equals"}, {"E=\"one\ntwo\" # tail", "E", "one\ntwo"}, {"F=a#b", "F", "a#b"},
		{"G='q' ", "G", "q"}, {"H= # none", "H", ""}, {"I=1\\\n2", "I", "12"}, {"J-K=z", "J-K", "z"},
	}
	got, closed := Split([]byte(in))
	if !closed || !reflect.DeepEqual(got, want) {
		t.Errorf("closed %v\n got %q\nwant %q", closed, got, want)
	}
	if got, _ := Split([]byte("A=1\r\n#c\r\nB=2\r\n")); !reflect.DeepEqual(got,
		[]Entry{{"A=1", "A", "1"}, {Raw: "#c"}, {"B=2", "B", "2"}}) {
		t.Errorf("CRLF: %q", got)
	}
	for _, s := range []string{"A=\"x\n", "A='x\nB=1\n", "A=x\\"} {
		if _, closed := Split([]byte(s)); closed {
			t.Errorf("%q: closed", s)
		}
	}
}
