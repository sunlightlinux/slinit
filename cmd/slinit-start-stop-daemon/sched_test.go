package main

import "testing"

func TestParseSchedPolicy(t *testing.T) {
	cases := []struct {
		in   string
		want uint32
		ok   bool
	}{
		{"other", schedOther, true},
		{"normal", schedOther, true},
		{"fifo", schedFIFO, true},
		{"rr", schedRR, true},
		{"batch", schedBatch, true},
		{"idle", schedIdle, true},
		{"FIFO", schedFIFO, true},
		{"  rr  ", schedRR, true},
		{"0", schedOther, true},
		{"1", schedFIFO, true},
		{"2", schedRR, true},
		{"3", schedBatch, true},
		{"5", schedIdle, true},
		{"4", 0, false},
		{"6", 0, false},
		{"-1", 0, false},
		{"", 0, false},
		{"deadline", 0, false},
		{"nope", 0, false},
	}
	for _, tc := range cases {
		got, err := parseSchedPolicy(tc.in)
		if (err == nil) != tc.ok {
			t.Errorf("parseSchedPolicy(%q) err=%v, want ok=%v", tc.in, err, tc.ok)
			continue
		}
		if tc.ok && got != tc.want {
			t.Errorf("parseSchedPolicy(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

// TestUnknownSchedulerStartsNothing: the name was looked at once the
// daemon ran: --start failed and left it running.
func TestUnknownSchedulerStartsNothing(t *testing.T) {
	if _, _, err := parseArgs([]string{"-S", "-x", "/bin/true", "--scheduler", "bogus"}); err == nil {
		t.Error("--scheduler bogus was accepted")
	}
	if opts, _, err := parseArgs([]string{"-S", "-x", "/bin/true", "--scheduler", "batch"}); err != nil || opts.Scheduler != "batch" {
		t.Errorf("--scheduler batch: %q, %v", opts.Scheduler, err)
	}
}

func TestSchedPriority(t *testing.T) {
	for _, tc := range []struct {
		policy uint32
		given  int
		want   uint32
	}{{schedFIFO, 0, 1}, {schedRR, 0, 1}, {schedRR, 30, 30}, {schedBatch, 0, 0}} {
		if got := schedPriority(tc.policy, tc.given); got != tc.want {
			t.Errorf("policy %d, priority %d: %d, want %d", tc.policy, tc.given, got, tc.want)
		}
	}
}
