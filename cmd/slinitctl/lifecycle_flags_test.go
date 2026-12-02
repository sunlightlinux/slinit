package main

import (
	"slices"
	"testing"
)

// A lifecycle flag after the verb used to be taken as the service name:
// `slinitctl start --no-wait foo` asked for a service called --no-wait.
func TestStripLifecycleFlags(t *testing.T) {
	rest, nw, pin, force, ign := stripLifecycleFlags([]string{"--no-wait", "a", "-f", "b", "--pin", "--ignore-unstarted"})
	if !slices.Equal(rest, []string{"a", "b"}) {
		t.Errorf("rest = %q, want [a b]", rest)
	}
	if !nw || !pin || !force || !ign {
		t.Errorf("flags = %v %v %v %v, want all set", nw, pin, force, ign)
	}
	rest, nw, pin, force, ign = stripLifecycleFlags([]string{"a"})
	if !slices.Equal(rest, []string{"a"}) || nw || pin || force || ign {
		t.Errorf("plain name: rest=%q flags=%v %v %v %v", rest, nw, pin, force, ign)
	}
}

// The flags are not counted as the service name, so a lone flag is still
// "Service name required" before any daemon is contacted.
func TestLifecycleArity(t *testing.T) {
	for verb := range lifecycleVerbs {
		if msg := arityError(verb, []string{"--no-wait"}); msg == "" {
			t.Errorf("%s --no-wait: no usage error", verb)
		}
		if msg := arityError(verb, []string{"--no-wait", "a", "b"}); msg != "" {
			t.Errorf("%s --no-wait a b: %q", verb, msg)
		}
	}
}
