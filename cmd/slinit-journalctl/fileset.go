package main

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journalbin"
)

// fileSet is the journal files of one query, opened once and held. A
// query reads them up to twice, and each pass used to open every file
// again by its name: a rotation in between moved entries to a name the
// query did not know, and a file vacuumed in between failed all of it.
type fileSet struct {
	files []*journalFile
	quiet bool
	// warned holds the files already reported as damaged.
	warned map[string]bool
}

// journalFile is one file of a set, binary or JSONL (gzipped or not).
type journalFile struct {
	path string
	f    *os.File           // nil when there were too many to hold
	bin  *journalbin.Reader // set for the binary format; owns f
	err  error              // why it could not be opened
}

// entryRef is an entry of a journal file, or of PID 1's ring: its times
// and boot, which place it, and either the entry itself or where to read
// it. A query of a whole journal holds one for each entry it prints; the
// entries themselves took 1.5 KB each.
type entryRef struct {
	ts, mts int64
	boot    string
	e       *journal.Event
	bin     *journalbin.Reader
	off     uint64
}

func refOf(e *journal.Event) entryRef {
	return entryRef{ts: e.Ts, mts: e.Mts, boot: e.BootID, e: e}
}

func refsOf(events []*journal.Event) []entryRef {
	refs := make([]entryRef, len(events))
	for i, e := range events {
		refs[i] = refOf(e)
	}
	return refs
}

// event returns the entry, read through cache if it is still in its file.
func (r entryRef) event(cache *journalbin.ReadCache) (*journal.Event, error) {
	if r.e != nil {
		return r.e, nil
	}
	if cache != nil {
		cache.Use(r.bin)
	}
	return r.bin.ReadEntryAt(r.off)
}

// maxHeldFiles bounds the files a set holds open, whatever the limit of
// descriptors is; the rest are opened for each pass.
const maxHeldFiles = 1024

// openFileSet opens the files list names. Were the directory changed by a
// rotation or a vacuum meanwhile, names and files would not belong
// together: it is listed again after the files are open, and all of it
// repeated when the two lists differ.
func openFileSet(list func() ([]string, error), foreign, quiet bool) (*fileSet, error) {
	held := maxHeldFiles
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err == nil && lim.Cur/2 < uint64(held) {
		held = int(lim.Cur / 2)
	}
	for try := 0; ; try++ {
		names, err := list()
		if err != nil {
			return nil, err
		}
		s := &fileSet{quiet: quiet, warned: map[string]bool{}}
		gone := false
		for i, name := range names {
			jf := &journalFile{path: name}
			if i < held {
				jf.open(foreign)
			}
			if errors.Is(jf.err, os.ErrNotExist) {
				gone = true
			}
			s.files = append(s.files, jf)
		}
		if len(names) == 0 || try == 5 {
			return s, nil
		}
		if again, err := list(); err == nil && !gone && slices.Equal(names, again) {
			return s, nil
		} else if err == nil && slices.Equal(names, again) && try > 0 {
			return s, nil // a name that never opens, as of a file given by hand
		}
		s.Close()
	}
}

// open opens the file and finds out its format.
func (jf *journalFile) open(foreign bool) {
	flags := os.O_RDONLY
	if foreign {
		flags |= syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(jf.path, flags, 0)
	if err != nil {
		jf.err = err
		return
	}
	var magic [8]byte
	if _, err := f.ReadAt(magic[:], 0); err == nil && magic == journalbin.Magic {
		if jf.bin, jf.err = journalbin.NewReader(f); jf.err != nil {
			f.Close()
			return
		}
	} else if err == nil && strings.HasSuffix(jf.path, ".journal") && magic[0] != '{' {
		jf.err = fmt.Errorf("%s: %w", jf.path, journalbin.ErrBadMagic)
		f.Close()
		return
	}
	jf.f = f
}

func (jf *journalFile) close() {
	if jf.f != nil {
		jf.f.Close()
	}
	jf.f, jf.bin = nil, nil
}

// Close closes the files; refs into them cannot be read after it.
func (s *fileSet) Close() {
	for _, jf := range s.files {
		jf.close()
	}
}

// each calls fn with the entries of the file pick says true for (all of
// them when it is nil), in the order they were written, until fn returns
// false. With decode false the refs of a binary file name the entry's
// place and do not hold it. look, when not nil, spares a binary file's
// entries that do not pass it from being decoded; fn still judges those of
// other files itself.
func (jf *journalFile) each(pick func(entryRef) bool, look *journalbin.Look, decode bool, fn func(entryRef) bool) error {
	if jf.err != nil {
		return jf.err
	}
	if jf.f == nil { // not held: opened for this pass
		once := &journalFile{path: jf.path}
		once.open(false)
		defer once.close()
		if once.err != nil {
			return once.err
		}
		return once.each(pick, look, true, func(r entryRef) bool {
			r.bin = nil // closed after this pass; r.e is all there is
			return fn(r)
		})
	}
	if jf.bin != nil {
		stop := false
		return jf.bin.IterLooked(func(k journalbin.EntryInfo) bool {
			ref := entryRef{ts: k.Ts, mts: k.Mts, boot: k.BootID, bin: jf.bin, off: k.Offset}
			if stop || pick != nil && !pick(ref) {
				return false
			}
			if !decode {
				stop = !fn(ref)
				return false
			}
			return true
		}, look, func(k journalbin.EntryInfo, e *journal.Event) bool {
			return fn(entryRef{ts: k.Ts, mts: k.Mts, boot: k.BootID, e: e, bin: jf.bin, off: k.Offset})
		})
	}
	// Fails on a pipe, which is read once, from where it is.
	_, _ = jf.f.Seek(0, io.SeekStart)
	var r io.Reader = jf.f
	if strings.HasSuffix(jf.path, ".gz") {
		gz, err := gzip.NewReader(jf.f)
		if err != nil {
			return fmt.Errorf("open %s: %w", jf.path, err)
		}
		r = gz
	}
	return iterJSONL(r, func(e *journal.Event) bool {
		ref := refOf(e)
		if pick != nil && !pick(ref) {
			return true
		}
		return fn(ref)
	})
}

// each is journalFile.each over all the files but those skip names.
//
// A file that cannot be read, or only up to some place, does not take the
// others with it: what it has is used and the rest reported, as
// journalctl does. It used to fail the query, so that after one power cut
// in the middle of a write the older boots could not be shown at all. The
// error is returned when no file gave a single entry.
func (s *fileSet) each(skip map[string]bool, pick func(string, entryRef) bool, look *journalbin.Look, decode bool, fn func(entryRef)) error {
	seen := false
	var bad []*journalFile
	var errs []error
	for _, jf := range s.files {
		if skip[jf.path] {
			continue
		}
		err := jf.each(func(r entryRef) bool {
			seen = true
			return pick(jf.path, r)
		}, look, decode, func(r entryRef) bool {
			fn(r)
			return true
		})
		if err != nil {
			bad, errs = append(bad, jf), append(errs, err)
		}
	}
	if len(bad) > 0 && !seen && skip == nil {
		return fmt.Errorf("%s: %w", bad[0].path, errs[0])
	}
	for i, jf := range bad {
		s.warn(jf.path, errs[i])
	}
	return nil
}

func (s *fileSet) warn(path string, err error) {
	if s.quiet || s.warned[path] {
		return
	}
	s.warned[path] = true
	fmt.Fprintf(os.Stderr, "slinit-journalctl: %s is damaged or cannot be read; showing what could be: %v\n", path, err)
}

// decompressedTwin reports whether path is x.jsonl.gz beside x.jsonl: a
// compression that did not end, or is running. The original is removed
// last, so it is whole, and the other one repeats it, maybe in part.
func decompressedTwin(path string, names map[string]bool) bool {
	plain, ok := strings.CutSuffix(path, ".gz")
	return ok && names[plain]
}

// sortJournalFiles puts files in the order they were written as far as
// their names say, which is what ranks the boots. That is the order of
// the names (dates, and <date>.<time> for the rotated ones before the
// current one) except for the files PID 1 writes at the end of a
// shutdown: shutdown-<date>-<time>-<boot> sorted after every date, and
// once the daily file of that boot was vacuumed, the boot was listed as
// the newest. They go where a file rotated at that time goes.
func sortJournalFiles(files []string) {
	keys := make(map[string]string, len(files))
	for _, f := range files {
		dir, name := filepath.Split(f)
		if rest, ok := strings.CutPrefix(name, "shutdown-"); ok && len(rest) > len("20060102-150405") {
			if t, err := time.Parse("20060102-150405", rest[:len("20060102-150405")]); err == nil {
				name = fmt.Sprintf("%s.%d.%s", t.Format("2006-01-02"), t.UnixNano(), rest)
			}
		}
		// "/" below every other character: a directory's files together,
		// as filepath.Walk lists them.
		keys[f] = strings.ReplaceAll(dir+name, "/", "\x00")
	}
	slices.SortStableFunc(files, func(a, b string) int { return strings.Compare(keys[a], keys[b]) })
}

// iterJSONL calls fn with each event of a JSONL stream until fn returns
// false. A line that does not parse is skipped, and so is one longer than
// an event can be, such as the zeros a power cut leaves in a file; the
// daemon ends it and writes on after it.
func iterJSONL(r io.Reader, fn func(*journal.Event) bool) error {
	const maxLine = journal.MaxEventSize + 1024
	br := bufio.NewReaderSize(r, 64*1024)
	var long []byte // a line longer than the buffer, so far
	skipping := false
	for {
		line, err := br.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			if skipping = skipping || len(long)+len(line) > maxLine; !skipping {
				long = append(long, line...)
			}
			continue
		}
		if err != nil && err != io.EOF {
			return fmt.Errorf("scan: %w", err)
		}
		if len(long) > 0 {
			long = append(long, line...)
			line = long
		}
		if !skipping && len(line) > 0 && len(line) <= maxLine {
			if evt, perr := journal.UnmarshalEvent(trimEOL(line)); perr == nil && !fn(evt) {
				return nil
			}
		}
		if err == io.EOF {
			return nil
		}
		long, skipping = long[:0], false
	}
}

func trimEOL(line []byte) []byte {
	if n := len(line); n > 0 && line[n-1] == '\n' {
		return line[:n-1]
	}
	return line
}
