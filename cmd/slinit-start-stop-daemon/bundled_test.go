package main

import "testing"

// getopt_long (which OpenRC's and Debian's start-stop-daemon use) lets
// boolean short options be bundled: "-Sq", "-Kqo", "-bm". parseArgs
// treats everything after the first two characters of a short option as
// that option's attached value, so for a flag without a value the rest
// is silently dropped.
func TestParseArgsBundledShortFlags(t *testing.T) {
	opts, _, err := parseArgs([]string{"-Sq", "-x", "/bin/true"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if opts.Mode != "start" {
		t.Errorf("-Sq: mode=%q, want start", opts.Mode)
	}
	if !opts.Quiet {
		t.Errorf("-Sq: quiet not set (second bundled flag dropped)")
	}

	opts, _, err = parseArgs([]string{"-Ko", "-p", "/run/x.pid"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if opts.Mode != "stop" || !opts.OKnodo {
		t.Errorf("-Ko: mode=%q oknodo=%v, want stop/true", opts.Mode, opts.OKnodo)
	}

	opts, _, err = parseArgs([]string{"-qS", "-x", "/bin/true"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if opts.Mode != "start" {
		t.Errorf("-qS: mode=%q, want start (S dropped)", opts.Mode)
	}
}
