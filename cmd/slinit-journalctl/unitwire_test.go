package main

import (
	"reflect"
	"strings"
	"testing"
)

// -u sshd.service reaches the server as both names, so a PID 1 older
// than 4.18.0, which compares unit names exactly, finds slinit's
// "sshd"; a glob goes as it is. The client refuses what the server
// would: too many names, a name too long, a pattern that does not parse.
func TestUnitNamesOnTheWire(t *testing.T) {
	opts, err := parseArgs([]string{"-u", "sshd.service", "-u", "getty@*.service", "-u", "cron"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"sshd.service", "sshd", "getty@*.service", "cron"}
	if got := buildRequest(opts).Units; !reflect.DeepEqual(got, want) {
		t.Errorf("units %q, want %q", got, want)
	}
	var many []string
	for i := 0; i < 65; i++ {
		many = append(many, "-u", "x")
	}
	for _, args := range [][]string{many, {"-u", strings.Repeat("a", 300)}, {"-u", "getty@[tty"}} {
		if _, err := parseArgs(args); err == nil {
			t.Errorf("parseArgs(%.60q) accepted", args)
		}
	}
}
