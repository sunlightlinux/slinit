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
// there, "generic" under a generic function of it, "buried" in this
// package again, 300 of its own frames above the one call into another.
func Serve(what string) (returned chan struct{}) {
	returned = make(chan struct{})
	go func() {
		handle(what)
		close(returned)
	}()
	return returned
}

func handle(what string) {
	defer crashguard.Serving("a test connection")()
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
	case "buried":
		other.Call(func() { own(300, func() { panic("far above another package") }) })
	}
}

// own calls f at the bottom of n frames of this package.
//
//go:noinline
func own(n int, f func()) int {
	if n == 0 {
		f()
		return 0
	}
	return own(n-1, f) + 1
}
