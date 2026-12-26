package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// slinitctl.8 names every command and every option of the command table.
func TestManPageNamesEveryCommandAndOption(t *testing.T) {
	b, err := os.ReadFile("../../doc/man/slinitctl.8.md")
	if err != nil {
		t.Fatal(err)
	}
	page := strings.NewReplacer(`\`, "", "*", "", "`", "").Replace(string(b))
	has := func(w string) bool {
		return regexp.MustCompile(`(^|[^A-Za-z0-9-])` + regexp.QuoteMeta(w) + `($|[^A-Za-z0-9-])`).MatchString(page)
	}
	check := func(verb string, opts []cmdOpt) {
		for _, o := range opts {
			for _, n := range strings.Split(o.names, ", ") {
				n, _, _ = strings.Cut(n, "=")
				if f := strings.Fields(n); len(f) > 0 && !has(f[0]) {
					t.Errorf("%s: option %s is not in slinitctl.8", verb, f[0])
				}
			}
		}
	}
	for verb, a := range commands {
		if !has(verb) {
			t.Errorf("command %s is not in slinitctl.8", verb)
		}
		check(verb, a.opts)
	}
	check("(no effect)", systemctlNoOps)
}
