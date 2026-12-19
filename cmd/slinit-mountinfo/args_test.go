package main

import "testing"

// --node-regex= has an empty value of its own; the next word is a
// mountpoint, not the regex.
func TestEmptyAttachedValueDoesNotTakeNextWord(t *testing.T) {
	opts, err := parseArgs([]string{"--node-regex=", "/"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.nodeRe == nil || opts.nodeRe.String() != "" {
		t.Errorf("nodeRe = %v, want the empty regex", opts.nodeRe)
	}
	if len(opts.mountpoints) != 1 {
		t.Errorf("mountpoints = %v, want one", opts.mountpoints)
	}
	// And at the end of the line it is a value, not a missing one.
	if _, err := parseArgs([]string{"--fstype-regex="}); err != nil {
		t.Errorf("--fstype-regex= : %v", err)
	}
}

// -qi is -q and -i, as with getopt; the second flag was dropped.
func TestShortFlagCluster(t *testing.T) {
	opts, err := parseArgs([]string{"-qi"})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.quiet || opts.field != fieldOptions {
		t.Errorf("-qi: quiet=%v field=%v, want both set", opts.quiet, opts.field)
	}
	// A cluster ending in an option with a value takes the next word.
	opts, err = parseArgs([]string{"-qf", "ext4"})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.quiet || opts.fstypeRe == nil || opts.fstypeRe.String() != "ext4" {
		t.Errorf("-qf ext4: quiet=%v fstypeRe=%v", opts.quiet, opts.fstypeRe)
	}
	if _, err := parseArgs([]string{"-qx"}); err == nil {
		t.Error("-qx: unknown flag accepted")
	}
}
