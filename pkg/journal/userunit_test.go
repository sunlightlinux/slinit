package journal

import (
	"path/filepath"
	"testing"
)

// The events of a user instance's units carry the unit a second time, and
// only those: what the caller put there is not taken.
func TestEmitterMarksUserInstance(t *testing.T) {
	if err := InitIDs("h"); err != nil {
		t.Skip(err)
	}
	for _, user := range []bool{false, true} {
		buf := NewEventBuffer(4)
		e := NewEmitter(buf, filepath.Join(t.TempDir(), "none"))
		e.SetUserInstance(user)
		_ = e.Emit(&Event{Msg: "a", Unit: "web", UserUnit: "forged"}) // no listener: the ring has it
		_ = e.Emit(&Event{Msg: "b"})
		evs, _ := buf.Query(QueryFilter{MinPriority: -1}, 0)
		if len(evs) != 2 {
			t.Fatalf("%d events in the ring, want 2", len(evs))
		}
		want := ""
		if user {
			want = "web"
		}
		if evs[0].Unit != "web" || evs[0].UserUnit != want || evs[1].UserUnit != "" {
			t.Errorf("user=%v: %q/%q and %q; want web/%q and none", user, evs[0].Unit, evs[0].UserUnit, evs[1].UserUnit, want)
		}
	}
}

func TestQueryFilterUserUnits(t *testing.T) {
	user := &Event{Ts: 1, Unit: "web", UserUnit: "web", Pid: 700}
	system := &Event{Ts: 1, Unit: "web", Pid: 1}
	old := &Event{Ts: 1, Unit: "web", Pid: 700} // either's, from before 4.24.0
	kernel := &Event{Ts: 1, Unit: "kernel", Transport: TransportKernel}
	none := &Event{Ts: 1, Pid: 700}
	// A user instance can be PID 1 of a container.
	first := &Event{Ts: 1, Unit: "web", UserUnit: "web", Pid: 1}
	for _, tc := range []struct {
		name        string
		units, uu   []string
		keep, leave []*Event
	}{
		{"-u", []string{"web"}, nil, []*Event{user, system, old, first}, []*Event{none}},
		{"--user-unit", nil, []string{"web.service"}, []*Event{user, old, first}, []*Event{system, none}},
		{"--user-unit pattern", nil, []string{"w*"}, []*Event{user, old, first}, []*Event{system, none}},
		{"--user-unit of any name", nil, []string{"*"}, []*Event{user, old, first}, []*Event{system, kernel, none}},
		{"another", nil, []string{"db"}, nil, []*Event{user, system, old, first, none}},
		{"-u db or --user-unit", []string{"db"}, []string{"web"}, []*Event{user}, []*Event{system}},
	} {
		f := QueryFilter{MinPriority: -1, Units: tc.units, UserUnits: tc.uu}
		for _, compiled := range []bool{false, true} {
			if compiled {
				if err := f.CompileUnits(); err != nil {
					t.Fatal(err)
				}
			}
			for want, evs := range map[bool][]*Event{true: tc.keep, false: tc.leave} {
				for _, e := range evs {
					if f.Match(e) != want {
						t.Errorf("%s (compiled %v): %+v kept %v, want %v", tc.name, compiled, e, !want, want)
					}
				}
			}
		}
	}
	if err := (&QueryFilter{UserUnits: make([]string, MaxUnitNames+1)}).CompileUnits(); err == nil {
		t.Error("too many --user-unit names were taken")
	}
	if (QueryFilter{MinPriority: -1, UserUnits: []string{"x"}}).TimesAndBootOnly() {
		t.Error("a filter with UserUnits passes for one without")
	}
}
