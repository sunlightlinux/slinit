package main

import (
	"reflect"
	"testing"
)

// journalctl's short options bundle, as getopt's do: "-xe", "-fu UNIT",
// "-xeu UNIT", and an option's argument may follow its letter in the
// same word ("-ocat", "-tsshd", "-p3"). These are among the commonest
// journalctl command lines, and each was refused as an unknown argument.
func TestBundledShortOptions(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		check func(options) bool
	}{
		{[]string{"-xe"}, func(o options) bool { return o.catalog && o.pagerEnd }},
		{[]string{"-fu", "nginx"}, func(o options) bool {
			return o.follow && reflect.DeepEqual(o.units, []string{"nginx"})
		}},
		{[]string{"-xeu", "nginx"}, func(o options) bool {
			return o.catalog && o.pagerEnd && reflect.DeepEqual(o.units, []string{"nginx"})
		}},
		{[]string{"-ocat"}, func(o options) bool { return o.format == fmtCat }},
		{[]string{"-ojson"}, func(o options) bool { return o.format == fmtJSON }},
		{[]string{"-tsshd", "-Tcron"}, func(o options) bool {
			return reflect.DeepEqual(o.identifiers, []string{"sshd"}) &&
				reflect.DeepEqual(o.excludeIdentifiers, []string{"cron"})
		}},
		{[]string{"-unginx"}, func(o options) bool { return reflect.DeepEqual(o.units, []string{"nginx"}) }},
		{[]string{"-p3"}, func(o options) bool { return o.prioritySet && o.priority == 3 }},
		{[]string{"-rn", "5"}, func(o options) bool { return o.reverse && o.limit == 5 }},
		{[]string{"-rn5"}, func(o options) bool { return o.reverse && o.limit == 5 }},
		{[]string{"-qn"}, func(o options) bool { return o.quiet && o.limit == 10 }},
		{[]string{"-kb"}, func(o options) bool { return o.kernelOnly && o.bootSet && o.bootID == "" }},
		{[]string{"-kb-1"}, func(o options) bool { return o.kernelOnly && o.bootSet && o.bootID == "-1" }},
		{[]string{"-kb", "-1"}, func(o options) bool { return o.kernelOnly && o.bootSet && o.bootID == "-1" }},
		{[]string{"-ag", "fail"}, func(o options) bool { return o.allFields && o.grep == "fail" }},
		{[]string{"-NW"}, func(o options) bool { return o.fieldsList && o.noHostname }},
		{[]string{"-mlq"}, func(o options) bool { return o.merge && o.fullFlag && o.quiet }},
		{[]string{"-Dx", "-fx"}, func(o options) bool { return o.directory == "x" && o.follow && o.catalog }},
	} {
		opts, err := parseArgs(tc.args)
		if err != nil {
			t.Errorf("parseArgs(%q): %v", tc.args, err)
			continue
		}
		if !tc.check(opts) {
			t.Errorf("parseArgs(%q) = %+v", tc.args, opts)
		}
	}
	// A letter that is no option of journalctl's is still refused, and
	// an option missing its argument still says so.
	for _, args := range [][]string{{"-xz"}, {"-xu"}, {"-fv"}} {
		if _, err := parseArgs(args); err == nil {
			t.Errorf("parseArgs(%q) succeeded", args)
		}
	}
}
