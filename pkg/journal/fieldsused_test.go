package journal

import (
	"math/rand"
	"reflect"
	"testing"
)

// Match says the same of an event and of one with the fields alone that
// FieldsUsed names. Each field of QueryFilter that a caller sets has its
// place here: a new one is not covered until it is added.
func TestFieldsUsedAreAllMatchNeeds(t *testing.T) {
	rnd := rand.New(rand.NewSource(3))
	pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
	some := func(s ...string) []string { return []string{pick(s...), pick(s...)} }
	set := map[string]func(*QueryFilter){
		"Units":              func(q *QueryFilter) { q.Units = some("a", "b", "c*") },
		"UserUnits":          func(q *QueryFilter) { q.UserUnits = some("a", "b", "c*") },
		"MinPriority":        func(q *QueryFilter) { q.MinPriority = Priority(rnd.Intn(8)) },
		"PriorityFrom":       func(q *QueryFilter) { q.PriorityFrom = Priority(rnd.Intn(8)) },
		"Since":              func(q *QueryFilter) { q.Since = int64(rnd.Intn(10)) },
		"Until":              func(q *QueryFilter) { q.Until = int64(rnd.Intn(10)) },
		"Transports":         func(q *QueryFilter) { q.Transports = []Transport{TransportKernel, TransportStdout} },
		"Identifiers":        func(q *QueryFilter) { q.Identifiers = some("a", "b", "c*", "unknown") },
		"ExcludeIdentifiers": func(q *QueryFilter) { q.ExcludeIdentifiers = some("a", "b", "c*", "unknown") },
		"GrepPattern":        func(q *QueryFilter) { q.GrepPattern = pick("a", "B") },
		"GrepInsensitive":    func(q *QueryFilter) { q.GrepInsensitive = true },
		"InvocationID":       func(q *QueryFilter) { q.InvocationID = pick("a", "b") },
		"Namespace":          func(q *QueryFilter) { q.Namespace = pick("a", "b") },
		"BootID":             func(q *QueryFilter) { q.BootID = pick("a", "b") },
		"Matches": func(q *QueryFilter) {
			q.Matches = nil
			for range 1 + rnd.Intn(2) {
				var g []string
				for range 1 + rnd.Intn(2) {
					f := exportFields[rnd.Intn(len(exportFields))].name
					g = append(g, pick(f, f, "OTHER")+"="+pick("a", "b", "c", "0", "1", "6"))
				}
				q.Matches = append(q.Matches, g)
			}
		},
	}
	var names []string
	for i := range reflect.TypeFor[QueryFilter]().NumField() {
		f := reflect.TypeFor[QueryFilter]().Field(i)
		if !f.IsExported() {
			continue
		}
		if set[f.Name] == nil {
			t.Fatalf("QueryFilter.%s: not known to this test, nor maybe to FieldsUsed", f.Name)
		}
		names = append(names, f.Name)
	}
	v := func() string { return pick("", "a", "b", "c", "cc") }
	yes, no := 0, 0
	for range 200000 {
		q := QueryFilter{MinPriority: -1}
		for range 1 + rnd.Intn(2) {
			set[names[rnd.Intn(len(names))]](&q)
		}
		if err := q.CompileMatches(); err != nil {
			t.Fatal(err)
		}
		e := &Event{Ts: int64(rnd.Intn(10)), BootID: v(), Msg: v(), Prio: Priority(rnd.Intn(8)), Unit: v(), UserUnit: v(),
			SyslogIdentifier: v(), Transport: Transport(pick("kernel", "stdout", "driver")), Pid: rnd.Intn(3), Uid: rnd.Intn(2), Gid: rnd.Intn(2),
			Comm: v(), Exe: v(), Cmdline: v(), Hostname: v(), MachineID: v(), Namespace: v(),
			Fields: map[string]string{"OTHER": v(), "SLINIT_INVOCATION_ID": v()}}
		part := &Event{Ts: e.Ts, Mts: e.Mts, Bts: e.Bts, Fields: map[string]string{}}
		for _, n := range q.FieldsUsed() {
			switch n {
			case "PRIORITY":
				part.Prio = e.Prio
			case "MESSAGE":
				part.Msg = e.Msg
			case "SYSLOG_IDENTIFIER":
				part.SyslogIdentifier = e.SyslogIdentifier
			case "_TRANSPORT":
				part.Transport = e.Transport
			case "_SLINIT_UNIT":
				part.Unit = e.Unit
			case "_SLINIT_USER_UNIT":
				part.UserUnit = e.UserUnit
			case "_PID":
				part.Pid = e.Pid
			case "_UID":
				part.Uid = e.Uid
			case "_GID":
				part.Gid = e.Gid
			case "_COMM":
				part.Comm = e.Comm
			case "_EXE":
				part.Exe = e.Exe
			case "_CMDLINE":
				part.Cmdline = e.Cmdline
			case "_HOSTNAME":
				part.Hostname = e.Hostname
			case "_BOOT_ID":
				part.BootID = e.BootID
			case "_MACHINE_ID":
				part.MachineID = e.MachineID
			case "_NAMESPACE":
				part.Namespace = e.Namespace
			default:
				part.Fields[n] = e.Fields[n]
			}
		}
		want := q.Match(e)
		if got := q.Match(part); got != want {
			t.Fatalf("filter %+v, event %+v: %v, with the fields %v alone %v", q, e, want, q.FieldsUsed(), got)
		}
		if want {
			yes++
		} else {
			no++
		}
	}
	if yes < 20000 || no < 20000 {
		t.Fatalf("%d yes, %d no: the test looks at one answer only", yes, no)
	}
}
