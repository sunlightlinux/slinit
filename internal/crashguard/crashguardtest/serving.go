// Package crashguardtest stands, in the tests of crashguard, for a
// package that serves clients.
package crashguardtest

import (
	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/crashguard/crashguardtest/other"
)

// Serve runs one "connection" on a goroutine of its own, the way a
// server does: RecoverServing deferred around the request handling. The
// channel is closed when the goroutine has come back from it.
//
// what is where the handler panics: "own" in this package's code,
// "runtime" in a run-time check of it, "other" under a call into another
// package of the module.
func Serve(what string, sane func() bool) (returned chan struct{}) {
	returned = make(chan struct{})
	go func() {
		handle(what, sane)
		close(returned)
	}()
	return returned
}

func handle(what string, sane func() bool) {
	defer crashguard.RecoverServing("a test connection", sane)
	switch what {
	case "own":
		panic("own")
	case "runtime":
		var m map[string]int
		m["x"] = 1
	case "other":
		other.Call(func() { panic("under another package") })
	}
}
