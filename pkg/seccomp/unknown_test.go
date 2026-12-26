//go:build linux

package seccomp

import (
	"testing"

	"golang.org/x/sys/unix"
)

// A call too new for the table gets ENOSYS from an allow-list, as from a
// kernel without it, so the C library falls back; every call the table
// has gets the filter's action, and a deny-list or a filter that only
// logs leaves the unknown one alone.
func TestUnknownSyscallGetsENOSYS(t *testing.T) {
	compile := func(items []string, def Action) []unix.SockFilter {
		t.Helper()
		f, err := Build(items, ModeAllow, nil, def, nil)
		if err != nil {
			t.Fatal(err)
		}
		prog, err := Compile(f)
		if err != nil {
			t.Fatal(err)
		}
		return prog
	}
	known := map[int]bool{}
	last := 0
	for _, c := range native.calls {
		known[c.nr] = true
		last = max(last, c.nr)
	}
	for _, def := range []Action{ActionKill, ErrnoAction(unix.EPERM)} {
		prog := compile([]string{"read"}, def)
		allowed := map[int]bool{}
		f, _ := Build([]string{"read"}, ModeAllow, nil, def, nil)
		for _, n := range f.SortedSyscallNumbers() {
			allowed[n] = true
		}
		for nr := 0; nr < last+50; nr++ {
			want := def
			switch {
			case allowed[nr]:
				want = ActionAllow
			case !known[nr]:
				want = ErrnoAction(unix.ENOSYS)
			}
			if got := runBPF(t, prog, nr); got != want {
				t.Fatalf("default %#x, syscall %d: %#x, want %#x", def, nr, got, want)
			}
		}
	}
	if got := runBPF(t, compile([]string{"~mount"}, ActionKill), last+1); got != ActionAllow {
		t.Errorf("deny-list, unknown call: %#x, want it allowed", got)
	}
	if got := runBPF(t, compile([]string{"read"}, ActionLog), last+1); got != ActionLog {
		t.Errorf("log filter, unknown call: %#x, want it logged", got)
	}
}
