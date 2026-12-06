package journal

import (
	"strconv"
	"testing"
)

// BenchmarkMatchNumericGroups: one query of 256 "+"-separated _PID
// groups over a full default ring, as a client may send PID 1.
func BenchmarkMatchNumericGroups(b *testing.B) {
	buf := NewEventBuffer(DefaultBufferCap)
	for i := 0; i < DefaultBufferCap; i++ {
		buf.Push(&Event{Ts: int64(i + 1), Msg: "m", Pid: 1000 + i, Uid: 1000, Gid: 100, Comm: "c"})
	}
	groups := make([][]string, MaxMatchTerms)
	for i := range groups {
		groups[i] = []string{"_PID=" + strconv.Itoa(90000+i)}
	}
	f := QueryFilter{MinPriority: -1, Matches: groups}
	if err := f.CompileMatches(); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Query(f, 0)
	}
}

// Numeric terms are compared as numbers, without building the decimal
// form per event, and only the form export prints matches.
func TestNumericMatchNoAllocs(t *testing.T) {
	e := &Event{Ts: 1, Pid: 7, Uid: 1000, Gid: 100}
	for _, tc := range []struct {
		term string
		want bool
	}{
		{"_PID=7", true}, {"_PID=007", false}, {"_PID=+7", false}, {"_PID=7 ", false},
		{"_PID=0", false}, {"_PID=-7", false}, {"_PID=99999999999999999999", false},
		{"_UID=1000", true}, {"_GID=100", true}, {"_GID=1000", false},
	} {
		f := QueryFilter{MinPriority: -1, Matches: [][]string{{tc.term}}}
		if err := f.CompileMatches(); err != nil {
			t.Fatal(err)
		}
		if got := f.Match(e); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.term, got, tc.want)
		}
	}
	f := QueryFilter{MinPriority: -1, Matches: [][]string{{"_PID=8"}, {"_UID=1"}, {"_GID=2"}}}
	if err := f.CompileMatches(); err != nil {
		t.Fatal(err)
	}
	if n := testing.AllocsPerRun(100, func() { f.Match(e) }); n != 0 {
		t.Errorf("Match allocated %v times per event", n)
	}
}
