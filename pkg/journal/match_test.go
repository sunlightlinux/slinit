package journal

import (
	"strings"
	"testing"
)

// matchEvents is a small journal: three senders, two of them sharing a
// uid, one carrying a freeform field that shadows a core field name.
func matchEvents() []*Event {
	return []*Event{
		{Ts: 1e9, Msg: "sshd up", Prio: PriorityInfo, Unit: "sshd.service", SyslogIdentifier: "sshd",
			Transport: TransportSyslog, Pid: 100, Uid: 1000, Gid: 1000, Comm: "sshd", Exe: "/usr/sbin/sshd"},
		{Ts: 2e9, Msg: "cron ran", Prio: PriorityNotice, Unit: "cron.service", SyslogIdentifier: "cron",
			Transport: TransportStdout, Pid: 200, Uid: 1000, Comm: "cron", Exe: "/usr/sbin/cron"},
		{Ts: 3e9, Msg: "oops", Prio: PriorityError, Transport: TransportKernel},
		{Ts: 4e9, Msg: "sshd failed", Prio: PriorityError, Unit: "sshd.service", SyslogIdentifier: "sshd",
			Transport: TransportSyslog, Pid: 101, Uid: 0, Comm: "sshd", Exe: "/usr/sbin/sshd",
			Fields: map[string]string{"SLINIT_EVENT": "failed", "PRIORITY": "custom"}},
	}
}

// msgsOf lists the messages of the events filter keeps, in order.
func msgsOf(t *testing.T, f QueryFilter) string {
	t.Helper()
	if err := f.CompileMatches(); err != nil {
		t.Fatalf("CompileMatches: %v", err)
	}
	if err := f.CompileGrep(); err != nil {
		t.Fatalf("CompileGrep: %v", err)
	}
	var kept []string
	for _, e := range matchEvents() {
		if f.Match(e) {
			kept = append(kept, e.Msg)
		}
	}
	return strings.Join(kept, "|")
}

// The match algebra journalctl(1) defines: different fields AND, the
// same field OR, "+" ORs whole groups, and every option filter ANDs
// with the result.
func TestFieldMatchAlgebra(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		mod  func(*QueryFilter)
		want string
	}{
		{"one field", []string{"_PID=100"}, nil, "sshd up"},
		{"numeric priority as export prints it", []string{"PRIORITY=3"}, nil, "oops|sshd failed"},
		{"priority name is not the export value", []string{"PRIORITY=err"}, nil, ""},
		{"different fields AND", []string{"_UID=1000", "_COMM=sshd"}, nil, "sshd up"},
		{"same field OR", []string{"_PID=100", "_PID=200"}, nil, "sshd up|cron ran"},
		{"same field OR, other field AND", []string{"_PID=100", "_PID=200", "_COMM=cron"}, nil, "cron ran"},
		{"plus ORs groups", []string{"_TRANSPORT=kernel", "+", "_PID=200"}, nil, "cron ran|oops"},
		{"plus with AND inside each group", []string{"_COMM=sshd", "PRIORITY=3", "+", "_TRANSPORT=stdout"}, nil, "cron ran|sshd failed"},
		{"unit field as export names it", []string{"_SLINIT_UNIT=sshd.service"}, nil, "sshd up|sshd failed"},
		{"verbose names are not export's: nothing", []string{"UNIT=cron.service"}, nil, ""},
		{"TRANSPORT is not _TRANSPORT", []string{"TRANSPORT=stdout"}, nil, ""},
		{"exe", []string{"_EXE=/usr/sbin/sshd"}, nil, "sshd up|sshd failed"},
		{"freeform field", []string{"SLINIT_EVENT=failed"}, nil, "sshd failed"},
		{"freeform shadowing a core name: either value", []string{"PRIORITY=custom"}, nil, "sshd failed"},
		{"unknown field matches nothing", []string{"_SYSTEMD_SESSION=1"}, nil, ""},
		{"unknown field in one group only", []string{"_SYSTEMD_SESSION=1", "+", "_PID=200"}, nil, "cron ran"},
		{"uid 0 of an entry with a process", []string{"_UID=0", "_COMM=sshd"}, nil, "sshd failed"},
		{"no uid without a process", []string{"_UID=0", "_TRANSPORT=kernel"}, nil, ""},
		{"empty value matches nothing", []string{"_COMM="}, nil, ""},
		{"value is compared whole", []string{"_COMM=ssh"}, nil, ""},
		{"value may hold =", []string{"MESSAGE=a=b"}, nil, ""},
		{"message", []string{"MESSAGE=oops"}, nil, "oops"},
		{"AND with -u", []string{"_UID=1000"}, func(f *QueryFilter) { f.Units = []string{"cron.service"} }, "cron ran"},
		{"AND with -p", []string{"_COMM=sshd"}, func(f *QueryFilter) { f.MinPriority = PriorityError }, "sshd failed"},
		{"AND with -g", []string{"_COMM=sshd"}, func(f *QueryFilter) { f.GrepPattern = "up" }, "sshd up"},
		{"AND with --since", []string{"_COMM=sshd"}, func(f *QueryFilter) { f.Since = 2e9 }, "sshd failed"},
		{"option ANDs every + group", []string{"_TRANSPORT=kernel", "+", "_PID=200"},
			func(f *QueryFilter) { f.MinPriority = PriorityError }, "oops"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groups, err := ParseMatchArgs(tc.args)
			if err != nil {
				t.Fatalf("ParseMatchArgs(%q): %v", tc.args, err)
			}
			f := QueryFilter{MinPriority: -1, Matches: groups}
			if tc.mod != nil {
				tc.mod(&f)
			}
			if got := msgsOf(t, f); got != tc.want {
				t.Errorf("%q kept %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

// A filter whose matches were never compiled (a caller that forgot)
// gives the same answer, only slower.
func TestFieldMatchUncompiled(t *testing.T) {
	groups, _ := ParseMatchArgs([]string{"_PID=100", "_PID=200", "+", "_TRANSPORT=kernel"})
	f := QueryFilter{MinPriority: -1, Matches: groups}
	var kept []string
	for _, e := range matchEvents() {
		if f.Match(e) {
			kept = append(kept, e.Msg)
		}
	}
	if got := strings.Join(kept, "|"); got != "sshd up|cron ran|oops" {
		t.Errorf("uncompiled kept %q", got)
	}
}

// Buffer queries apply matches before the tail: -n 1 _COMM=sshd is the
// last sshd entry, not the last entry if it happens to be sshd's.
func TestBufferQueryMatchesBeforeLimit(t *testing.T) {
	b := NewEventBuffer(64)
	for _, e := range matchEvents() {
		b.Push(e)
	}
	b.Push(&Event{Ts: 5e9, Msg: "last", Transport: TransportDriver})
	f := QueryFilter{MinPriority: -1, Matches: [][]string{{"_PID=100"}}}
	if err := f.CompileMatches(); err != nil {
		t.Fatal(err)
	}
	got, _ := b.Query(f, 1)
	if len(got) != 1 || got[0].Msg != "sshd up" {
		t.Fatalf("Query(-n 1 _PID=100) = %v", got)
	}
}

func TestParseMatchArgsErrors(t *testing.T) {
	long := strings.Repeat("A", MaxFieldNameLen+1)
	many := make([]string, 0, MaxMatchTerms+1)
	for i := 0; i <= MaxMatchTerms; i++ {
		many = append(many, "_PID=1")
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no =", []string{"sshd"}, `invalid match "sshd"`},
		{"lowercase field", []string{"_pid=1"}, `invalid match "_pid=1"`},
		{"empty field", []string{"=1"}, `invalid match "=1"`},
		{"double underscore", []string{"__CURSOR=x"}, `invalid match "__CURSOR=x"`},
		{"dash in name", []string{"MY-FIELD=1"}, "invalid match"},
		{"leading +", []string{"+", "_PID=1"}, `"+" can only be used between terms`},
		{"trailing +", []string{"_PID=1", "+"}, `"+" can only be used between terms`},
		{"double +", []string{"_PID=1", "+", "+", "_PID=2"}, `"+" can only be used between terms`},
		{"name too long", []string{long + "=1"}, "field name longer than"},
		{"value too long", []string{"MESSAGE=" + strings.Repeat("x", MaxMessageLen+1)}, "value longer than"},
		{"too many", many, "more than"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseMatchArgs(tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ParseMatchArgs: err %v, want containing %q", err, tc.want)
			}
		})
	}
	// Digits first are fine, as in journalctl (match_is_valid).
	if _, err := ParseMatchArgs([]string{"9P=1", "A_9=x=y"}); err != nil {
		t.Errorf("valid names refused: %v", err)
	}
}

// What a client sends is checked again by the server: the same bounds
// and syntax, and no empty group.
func TestCompileMatchesRefusesHostileRequests(t *testing.T) {
	many := make([]string, MaxMatchTerms+1)
	for i := range many {
		many[i] = "_PID=1"
	}
	spread := make([][]string, MaxMatchTerms+1)
	for i := range spread {
		spread[i] = []string{"_PID=1"}
	}
	for _, tc := range []struct {
		name   string
		groups [][]string
	}{
		{"empty group", [][]string{{"_PID=1"}, {}}},
		{"bad term", [][]string{{"pid=1"}}},
		{"plus as a term", [][]string{{"+"}}},
		{"too many in one group", [][]string{many}},
		{"too many across groups", spread},
		{"name too long", [][]string{{strings.Repeat("A", MaxFieldNameLen+1) + "=1"}}},
		{"value too long", [][]string{{"MESSAGE=" + strings.Repeat("x", MaxMessageLen+1)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := QueryFilter{MinPriority: -1, Matches: tc.groups}
			if err := f.CompileMatches(); err == nil {
				t.Error("CompileMatches accepted it")
			}
		})
	}
}

// Every name the export accessor yields is a name a match finds the
// event by, with the same value: one accessor, not a second mapping.
func TestExportFieldsAndMatchesAgree(t *testing.T) {
	for _, e := range matchEvents() {
		n := 0
		e.EachExportField(func(name, value string) {
			if value == "" {
				return
			}
			n++
			f := QueryFilter{MinPriority: -1, Matches: [][]string{{name + "=" + value}}}
			if err := f.CompileMatches(); err != nil {
				t.Fatalf("%s=%s: %v", name, value, err)
			}
			if !f.Match(e) {
				t.Errorf("event %q: export prints %s=%s, the match does not find it", e.Msg, name, value)
			}
		})
		if n == 0 {
			t.Errorf("event %q: export accessor yielded nothing", e.Msg)
		}
	}
}

// A match selects an entry exactly when -o export prints that
// FIELD=VALUE line for it, in both directions, for the names the
// journal computes and for a sender's freeform fields that reuse them:
// export prints both a computed PRIORITY and a sender's PRIORITY, so a
// match finds either; it prints no UNIT, TRANSPORT or TS_NSEC of its
// own (verbose does), so those match only a sender's field of that
// name. _SLINIT_UNIT and the other _ fields are the trusted forms.
func TestMatchIffExportPrintsLine(t *testing.T) {
	events := []*Event{
		{Ts: 5e9, Mts: 6e9, Msg: "m", Prio: PriorityError, Unit: "u.service", Transport: TransportStdout, Pid: 7,
			Fields: map[string]string{"PRIORITY": "9", "UNIT": "fake.service", "TRANSPORT": "kernel"}},
		{Ts: 5e9, Mts: 6e9, Msg: "m", Prio: PriorityInfo, Unit: "u.service", Transport: TransportStdout},
	}
	candidates := []string{
		"PRIORITY=3", "PRIORITY=9", "PRIORITY=6", "MESSAGE=m",
		"UNIT=u.service", "UNIT=fake.service", "_SLINIT_UNIT=u.service", "_SLINIT_UNIT=fake.service",
		"TRANSPORT=stdout", "TRANSPORT=kernel", "_TRANSPORT=stdout", "_TRANSPORT=kernel",
		"TS_NSEC=5000000000", "MTS_NSEC=6000000000", "_PID=7",
	}
	for i, e := range events {
		printed := map[string]bool{}
		e.EachExportField(func(name, value string) {
			if value != "" {
				printed[name+"="+value] = true
			}
		})
		for _, c := range candidates {
			f := QueryFilter{MinPriority: -1, Matches: [][]string{{c}}}
			if err := f.CompileMatches(); err != nil {
				t.Fatal(err)
			}
			if got := f.Match(e); got != printed[c] {
				t.Errorf("event %d: match %s = %v, export prints it: %v", i, c, got, printed[c])
			}
		}
	}
}
