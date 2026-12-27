package main

import "github.com/sunlightlinux/slinit/internal/logindpower"

// Never the machine's own login manager: the tests run as a user, and a
// reboot asked of the real one may be granted. This holds for the test
// binary run as slinitctl too (TestMainHelper). A test that wants a login
// manager gives its own (logindpower.Use).
func init() { logindpower.NoBus() }
