//go:build paniconce

package crashguard

import "os"

// TestPoint panics when the environment variable SLINIT_PANIC_AT names
// it. Compiled only with -tags paniconce (see cmd/slinit/panictest_on.go),
// for the tests that show where a panic on each class of goroutine ends
// up; a production build has an empty function here.
func TestPoint(name string) {
	if os.Getenv("SLINIT_PANIC_AT") == name {
		panic("test point " + name + ": intentional test panic (SLINIT_PANIC_AT)")
	}
}
