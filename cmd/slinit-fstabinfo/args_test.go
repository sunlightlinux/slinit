package main

import "testing"

// --fstype= has an empty value of its own; the next word is a mountpoint.
func TestEmptyAttachedValueDoesNotTakeNextWord(t *testing.T) {
	opts, err := parseArgs([]string{"--fstype=", "/"})
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.files) != 1 || opts.files[0] != "/" {
		t.Errorf("files = %v, want [/]", opts.files)
	}
	if _, err := parseArgs([]string{"--file="}); err != nil {
		t.Errorf("--file= : %v", err)
	}
}

// -qb is -q and -b, as with getopt; the second flag was dropped.
func TestShortFlagCluster(t *testing.T) {
	opts, err := parseArgs([]string{"-qb"})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.quiet || opts.mode != outputBlockDev {
		t.Errorf("-qb: quiet=%v mode=%v, want both set", opts.quiet, opts.mode)
	}
	if _, err := parseArgs([]string{"-qx"}); err == nil {
		t.Error("-qx: unknown flag accepted")
	}
}
