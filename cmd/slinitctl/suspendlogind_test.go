package main

import "testing"

func TestLogindSleepMethodHybrid(t *testing.T) {
	for state, want := range map[string]string{"": "Suspend", "mem": "Suspend", "disk": "Hibernate", "hybrid": "HybridSleep"} {
		if got, ok := logindSleepMethod(state); !ok || got != want {
			t.Errorf("logindSleepMethod(%q) = %q, %v; want %s", state, got, ok, want)
		}
	}
	if _, ok := logindSleepMethod("freeze"); ok {
		t.Error("freeze has no login1 method")
	}
}
