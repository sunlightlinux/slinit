// Package other stands, in the tests of crashguard, for a package of the
// module that the serving code calls into.
package other

// Call calls f.
func Call(f func()) { f() }
