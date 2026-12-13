// Package crashguardtest stands, in the tests of crashguard, for a
// package that serves clients.
package crashguardtest

import (
	"sort"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/crashguard/crashguardtest/other"
)

// Serve runs one "connection" on a goroutine of its own, the way a
// server does: Serving deferred around the request handling. The
// channel is closed when the goroutine has come back from it.
//
// what is where the handler panics: "own" in this package's code,
// "runtime" in a run-time check of it, "sort" in a callback of this
// package that the standard library calls, "other" under a call into
// another package of the module, "deep" 200 frames down a recursion
// there, "generic" under a generic function of it.
func Serve(what string, sane func() bool) (returned chan struct{}) {
	returned = make(chan struct{})
	go func() {
		handle(what, sane)
		close(returned)
	}()
	return returned
}

func handle(what string, sane func() bool) {
	defer crashguard.Serving("a test connection", sane)()
	switch what {
	case "own":
		panic("own")
	case "runtime":
		var m map[string]int
		m["x"] = 1
	case "sort":
		v := []int{3, 2, 1}
		sort.Slice(v, func(i, j int) bool { panic("in a sort callback") })
	case "other":
		other.Call(func() { panic("under another package") })
	case "deep":
		other.Deep(200, func() { panic("deep under another package") })
	case "generic":
		other.Gen(1, func() { panic("under a generic function") })
	}
}
