package main

import "testing"

// getopt lets boolean short options be bundled ("-Sv", "-Kv"). parseArgs
// took everything after the first two characters as an attached value, so
// the rest of the cluster was silently dropped for a flag with no value.
func TestParseArgsBundledShortFlags(t *testing.T) {
	opts, err := parseArgs([]string{"-Sv", "-x", "/bin/true", "svc"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if opts.Mode != "start" || !opts.Verbose {
		t.Errorf("-Sv: mode=%q verbose=%v, want start/true", opts.Mode, opts.Verbose)
	}
	opts, err = parseArgs([]string{"-vK", "svc"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if opts.Mode != "stop" {
		t.Errorf("-vK: mode=%q, want stop", opts.Mode)
	}
}
