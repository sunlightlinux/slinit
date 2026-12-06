package journal

import (
	"strings"
	"testing"
)

// FuzzParseMatchArgs feeds journalctl match arguments, NUL-separated, to
// the parser the client uses and then to the check the server applies to
// what a client sends. Checked:
//   - whatever ParseMatchArgs accepts, the server accepts too (a client
//     never builds a request its own server refuses);
//   - accepted groups are non-empty, hold no "+", and stay within
//     MaxMatchTerms, MaxFieldNameLen and MaxMessageLen;
//   - matching the result against an event does not panic.
func FuzzParseMatchArgs(f *testing.F) {
	f.Add("_PID=1\x00+\x00_COMM=sshd")
	f.Add("+\x00_PID=1")
	f.Add("PRIORITY=3\x00PRIORITY=4\x00MESSAGE=a=b")
	f.Add("__CURSOR=x")
	f.Add("lower=1")
	f.Fuzz(func(t *testing.T, s string) {
		args := strings.Split(s, "\x00")
		groups, err := ParseMatchArgs(args)
		if err != nil {
			return
		}
		terms := 0
		for _, g := range groups {
			if len(g) == 0 {
				t.Fatalf("empty group from %q", args)
			}
			for _, term := range g {
				terms++
				if term == "+" {
					t.Fatalf("+ kept as a term from %q", args)
				}
				name, value, ok := strings.Cut(term, "=")
				if !ok || len(name) > MaxFieldNameLen || len(value) > MaxMessageLen {
					t.Fatalf("term %q out of bounds", term)
				}
			}
		}
		if terms > MaxMatchTerms {
			t.Fatalf("%d terms accepted", terms)
		}
		q := QueryFilter{MinPriority: -1, Matches: groups}
		if err := q.CompileMatches(); err != nil {
			t.Fatalf("server refuses what the client built from %q: %v", args, err)
		}
		q.Match(&Event{Msg: "m", Pid: 1, Comm: "sshd", Fields: map[string]string{"A": "b"}})
	})
}
