// Package other stands, in the tests of crashguard, for a package of the
// module that the serving code calls into.
package other

// Call calls f.
func Call(f func()) { f() }

// Deep calls f at the bottom of n frames of this package.
//
//go:noinline
func Deep(n int, f func()) int {
	if n == 0 {
		f()
		return 0
	}
	return Deep(n-1, f) + 1
}

// Gen is a generic function that calls f.
//
//go:noinline
func Gen[T any](v T, f func()) T { f(); return v }
