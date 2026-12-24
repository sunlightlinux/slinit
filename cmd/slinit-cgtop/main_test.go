package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestCountLines(t *testing.T) {
	dir := t.TempDir()
	// Non-empty and blank lines mixed; only non-blank should count.
	path := filepath.Join(dir, "procs")
	if err := os.WriteFile(path, []byte("101\n\n202\n303\n\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := countLines(path); got != 3 {
		t.Errorf("countLines: got %d, want 3", got)
	}
	if got := countLines(filepath.Join(dir, "missing")); got != 0 {
		t.Errorf("countLines(missing): got %d, want 0", got)
	}
}

func TestReadKVAndUint(t *testing.T) {
	dir := t.TempDir()

	statPath := filepath.Join(dir, "cpu.stat")
	os.WriteFile(statPath, []byte("usage_usec 123456\nuser_usec 100000\n"), 0644)
	if got := readKV(statPath, "usage_usec"); got != 123456 {
		t.Errorf("readKV usage_usec: got %d, want 123456", got)
	}
	if got := readKV(statPath, "nonexistent"); got != 0 {
		t.Errorf("readKV nonexistent: got %d, want 0", got)
	}

	memPath := filepath.Join(dir, "memory.current")
	os.WriteFile(memPath, []byte("987654321\n"), 0644)
	if got := readUint(memPath); got != 987654321 {
		t.Errorf("readUint: got %d, want 987654321", got)
	}

	// "max" — unbounded cgroups collapse to 0 for display.
	maxPath := filepath.Join(dir, "memory.max")
	os.WriteFile(maxPath, []byte("max\n"), 0644)
	if got := readUint(maxPath); got != 0 {
		t.Errorf("readUint(max): got %d, want 0", got)
	}
}

func TestReadIOStat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "io.stat")
	// Two devices; sum should be per-column.
	os.WriteFile(path, []byte(
		"8:0 rbytes=1000 wbytes=2000 rios=1 wios=1\n"+
			"8:16 rbytes=500 wbytes=750 rios=1 wios=1\n"), 0644)
	rb, wb := readIOStat(path)
	if rb != 1500 || wb != 2750 {
		t.Errorf("readIOStat: got (%d, %d), want (1500, 2750)", rb, wb)
	}
}

// TestDiffRateComputation walks the diff() rate formula for CPU% and
// IO bytes/s. Uses a synthesised sample pair so the numbers are
// deterministic regardless of host activity.
func TestDiffRateComputation(t *testing.T) {
	prev := map[string]sample{
		"a": {path: "a", cpuUsageUS: 1_000_000, ioRead: 100, ioWrite: 200},
	}
	curr := map[string]sample{
		// After 1s of wall-clock: consumed 500ms of CPU-time on one
		// core (500_000us delta), 1KiB read, 2KiB written.
		"a": {path: "a", tasks: 1, cpuUsageUS: 1_500_000, ioRead: 1124, ioWrite: 2248, memCurrent: 4096},
	}
	rows := diff(prev, curr, time.Second, false)
	if len(rows) != 1 {
		t.Fatalf("diff: got %d rows, want 1", len(rows))
	}
	got := rows[0]
	if got.cpuPct < 49.9 || got.cpuPct > 50.1 {
		t.Errorf("cpuPct: got %f, want ~50.0", got.cpuPct)
	}
	if got.ioReadRate != 1024 {
		t.Errorf("ioReadRate: got %d, want 1024", got.ioReadRate)
	}
	if got.ioWriteRate != 2048 {
		t.Errorf("ioWriteRate: got %d, want 2048", got.ioWriteRate)
	}
	if got.mem != 4096 {
		t.Errorf("mem: got %d, want 4096", got.mem)
	}
}

// TestDiffFiltersIdleCgroups guards the --all-off default: cgroups
// with zero tasks, zero memory, and zero CPU% are omitted.
func TestDiffFiltersIdleCgroups(t *testing.T) {
	prev := map[string]sample{"idle": {path: "idle"}}
	curr := map[string]sample{"idle": {path: "idle"}}
	rows := diff(prev, curr, time.Second, false)
	if len(rows) != 0 {
		t.Errorf("idle cgroup should be filtered out; got %d rows", len(rows))
	}
	rows = diff(prev, curr, time.Second, true) // --all keeps everything
	if len(rows) != 1 {
		t.Errorf("--all should include idle cgroup; got %d rows", len(rows))
	}
}

func TestHumanBytes(t *testing.T) {
	for _, tc := range []struct {
		in   uint64
		want string
	}{
		{0, "-"},
		{512, "512B"},
		{2048, "2.0K"},
		{1024 * 1024, "1.0M"},
		{5 * 1024 * 1024 * 1024, "5.0G"},
	} {
		if got := humanBytes(tc.in); got != tc.want {
			t.Errorf("humanBytes(%d): got %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDepthOf(t *testing.T) {
	for _, tc := range []struct {
		rel  string
		want int
	}{
		{"", 0},
		{"system.slice", 1},
		{"system.slice/nginx.service", 2},
		{"a/b/c/d", 4},
	} {
		if got := depthOf(tc.rel); got != tc.want {
			t.Errorf("depthOf(%q): got %d, want %d", tc.rel, got, tc.want)
		}
	}
}

// Rates are per the measured time between the two reads of a cgroup,
// not the nominal --delay: a scan of a large tree took seconds, and a
// cgroup busy on one core for those 3s showed 300% with --delay=1s.
func TestDiffUsesMeasuredInterval(t *testing.T) {
	t0 := time.Unix(1000, 0)
	prev := map[string]sample{
		"busy": {path: "busy", tasks: 1, cpuUsageUS: 0, ioRead: 0, at: t0},
	}
	curr := map[string]sample{
		"busy": {path: "busy", tasks: 1, cpuUsageUS: 3_000_000, ioRead: 3072, at: t0.Add(3 * time.Second)},
	}
	rows := diff(prev, curr, time.Second, false)
	if len(rows) != 1 {
		t.Fatalf("diff: got %d rows, want 1", len(rows))
	}
	if got := rows[0].cpuPct; got < 99.9 || got > 100.1 {
		t.Errorf("cpuPct over a measured 3s: got %.1f, want 100.0", got)
	}
	if got := rows[0].ioReadRate; got != 1024 {
		t.Errorf("ioReadRate over a measured 3s: got %d, want 1024", got)
	}
}

// takeAll stamps every cgroup with its own read time: in a slow scan
// the first and last cgroups are read seconds apart.
func TestTakeAllTimestampsEachCgroup(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"a", "b"} {
		os.Mkdir(filepath.Join(root, d), 0o755)
		os.WriteFile(filepath.Join(root, d, "cpu.stat"), []byte("usage_usec 5\n"), 0o644)
	}
	prevRoot, prevClock := cgroupRoot, clock
	defer func() { cgroupRoot, clock = prevRoot, prevClock }()
	cgroupRoot = root
	tick := time.Unix(1000, 0)
	clock = func() time.Time { tick = tick.Add(time.Second); return tick }

	got, err := takeAll(3)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[time.Time]bool{}
	for _, p := range []string{"", "a", "b"} {
		s, ok := got[p]
		if !ok || s.at.IsZero() {
			t.Fatalf("cgroup %q: no timestamp (%+v)", p, s)
		}
		seen[s.at] = true
	}
	if len(seen) != 3 {
		t.Errorf("timestamps not per cgroup: %v", seen)
	}
}

func TestDisplayPath(t *testing.T) {
	for in, want := range map[string]string{
		"system.slice/sshd.service":              "system.slice/sshd.service",
		"user.slice/evil\x1b]0;PWNED\x07\x1b[2J": `user.slice/evil\x1b]0;PWNED\x07\x1b[2J`,
		"a\nb\rc\x7f":                            `a\x0ab\x0dc\x7f`,
		"bad\xffutf8":                            `bad\xffutf8`,
		"c1\u009bcsi":                            `c1\xc2\x9bcsi`,
		"bidi\u202eexe":                          `bidi\xe2\x80\xaeexe`,
		`back\slash`:                             `back\\slash`,
		"caf\u00e9 \u6f22":                       "caf\u00e9 \u6f22",
	} {
		if got := displayPath(in); got != want {
			t.Errorf("displayPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// A user-delegated cgroup named with escape sequences must not reach
// the terminal raw.
func TestPrintRowsEscapesNames(t *testing.T) {
	r, w, _ := os.Pipe()
	stdout := os.Stdout
	os.Stdout = w
	printRows([]row{
		{path: "user.slice/evil\x1b]0;PWNED\x07\x1b[2J", tasks: 1},
		{path: strings.Repeat("\u00e9", 60), tasks: 1},
	})
	w.Close()
	os.Stdout = stdout
	out, _ := io.ReadAll(r)
	for _, c := range out {
		if c < 0x20 && c != '\n' || c == 0x7f {
			t.Fatalf("raw control byte %#x in output:\n%q", c, out)
		}
	}
	if !utf8.Valid(out) {
		t.Errorf("truncation split a rune:\n%q", out)
	}
}

// TestSortTiesAreByPath: most cgroups are at 0% CPU, and they came out in
// a different order at every refresh, the rows of the screen jumping.
func TestSortTiesAreByPath(t *testing.T) {
	for _, by := range []string{"cpu", "mem", "tasks", "path"} {
		for try := 0; try < 20; try++ {
			curr := map[string]sample{}
			for _, p := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
				curr[p] = sample{path: p, tasks: 1}
			}
			rows := diff(curr, curr, time.Second, false)
			sortRows(rows, by)
			var got []string
			for _, r := range rows {
				got = append(got, r.path)
			}
			if j := strings.Join(got, ""); j != "abcdefgh" {
				t.Errorf("--sort=%s: equal rows in the order %s", by, j)
				break
			}
		}
	}
}
