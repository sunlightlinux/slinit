package journal

import (
	"strings"
	"testing"
	"time"
)

// journalctl's -t and -T take shell patterns (systemd 263).
func TestIdentifierGlobs(t *testing.T) {
	for _, tc := range []struct {
		include, exclude []string
		ident            string
		want             bool
	}{
		{[]string{"ssh*"}, nil, "sshd-session", true},
		{[]string{"ssh*"}, nil, "xssh", false},
		{[]string{"cron", "ssh?"}, nil, "sshd", true},
		{[]string{"cron", "ssh?"}, nil, "cron", true},
		{[]string{"postfix*"}, nil, "postfix/smtpd", true},
		{[]string{"postfix/[!s]*"}, nil, "postfix/qmgr", true},
		{[]string{"postfix/[!s]*"}, nil, "postfix/smtpd", false},
		{[]string{"[x]"}, nil, "[x]", true}, // the identifier itself
		{[]string{"[x]"}, nil, "x", true},
		{[]string{"a\\*"}, nil, "a\\b", true}, // a backslash is no escape
		{[]string{"x[y"}, nil, "x[y", true},
		{nil, []string{"ssh*"}, "sshd", false},
		{nil, []string{"ssh*"}, "cron", true},
		{[]string{"ssh*"}, []string{"*-session"}, "sshd-session", false},
		{[]string{"ssh*"}, []string{"*-session"}, "sshd", true},
	} {
		for _, compiled := range []bool{false, true} {
			f := QueryFilter{MinPriority: -1, Identifiers: tc.include, ExcludeIdentifiers: tc.exclude}
			if compiled {
				if err := f.CompileIdentifiers(); err != nil {
					t.Fatal(err)
				}
			}
			if got := f.Match(&Event{SyslogIdentifier: tc.ident}); got != tc.want {
				t.Errorf("-t %q -T %q, compiled %v: %q is %v, want %v", tc.include, tc.exclude, compiled, tc.ident, got, tc.want)
			}
		}
	}
}

// The patterns are bounded; plain names, as many as before, are not.
func TestIdentifierGlobsBounded(t *testing.T) {
	names := make([]string, 5000)
	for i := range names {
		names[i] = strings.Repeat("a", 100)
	}
	f := QueryFilter{Identifiers: names}
	if err := f.CompileIdentifiers(); err != nil {
		t.Errorf("plain names: %v", err)
	}
	pat := strings.Repeat("a*", MaxIdentGlobBytes/2)
	for _, f := range []QueryFilter{{Identifiers: []string{pat, "*"}}, {ExcludeIdentifiers: []string{pat, "*"}}} {
		if err := f.CompileIdentifiers(); err == nil {
			t.Error("patterns above the limit were accepted")
		}
	}
	f = QueryFilter{Identifiers: []string{pat}}
	if err := f.CompileIdentifiers(); err != nil {
		t.Errorf("patterns at the limit: %v", err)
	}
	if f.Match(&Event{SyslogIdentifier: strings.Repeat("a", 60000)}) {
		t.Error("a pattern was tried on an identifier of 60000 bytes")
	}
}

// The patterns are read once for a query, not for each event of the ring:
// 340 of them took PID 1 seconds.
func TestIdentifierGlobsReadOnce(t *testing.T) {
	f := manyGlobs(t)
	e := &Event{SyslogIdentifier: strings.Repeat("ab", maxGlobIdent/2)}
	if n := testing.AllocsPerRun(20, func() { f.Match(e) }); n > 5 {
		t.Errorf("%v allocations for an event", n)
	}
}

func manyGlobs(t testing.TB) *QueryFilter {
	f := &QueryFilter{MinPriority: -1}
	for range 340 {
		f.Identifiers = append(f.Identifiers, "*b?")
	}
	if err := f.CompileIdentifiers(); err != nil {
		t.Fatal(err)
	}
	return f
}

func BenchmarkIdentifierGlobsFullRing(b *testing.B) {
	buf := NewEventBuffer(0)
	for range 4096 {
		buf.Push(&Event{SyslogIdentifier: strings.Repeat("ab", maxGlobIdent/2)})
	}
	f := manyGlobs(b)
	for b.Loop() {
		buf.Query(*f, 0)
	}
}

func TestQueryUntilStops(t *testing.T) {
	buf := NewEventBuffer(16)
	for range 16 {
		buf.Push(&Event{Msg: "x"})
	}
	f := QueryFilter{MinPriority: -1, Matches: [][]string{{"MESSAGE=x"}}}
	asked := 0
	defer func(d time.Duration) { queryStopInterval = d }(queryStopInterval)
	queryStopInterval = 0
	if got, _ := buf.QueryUntil(f, 0, func() bool { asked++; return asked == 5 }); len(got) != 4 {
		t.Errorf("%d events, want the 4 before the stop", len(got))
	}
}
