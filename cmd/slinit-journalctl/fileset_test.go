package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

const bothBoots = "boot1 msg 0\nboot1 msg 1\nboot1 msg 2\nboot1 msg 3\nboot1 msg 4\n" +
	"boot2 msg 0\nboot2 msg 1\nboot2 msg 2\nboot2 msg 3\nboot2 msg 4\n"

// One damaged file in the journal directory failed every query of it: no
// older boot could be shown, -D printed an error alone, --list-boots
// stopped at it or, when it would not open, left out every boot on disk.
// What can be read is shown now, from that file and the others.
func TestDamagedFileDoesNotHideTheOthers(t *testing.T) {
	for _, format := range []string{"binary", "jsonl"} {
		boot1 := func(t *testing.T) string { return writeTwoBootJournal(t, format)[0] }
		extra := func(name string, data []byte) func(*testing.T) string {
			return func(t *testing.T) string {
				p := filepath.Join(filepath.Dir(boot1(t)), name)
				if err := os.WriteFile(p, data, 0o640); err != nil {
					t.Fatal(err)
				}
				return p
			}
		}
		cases := map[string]struct {
			make func(*testing.T) string // returns a file of the directory
			want string
		}{
			"empty":       {extra("2020-01-01.journal", nil), bothBoots},
			"zeros":       {extra("2020-01-01.journal", make([]byte, 1<<20)), bothBoots},
			"jsonl zeros": {extra("2020-01-01.jsonl", make([]byte, 1<<20)), bothBoots},
			"a newer format": {extra("2020-01-01.journal", func() []byte {
				b, err := os.ReadFile(writeTwoBootJournal(t, "binary")[0])
				if err != nil {
					t.Fatal(err)
				}
				b[12] = 0x80 // an incompat flag this reader does not know
				return b
			}()), bothBoots},
		}
		if format == "binary" {
			// The last entry's end did not reach the disk, nor the
			// array of 8 places (88 bytes) written after it.
			cases["cut short"] = struct {
				make func(*testing.T) string
				want string
			}{func(t *testing.T) string {
				p := boot1(t)
				st, err := os.Stat(p)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Truncate(p, st.Size()-96); err != nil {
					t.Fatal(err)
				}
				return p
			}, strings.Replace(bothBoots, "boot1 msg 4\n", "", 1)}
		}
		for name, c := range cases {
			t.Run(format+"/"+name, func(t *testing.T) {
				dir := filepath.Dir(c.make(t))
				got, err := queryLive(t, "unused", "-q", "-D", dir)
				if err != nil || got != c.want {
					t.Errorf("-D: %q, %v; want %q", got, err, c.want)
				}
				got, err = queryLive(t, "unused", "-q", "-D", dir, "-b", "-1", "-n", "1")
				_, last, _ := strings.Cut(strings.TrimSuffix(c.want[:strings.Index(c.want, "boot2")], "\n"), "msg 2\n")
				last = last[strings.LastIndex(last, "\n")+1:] + "\n"
				if err != nil || got != last {
					t.Errorf("-b -1 -n 1: %q, %v; want %q", got, err, last)
				}
				// The live lists read the same directory.
				systemJournalIn(t, dir)
				currentBootIs(t, testBoot2)
				got, err = queryLive(t, liveBoot2(t), "-q", "--list-boots")
				if err != nil || strings.Count(got, "\n") != 2 || !strings.Contains(got, " -1 "+testBoot1) {
					t.Errorf("--list-boots: %q, %v", got, err)
				}
			})
		}
	}
	// With nothing to show at all it is still an error.
	p := filepath.Join(t.TempDir(), "x.journal")
	if err := os.WriteFile(p, make([]byte, 4096), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := queryLive(t, "unused", "-D", filepath.Dir(p)); err == nil {
		t.Error("-D with only a damaged file: no error")
	}
}

// x.jsonl.gz beside x.jsonl is a compression that did not end: its
// entries printed twice, or, cut short, it failed the query.
func TestUnfinishedCompressionReadOnce(t *testing.T) {
	files := writeTwoBootJournal(t, "jsonl")
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write(data)
	w.Close()
	for _, n := range []int{gz.Len(), gz.Len() - 12, 4} {
		if err := os.WriteFile(files[0]+".gz", gz.Bytes()[:n], 0o640); err != nil {
			t.Fatal(err)
		}
		got, err := queryLive(t, "unused", "-D", filepath.Dir(files[0]))
		if err != nil || got != bothBoots {
			t.Errorf("%d of %d bytes of the .gz: %q, %v", n, gz.Len(), got, err)
		}
	}
	// The original gone, the compressed one counts.
	if err := os.WriteFile(files[0]+".gz", gz.Bytes(), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	if got, err := queryLive(t, "unused", "-D", filepath.Dir(files[0])); err != nil || got != bothBoots {
		t.Errorf("the .gz alone: %q, %v", got, err)
	}
}

// The file PID 1 writes at the end of a shutdown sorted after every daily
// file. Once vacuum had removed the daily file of its boot and not yet
// it, that boot was listed as the newest, and -b -1 was the current one.
func TestShutdownFileOfAVacuumedBoot(t *testing.T) {
	for _, format := range []string{"binary", "jsonl"} {
		files := writeTwoBootJournal(t, format)
		dir := filepath.Dir(files[0])
		at := time.Now().UTC().Add(-48 * time.Hour)
		if _, err := journald.WriteShutdownTail(journald.PersistedMarker{BootID: "33333333333333333333333333333333", Dir: dir, Format: format},
			[]*journal.Event{{Ts: at.UnixNano(), Mts: 1, BootID: "33333333333333333333333333333333", Msg: "going down"}},
			"33333333333333333333333333333333", "", at); err != nil {
			t.Fatal(err)
		}
		got, err := queryLive(t, "unused", "-D", dir, "--list-boots")
		var order []string
		for _, l := range strings.Split(strings.TrimSpace(got), "\n") {
			f := strings.Fields(l)
			order = append(order, f[0]+" "+f[1][:1])
		}
		if want := "[-2 3 -1 1 0 2]"; err != nil || fmt.Sprint(order) != want {
			t.Errorf("%s: %v, %v; want %s", format, order, err, want)
		}
	}
}

// A rotation or a vacuum between the listing and the reading of the files
// lost the entries of the file renamed, or failed the query. The files
// are opened before anything is read, and the listing repeated when it no
// longer fits them.
func TestFilesMovedWhileTheyAreOpened(t *testing.T) {
	for _, format := range []string{"binary", "jsonl"} {
		files := writeTwoBootJournal(t, format)
		dir := filepath.Dir(files[0])
		calls := 0
		set, err := openFileSet(func() ([]string, error) {
			names, err := journalFilesUnder(dir)
			if calls++; calls == 1 {
				// As a rotation would: the current file gets another
				// name, and a new one, empty so far, takes its place.
				cur := names[len(names)-1]
				ext := filepath.Ext(cur)
				if err := os.Rename(cur, strings.TrimSuffix(cur, ext)+".9999999999999999999"+ext); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(cur, nil, 0o640); err != nil {
					t.Fatal(err)
				}
			}
			return names, err
		}, false, false)
		if err != nil {
			t.Fatal(err)
		}
		// What is open is read whatever happens to the names now.
		for _, jf := range set.files {
			if err := os.Remove(jf.path); err != nil {
				t.Fatal(err)
			}
		}
		var out bytes.Buffer
		err = runFromSet(set, options{format: fmtCat, bootSet: true, bootID: "-1"}, &out)
		out2 := out.String()
		out.Reset()
		if err == nil {
			err = runFromSet(set, options{format: fmtCat}, &out)
		}
		set.Close()
		if err != nil || out.String() != bothBoots || out2 != bothBoots[:strings.Index(bothBoots, "boot2")] {
			t.Errorf("%s: %q and %q, %v", format, out2, out.String(), err)
		}
	}
}
