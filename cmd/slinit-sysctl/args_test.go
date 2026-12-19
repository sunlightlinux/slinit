package main

import "testing"

func TestParseArgsStrictAndVerbose(t *testing.T) {
	opts, err := parseArgs([]string{"--strict", "--verbose", "a.conf"})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.strict || !opts.verbose {
		t.Errorf("opts=%+v", opts)
	}
	if len(opts.files) != 1 || opts.files[0] != "a.conf" {
		t.Errorf("files=%v", opts.files)
	}
}

func TestParseArgsShortFlags(t *testing.T) {
	opts, err := parseArgs([]string{"-s", "-v"})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.strict || !opts.verbose {
		t.Errorf("opts=%+v", opts)
	}
}

func TestParseArgsRootAttachedAndSpaced(t *testing.T) {
	if opts, err := parseArgs([]string{"--root=/x"}); err != nil || opts.root != "/x" {
		t.Errorf("attached: %+v %v", opts, err)
	}
	if opts, err := parseArgs([]string{"--root", "/y"}); err != nil || opts.root != "/y" {
		t.Errorf("spaced: %+v %v", opts, err)
	}
}

func TestParseArgsUnknownIsError(t *testing.T) {
	if _, err := parseArgs([]string{"--bogus"}); err == nil {
		t.Error("expected error")
	}
}

// --prefix is normalised as keys are: a VLAN's dot survives a slashed
// prefix, /proc/sys is dropped, a dotted prefix swaps.
func TestPrefixNormalised(t *testing.T) {
	for in, want := range map[string]string{
		"/net/ipv4/conf/eth0.100":      "net/ipv4/conf/eth0.100",
		"/proc/sys/net/ipv4/conf/eth0": "net/ipv4/conf/eth0",
		"net.ipv4.conf.eth0/100":       "net/ipv4/conf/eth0.100",
		"net.ipv6.neigh.wlan0":         "net/ipv6/neigh/wlan0",
	} {
		o, err := parseArgs([]string{"--prefix=" + in})
		if err != nil || len(o.prefixes) != 1 || o.prefixes[0] != want {
			t.Errorf("%s: %v %v, want %s", in, o.prefixes, err, want)
		}
	}
}

func TestAnEmptyPrefixDoesNotTakeTheNextArgument(t *testing.T) {
	if opts, err := parseArgs([]string{"--prefix=", "net"}); err == nil {
		t.Errorf("--prefix= took %q", opts.prefixes)
	}
}

func TestParseArgsCatInline(t *testing.T) {
	if o, err := parseArgs([]string{"--cat-config"}); err != nil || !o.catConfig {
		t.Errorf("cat-config: %+v %v", o, err)
	}
	if o, err := parseArgs([]string{"--tldr"}); err != nil || !o.tldr {
		t.Errorf("tldr: %+v %v", o, err)
	}
	if o, err := parseArgs([]string{"--inline", "a=1", "b=2"}); err != nil || !o.inline || len(o.files) != 2 {
		t.Errorf("inline: %+v %v", o, err)
	}
	for _, bad := range [][]string{{"--inline"}, {"--cat-config", "f"}, {"--tldr", "--inline", "a=1"}} {
		if _, err := parseArgs(bad); err == nil {
			t.Errorf("%v: expected an error", bad)
		}
	}
}
