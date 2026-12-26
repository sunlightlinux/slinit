package journalbin

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

func lookFile(t testing.TB, n int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "x.journal")
	w, err := NewWriter(path, testBootID, testMachineID)
	if err != nil {
		t.Fatal(err)
	}
	rnd := rand.New(rand.NewSource(1))
	for i := range n {
		u := fmt.Sprintf("svc%d", rnd.Intn(9))
		e := &journal.Event{Ts: int64(i+1) * 1e6, Mts: int64(i+1) * 1e6, Unit: u, SyslogIdentifier: u, Comm: u, Pid: 1 + rnd.Intn(5),
			Msg: fmt.Sprintf("message %d", i), Prio: journal.Priority(rnd.Intn(8)), Hostname: "h", Transport: journal.TransportStdout,
			Fields: map[string]string{"FREE": itoa(rnd.Intn(3))}}
		if i%50 == 0 {
			e.Msg = strings.Repeat("long ", 100) // one the reader shares
		}
		if _, err := w.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

var lookFilters = []journal.QueryFilter{
	{MinPriority: 3},
	{MinPriority: 7, PriorityFrom: 6},
	{MinPriority: -1, Units: []string{"svc3"}},
	{MinPriority: -1, Units: []string{"nobody"}},
	{MinPriority: -1, Identifiers: []string{"svc[12]"}},
	{MinPriority: -1, GrepPattern: "7$"},
	{MinPriority: -1, GrepPattern: "long"},
	{MinPriority: -1, Matches: [][]string{{"FREE=1", "_PID=2"}, {"_SEQNUM=17"}}},
	{MinPriority: 2, Units: []string{"svc1"}, GrepPattern: "message"},
	{MinPriority: 4, BootID: testBootID},
}

// A Look gives the entries, and the error, that reading each one and asking
// Match gives, also in a file with a damaged byte somewhere.
func TestIterLookedAgreesWithMatch(t *testing.T) {
	path := lookFile(t, 1200)
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rnd := rand.New(rand.NewSource(2))
	bad := filepath.Join(t.TempDir(), "bad.journal")
	errs, found := 0, 0
	for round := range 60 {
		file := path
		if round >= len(lookFilters) {
			file = bad
			b := slices.Clone(whole)
			// Of the objects' fixed parts, now and then: most bytes are text.
			b[HeaderSize+rnd.Intn(len(b)-HeaderSize)&^7] ^= byte(1 + rnd.Intn(255))
			if err := os.WriteFile(bad, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		q := lookFilters[round%len(lookFilters)]
		read := func(look *Look) (msgs []string, errText string) {
			r, err := OpenReader(file)
			if err != nil {
				return nil, err.Error()
			}
			defer r.Close()
			if err := r.IterLooked(nil, look, func(k EntryInfo, e *journal.Event) bool {
				if k.Ts != e.Ts || k.Mts != e.Mts || k.BootID != e.BootID || k.Offset == 0 {
					t.Errorf("told %+v of %+v", k, e)
				}
				if q.Match(e) {
					msgs = append(msgs, e.Msg)
				} else if look != nil {
					t.Errorf("filter %+v: %+v came through", q, e)
				}
				return true
			}); err != nil {
				errText = err.Error()
			}
			return msgs, errText
		}
		want, wantErr := read(nil)
		got, gotErr := read(&Look{Fields: q.FieldsUsed(), Match: q.Match})
		if !slices.Equal(got, want) || gotErr != wantErr {
			t.Errorf("round %d, filter %+v: %d entries, %q; reading all %d, %q", round, q, len(got), gotErr, len(want), wantErr)
		}
		found += len(want)
		if wantErr != "" {
			errs++
		}
	}
	if errs < 5 || found < 2000 {
		t.Errorf("%d damaged files, %d entries: too few to tell", errs, found)
	}
}
