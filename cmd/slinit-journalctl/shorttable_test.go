package main

import (
	"reflect"
	"strings"
	"testing"
)

// splitShortOptions reads bundles by its own tables of which letters
// take an argument; this holds the tables to what parseArgs does with
// each letter alone, so the two cannot drift: every letter parseArgs
// takes is in exactly one table, a no-argument letter leaves the next
// word alone, an argument letter needs and takes the next word, and an
// optional-argument letter takes its argument attached.
func TestShortOptionTablesMatchParser(t *testing.T) {
	value := map[byte]string{'o': "cat", 'p': "3", 'S': "now"}
	match := [][]string{{"FOO=bar"}}
	for c := byte('A'); c <= 'z'; c++ {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			continue
		}
		l := string(c)
		opt := "-" + l
		inTables := 0
		for _, tab := range []string{shortNoArg, shortArg, shortOptionalArg} {
			if strings.Contains(tab, l) {
				inTables++
			}
		}
		_, err := parseArgs([]string{opt, "x"})
		known := err == nil || !strings.Contains(err.Error(), "unknown argument")
		if known != (inTables == 1) || inTables > 1 {
			t.Errorf("%s: parser knows it %v, in %d tables", opt, known, inTables)
			continue
		}
		switch {
		case strings.Contains(shortNoArg, l):
			if c == 'h' {
				continue // help stops the parse
			}
			opts, err := parseArgs([]string{opt, "FOO=bar"})
			if err != nil || !reflect.DeepEqual(opts.matches, match) {
				t.Errorf("%s FOO=bar: %v, matches %q; a no-argument option took the word", opt, err, opts.matches)
			}
		case strings.Contains(shortArg, l):
			if _, err := parseArgs([]string{opt}); err == nil {
				t.Errorf("%s alone accepted; it takes an argument", opt)
			}
			v := value[c]
			if v == "" {
				v = "x"
			}
			opts, err := parseArgs([]string{opt, v, "FOO=bar"})
			if err != nil || !reflect.DeepEqual(opts.matches, match) {
				t.Errorf("%s %s FOO=bar: %v, matches %q", opt, v, err, opts.matches)
			}
			if _, err := parseArgs([]string{opt + v}); err != nil {
				t.Errorf("%s%s: %v", opt, v, err)
			}
		case strings.Contains(shortOptionalArg, l):
			if _, err := parseArgs([]string{opt}); err != nil {
				t.Errorf("%s alone: %v; its argument is optional", opt, err)
			}
			if _, err := parseArgs([]string{opt + "1"}); err != nil {
				t.Errorf("%s1: %v", opt, err)
			}
		}
	}
}
