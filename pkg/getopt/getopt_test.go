package getopt

import (
	"reflect"
	"testing"
)

var opts = []Option{
	{Long: "help", Short: 'h'},
	{Long: "unescape", Short: 'u'},
	{Long: "path", Short: 'p'},
	{Long: "suffix", Arg: RequiredArg},
	{Long: "stdin"},
	{Long: "type", Short: 't', Arg: RequiredArg},
	{Long: "diff", Arg: OptionalArg},
}

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		args []string
		opts []Opt
		rest []string
		err  string
	}{
		{args: []string{"a", "-up", "b"}, opts: []Opt{{Name: "unescape"}, {Name: "path"}}, rest: []string{"a", "b"}},
		{args: []string{"--unesc", "x"}, opts: []Opt{{Name: "unescape"}}, rest: []string{"x"}},
		{args: []string{"--suf=service", "x"}, opts: []Opt{{Name: "suffix", Value: "service", HasValue: true}}, rest: []string{"x"}},
		{args: []string{"--suffix", "mount"}, opts: []Opt{{Name: "suffix", Value: "mount", HasValue: true}}},
		{args: []string{"-tmasked"}, opts: []Opt{{Name: "type", Value: "masked", HasValue: true}}},
		{args: []string{"-t", "masked"}, opts: []Opt{{Name: "type", Value: "masked", HasValue: true}}},
		{args: []string{"--diff"}, opts: []Opt{{Name: "diff"}}},
		{args: []string{"--diff=no"}, opts: []Opt{{Name: "diff", Value: "no", HasValue: true}}},
		{args: []string{"--", "-u", "--x"}, rest: []string{"-u", "--x"}},
		{args: []string{"-"}, rest: []string{"-"}},
		{args: []string{"--s"}, err: "p: option '--s' is ambiguous; possibilities: '--stdin' '--suffix'"},
		{args: []string{"--nope"}, err: "p: unrecognized option '--nope'"},
		{args: []string{"--help=x"}, err: "p: option '--help' doesn't allow an argument"},
		{args: []string{"--suffix"}, err: "p: option '--suffix' requires an argument"},
		{args: []string{"-x"}, err: "p: invalid option -- 'x'"},
		{args: []string{"-t"}, err: "p: option requires an argument -- 't'"},
	} {
		got, rest, err := Parse("p", tc.args, opts)
		if tc.err != "" {
			if err == nil || err.Error() != tc.err {
				t.Errorf("%q: err %v, want %q", tc.args, err, tc.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, tc.opts) || !reflect.DeepEqual(rest, tc.rest) {
			t.Errorf("%q: %v %q %v, want %v %q", tc.args, got, rest, err, tc.opts, tc.rest)
		}
	}
}
