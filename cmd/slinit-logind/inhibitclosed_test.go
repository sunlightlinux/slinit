package main

import "testing"

// Every class Inhibit accepts, in every mode, has a polkit action
// mayInhibit knows; and a class without one is refused, not skipped.
func TestInhibitClassesHaveActions(t *testing.T) {
	for class := range inhibitWhats {
		for _, mode := range []string{"block", "block-weak", "delay"} {
			if _, ok := inhibitActions[inhibitAction(class, mode)]; !ok {
				t.Errorf("%s/%s: no action for %s", class, mode, inhibitAction(class, mode))
			}
		}
	}
}

func TestInhibitUnknownClassFailsClosed(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, TTY: "tty2"})
	a := w.caller(":1.a", 1000, 10, "c2")
	if err := w.m.mayInhibit(a, "no-such-class", "block", false); !denied(err) {
		t.Errorf("a class with no polkit action: %v, want AccessDenied", err)
	}
	if err := w.m.mayInhibit(a, "idle:no-such-class", "block", false); !denied(err) {
		t.Errorf("a known class beside an unknown one: %v, want AccessDenied", err)
	}
}
