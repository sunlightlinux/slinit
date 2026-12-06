package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A path match is checked and read through one descriptor: a file
// swapped for a FIFO after the path was resolved is refused, where
// reading it by name again blocked root's journalctl in open(2) for
// as long as no writer came.
func TestPathMatchSwappedForFIFO(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tool")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := pathRaceHook
	t.Cleanup(func() { pathRaceHook = old })
	pathRaceHook = func(string) {
		os.Remove(p)
		if err := syscall.Mkfifo(p, 0o755); err != nil {
			t.Error(err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := pathMatches(p)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "neither a device node nor executable") {
			t.Errorf("FIFO swapped in: %v", err)
		}
	case <-time.After(3 * time.Second):
		// Unblock the open so the goroutine ends.
		if f, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		t.Fatal("pathMatches blocked opening a FIFO swapped in for the file")
	}
}

// A symlink swapped in for the resolved file is not followed.
func TestPathMatchSwappedForSymlink(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tool")
	other := filepath.Join(dir, "other")
	for _, f := range []string{p, other} {
		if err := os.WriteFile(f, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := pathRaceHook
	t.Cleanup(func() { pathRaceHook = old })
	pathRaceHook = func(string) {
		os.Remove(p)
		os.Symlink(other, p)
	}
	if terms, err := pathMatches(p); err == nil {
		t.Errorf("followed a symlink swapped in: %q", terms)
	}
}
