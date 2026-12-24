package journalbin

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

func knownEvent(i, services int) *journal.Event {
	return &journal.Event{Ts: int64(i+1) * 1e6, Mts: int64(i+1) * 1e6, Prio: journal.PriorityInfo,
		Transport: journal.TransportStdout, Unit: fmt.Sprintf("svc-%d", i%services), Pid: 1, Comm: "slinit",
		Exe: "/usr/bin/slinit", Cmdline: "/sbin/init", Msg: fmt.Sprintf("message %d", i)}
}

// threadReads is how many read system calls this thread has made.
func threadReads(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile("/proc/thread-self/io")
	if err != nil {
		t.Skip(err)
	}
	m := regexp.MustCompile("syscr: ([0-9]+)").FindSubmatch(b)
	if m == nil {
		t.Skipf("no syscr in %q", b)
	}
	n, _ := strconv.Atoi(string(m[1]))
	return n
}

// Each field of each entry had the hash table and the DATA objects of its
// chain read, also the ones all entries share: a third of slinit-journald's
// time on a busy system.
func TestAppendDoesNotReadSharedFieldsAgain(t *testing.T) {
	w, err := NewWriter(filepath.Join(t.TempDir(), "a.journal"), testBootID, testMachineID)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	appendN := func(from, n int) {
		for i := from; i < from+n; i++ {
			if _, err := w.Append(knownEvent(i, 10)); err != nil {
				t.Fatal(err)
			}
		}
	}
	appendN(0, 100)
	before := threadReads(t)
	appendN(100, 400)
	if per := float64(threadReads(t)-before) / 400; per > 6 {
		t.Errorf("%.1f reads for each entry, want those for its message", per)
	}
}

// What is remembered changes nothing in the file, also when it is more
// than is kept.
func TestKnownDataGivesTheSameFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, forget bool) []byte {
		p := filepath.Join(dir, name)
		w, err := NewWriter(p, testBootID, testMachineID)
		if err != nil {
			t.Fatal(err)
		}
		w.header.FileID, w.header.SeqnumID = [16]byte{1}, [16]byte{2} // random
		for i := range 8000 {
			if forget {
				w.known, w.knownOld = nil, nil
			}
			if _, err := w.Append(knownEvent(i, 1+i/3)); err != nil {
				t.Fatal(err)
			}
			if n := len(w.known) + len(w.knownOld); n > 2*maxKnown {
				t.Fatalf("%d remembered", n)
			}
		}
		if !forget && w.knownOld == nil {
			t.Error("the test does not fill what is remembered")
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	a, b := write("a", false), write("b", true)
	if len(a) != len(b) {
		t.Fatalf("%d and %d bytes", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("the files differ from %d on", i)
		}
	}
}
