package main

import (
	"reflect"
	"testing"
)

// --facility keeps the entries of the facilities named, as journalctl's
// SYSLOG_FACILITY= matches do: ORed with each other and ANDed with the
// other matches. It was accepted with a warning and ignored.
func TestFacilityOptionMatches(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want [][]string
	}{
		{[]string{"--facility=auth,authpriv"}, [][]string{{"SYSLOG_FACILITY=4", "SYSLOG_FACILITY=10"}}},
		{[]string{"--facility", "kern"}, [][]string{{"SYSLOG_FACILITY=0"}}},
		{[]string{"--facility=auth", "_PID=1", "+", "_PID=2"},
			[][]string{{"_PID=1", "SYSLOG_FACILITY=4"}, {"_PID=2", "SYSLOG_FACILITY=4"}}},
	} {
		opts, err := parseArgs(tc.args)
		if err != nil {
			t.Errorf("parseArgs(%q): %v", tc.args, err)
			continue
		}
		if got := buildRequest(opts).Matches; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseArgs(%q): matches %q, want %q", tc.args, got, tc.want)
		}
	}
}
