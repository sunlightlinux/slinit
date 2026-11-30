package main

import "testing"

// What session-status shows of the limits slinit-logind wrote: the
// kernel's own values, defaults left out.
func TestFormatLimits(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"a new cgroup", map[string]string{"memory.max": "max", "pids.max": "max", "cpu.weight": "100",
			"cpu.idle": "0", "io.weight": "default 100"}, ""},
		{"no controllers", map[string]string{}, ""},
		{"everything", map[string]string{"memory.max": "209715200", "pids.max": "50", "cpu.weight": "20",
			"io.weight": "default 300\n8:0 200"}, "memory 200M, tasks 50, cpu weight 20, io weight 300"},
		{"idle wins over the weight", map[string]string{"cpu.idle": "1", "cpu.weight": "100"}, "cpu idle"},
		{"a share of RAM, not a round number", map[string]string{"memory.max": "4194300"}, "memory 4194300"},
	} {
		got := formatLimits(func(n string) string { return c.files[n] })
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[uint64]string{
		0: "0", 1023: "1023", 1024: "1K", 200 << 20: "200M", 1536 << 20: "1536M", 2 << 30: "2G", 1 << 40: "1T",
	} {
		if got := formatBytes(n); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
