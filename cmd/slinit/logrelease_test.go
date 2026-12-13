package main

import (
	"testing"

	"golang.org/x/sys/unix"
)

// The catch-all log in its default place, on /run's tmpfs, is not let go
// of at shutdown: /run stays mounted. Anything on the root file system
// is.
func TestOnKeptRun(t *testing.T) {
	var run, root unix.Stat_t
	if unix.Stat("/run", &run) != nil || unix.Stat("/", &root) != nil || run.Dev == root.Dev {
		t.Skip("/run is not a file system of its own here")
	}
	if !onKeptRun(uint64(run.Dev)) {
		t.Error("a file on /run's file system would be released")
	}
	if onKeptRun(uint64(root.Dev)) {
		t.Error("a file on the root file system would be kept open")
	}
}
