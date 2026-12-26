package journald

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journalbin"
)

// BinarySink implements Sink by appending events to a rotating
// pkg/journalbin.Writer. FSS sealing is optional (BinarySinkOptions.
// FSSKey). Rotation reuses the same size/age triggers as FileSink so
// operators only have one policy to tune.
//
// The v1 sink does not compress rotated files — see the note in
// pkg/journalbin.compress-related design. Adding gzip on rotate is a
// follow-up mirroring pkg/journald.CompressingRotationHook.
type BinarySink struct {
	dir         string
	fsyncEvery  int
	maxSize     int64
	maxAge      time.Duration
	fssKey      *journalbin.FSSKey
	tagEvery    int
	bootID      string
	machineID   string
	rotatedHook func(rotatedPath, currentPath string)

	mu        sync.Mutex
	w         *journalbin.Writer
	curPath   string
	curInfo   os.FileInfo // of the open file; nil when unknown
	openedAt  time.Time
	unflushed int
	// closed is set by Close: only then is a nil w final. A writer lost
	// to a failed rotation is reopened by a later event, at most once
	// per reopenInterval; retryAt is when the next attempt (or the next
	// automatic rotation, after one failed) may run.
	closed  bool
	retryAt time.Time
	full    fullPruner
	// ioRetryAt is when an I/O error may next have the file rotated.
	ioRetryAt time.Time
	// appendTo is (*journalbin.Writer).Append; tests replace it to fail.
	appendTo func(*journalbin.Writer, *journal.Event) (uint64, error)

	written   atomic.Uint64
	flushes   atomic.Uint64
	writeErrs atomic.Uint64
	rotations atomic.Uint64
}

// BinarySinkOptions collects the constructor parameters. Kept as a
// struct so adding new knobs (compression, custom rotation trigger)
// doesn't churn every callsite.
type BinarySinkOptions struct {
	Dir        string
	FsyncEvery int
	MaxSize    int64
	MaxAge     time.Duration
	// FSSKey enables sealing when non-nil. Loaded from the operator's
	// journal-key file (see cmd/slinit-journald and
	// pkg/journalbin.NewFSSKey).
	FSSKey *journalbin.FSSKey
	// TagEvery — entries between forced TAGs. Zero picks the
	// journalbin default.
	TagEvery int
	// BootID / MachineID: 32-hex strings same as journal.BootID().
	// Empty is tolerated.
	BootID    string
	MachineID string
	// RotatedHook fires after a successful rotation. Same wiring as
	// FileSink's RotatedHook.
	RotatedHook func(rotatedPath, currentPath string)
	// FullHook is called when a write finds the disk full, at most once
	// a second: it prunes rotated files and reports whether it removed
	// any. The write is then tried again.
	FullHook func(currentPath string) bool
}

// NewBinarySink opens (or creates) the daily binary journal file
// under dir. Rotation/vacuum defaults mirror FileSink so operators
// see the same behaviour switching --format.
func NewBinarySink(opts BinarySinkOptions) (*BinarySink, error) {
	if opts.Dir == "" {
		opts.Dir = DefaultJournalDir
	}
	if opts.FsyncEvery <= 0 {
		opts.FsyncEvery = DefaultFsyncEvery
	}
	if opts.MaxSize == 0 {
		opts.MaxSize = DefaultMaxSize
	}
	if opts.MaxAge == 0 {
		opts.MaxAge = DefaultMaxAge
	}
	if err := os.MkdirAll(opts.Dir, 0755); err != nil {
		return nil, fmt.Errorf("journald: mkdir %s: %w", opts.Dir, err)
	}
	s := &BinarySink{
		dir:         opts.Dir,
		fsyncEvery:  opts.FsyncEvery,
		maxSize:     opts.MaxSize,
		maxAge:      opts.MaxAge,
		fssKey:      opts.FSSKey,
		tagEvery:    opts.TagEvery,
		bootID:      opts.BootID,
		machineID:   opts.MachineID,
		rotatedHook: opts.RotatedHook,
		full:        fullPruner{hook: opts.FullHook},
		appendTo:    (*journalbin.Writer).Append,
	}
	if err := s.openCurrent(); err != nil {
		return nil, err
	}
	return s, nil
}

// CurrentPath returns the on-disk path of the file receiving writes.
func (s *BinarySink) CurrentPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.curPath
}

// Stats returns cumulative (written, writeErrs) counters. Rotations
// tracked separately via Rotations().
func (s *BinarySink) Stats() (written, writeErrs uint64) {
	return s.written.Load(), s.writeErrs.Load()
}

// Rotations returns the cumulative rotation count. Diagnostic.
func (s *BinarySink) Rotations() uint64 { return s.rotations.Load() }

// Handle appends the event to the current binary journal file. On
// success bumps written; on failure bumps writeErrs and returns the
// error so the receiver's dropped counter reflects it.
//
// Rotation triggers post-write: if the file grew past maxSize OR is
// older than maxAge, we swap to a new file (linking the old one to
// a timestamp-suffixed name), then fire the RotatedHook.
func (s *BinarySink) Handle(evt *journal.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.w == nil {
		if err := s.reopenLocked(); err != nil {
			s.writeErrs.Add(1)
			return err
		}
	}
	_, err := s.appendTo(s.w, evt)
	if err != nil && (damagedFile(err) && s.replaceDamagedLocked(err) ||
		s.replaceUnwritableLocked(err) || s.full.prune(err, s.curPath)) {
		_, err = s.appendTo(s.w, evt)
	}
	if err != nil {
		s.writeErrs.Add(1)
		return err
	}
	s.written.Add(1)
	// The count used to stop here: fsyncEvery was stored and never read, so
	// nothing reached the disk until the kernel chose to write it back. A
	// crash within about 30 s of booting lost that whole boot's journal.
	s.unflushed++
	if s.unflushed >= s.fsyncEvery {
		if err := s.flushLocked(); err != nil {
			s.writeErrs.Add(1)
			return err
		}
	}
	// Poll rotation triggers. Cheap: stat is one syscall per event —
	// same overhead FileSink pays. A future optimisation could batch
	// this every N appends.
	if err := s.maybeRotateLocked(); err != nil {
		s.writeErrs.Add(1)
		return err
	}
	return nil
}

// damagedFile reports whether an append failed on what the file holds (an
// object that is not where a link says, a file cut short under the writer)
// and not because the system refused it, as a full disk does: those carry
// the errno.
func damagedFile(err error) bool {
	var errno syscall.Errno
	return !errors.As(err, &errno)
}

// replaceDamagedLocked rotates the current file away and starts a new one,
// as systemd-journald does when an append finds its file damaged. An
// append looks up each field in the file first, so damage in the chain of
// a field that every entry has (the host name, the boot ID) refused every
// event until the next rotation, up to a day later. At most once per
// reopenInterval. It reports whether there is a new file. Caller holds
// s.mu with s.w set.
func (s *BinarySink) replaceDamagedLocked(cause error) bool {
	if time.Now().Before(s.retryAt) {
		return false
	}
	path := s.curPath
	err := s.rotateLocked()
	s.retryAt = time.Now().Add(reopenInterval)
	if s.w == nil {
		return false
	}
	fmt.Fprintf(os.Stderr, "slinit-journald: %s is damaged (%v); rotated it and started a new file\n", path, cause)
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-journald: rotating %s: %v\n", path, err)
	}
	return true
}

// ioRotateInterval is how often at most an I/O error has the file rotated:
// on a disk that fails for good each rotation is one more file, and the
// limit on their number would remove the good ones. A file that has stored
// nothing is not rotated, but replaced (replaceEmptyLocked), as seldom.
const ioRotateInterval = time.Minute

// replaceUnwritableLocked starts a new file when the current one gives an
// I/O error, as systemd-journald does: a bad place in it, read or written
// by every append, refused all events until the next rotation. It reports
// whether there is a new file. Caller holds s.mu with s.w set.
func (s *BinarySink) replaceUnwritableLocked(cause error) bool {
	if !errors.Is(cause, syscall.EIO) || time.Now().Before(s.ioRetryAt) {
		return false
	}
	s.ioRetryAt = time.Now().Add(ioRotateInterval)
	if s.w.Entries() == 0 {
		return s.replaceEmptyLocked(cause)
	}
	path := s.curPath
	err := s.rotateLocked()
	if s.w == nil {
		return false
	}
	fmt.Fprintf(os.Stderr, "slinit-journald: %s: %v; rotated it and started a new file\n", path, cause)
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-journald: rotating %s: %v\n", path, err)
	}
	return true
}

// replaceEmptyLocked starts a new file in the place of the current one, which
// holds no entries, and removes that. The bad place may be in this file only,
// as when the one before was rotated away for another; every event was then
// refused until the age limit. The old file is there until the new one has
// blocks of its own. Without a new one it goes on as before. It reports
// whether there is a new file. Caller holds s.mu with s.w set.
func (s *BinarySink) replaceEmptyLocked(cause error) bool {
	path, old := s.curPath, s.w
	aside := fmt.Sprintf("%s.%d.corrupt", path, time.Now().UnixNano())
	if os.Rename(path, aside) != nil {
		return false
	}
	if err := s.openCurrent(); err != nil {
		_ = os.Rename(aside, path)
		return false
	}
	_ = old.Close()
	_ = os.Remove(aside)
	fmt.Fprintf(os.Stderr, "slinit-journald: %s: %v; it held no entries, started a new file\n", path, cause)
	return true
}

// Close flushes the current writer and marks the sink shut. After
// Close, further Handle calls return an error.
func (s *BinarySink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.w == nil {
		return nil
	}
	err := s.w.Close()
	s.w = nil
	return err
}

// newBinaryWriter is a variable for the tests.
var newBinaryWriter = journalbin.NewWriterWithOptions

// openCurrent creates/opens today's file. Caller holds s.mu (or is
// running in the constructor before any Handle can race).
func (s *BinarySink) openCurrent() error {
	name := binaryCurrentFileName(time.Now().UTC())
	path := filepath.Join(s.dir, name)
	open := func() (*journalbin.Writer, error) {
		return newBinaryWriter(path, journalbin.WriterOptions{
			BootID:    s.bootID,
			MachineID: s.machineID,
			FSSKey:    s.fssKey,
			TagEvery:  s.tagEvery,
			MaxSize:   s.maxSize,
		})
	}
	w, err := open()
	if err != nil && noJournalHeader(err) {
		// A file with no journal header where today's file belongs
		// (a create cut short by a full disk, by an older writer)
		// made every start fail with "bad magic", and the daemon
		// exited for the rest of the UTC day. It is kept, under a
		// name no reader or vacuum takes for a journal, and a new
		// file started.
		aside := fmt.Sprintf("%s.%d.corrupt", path, time.Now().UnixNano())
		if rerr := os.Rename(path, aside); rerr != nil {
			return fmt.Errorf("%w (moving it aside: %v)", err, rerr)
		}
		fmt.Fprintf(os.Stderr, "slinit-journald: %s has no journal header (%v); kept as %s, starting a new file\n",
			path, err, filepath.Base(aside))
		w, err = open()
	} else if errors.Is(err, journalbin.ErrDirty) || errors.Is(err, journalbin.ErrObjectBounds) ||
		errors.Is(err, journalbin.ErrUnsealed) {
		// Today's file was not closed (the writer died), is damaged
		// where the writer would append, or was begun before sealing
		// was turned on. It is rotated as it is, under the name a rotation gives it, and a new file
		// started.
		aside := fmt.Sprintf("%s.%d.journal", path[:len(path)-len(".journal")], time.Now().UnixNano())
		if rerr := os.Rename(path, aside); rerr != nil {
			return fmt.Errorf("%w (rotating it: %v)", err, rerr)
		}
		fmt.Fprintf(os.Stderr, "slinit-journald: %s cannot be appended to (%v); rotated to %s, starting a new file\n",
			path, err, filepath.Base(aside))
		w, err = open()
	} else if errors.Is(err, syscall.EIO) {
		// A bad place in today's file, met by the reads and writes of
		// opening it: no event was stored for the rest of the UTC day.
		// Rotated too, but only for a file that can be written. On a
		// disk that fails for good it goes back, or each attempt
		// would leave one more file.
		aside := fmt.Sprintf("%s.%d.journal", path[:len(path)-len(".journal")], time.Now().UnixNano())
		if os.Rename(path, aside) != nil {
			return err
		}
		cause := err
		if w, err = open(); err != nil {
			_ = os.Rename(aside, path)
			return cause
		}
		fmt.Fprintf(os.Stderr, "slinit-journald: %s cannot be opened (%v); rotated to %s, starting a new file\n",
			path, cause, filepath.Base(aside))
	}
	if err != nil {
		return err
	}
	s.w = w
	s.curPath = path
	s.curInfo, _ = os.Stat(path)
	s.openedAt = time.Now()
	s.unflushed = 0
	return nil
}

// reopenLocked opens a writer again for a sink that lost it to a
// failed rotation, at most once per reopenInterval. Caller holds s.mu.
func (s *BinarySink) reopenLocked() error {
	if s.closed {
		return fmt.Errorf("journald: binary sink closed")
	}
	now := time.Now()
	if now.Before(s.retryAt) {
		return fmt.Errorf("journald: binary sink has no file, retrying")
	}
	s.retryAt = now.Add(reopenInterval)
	return s.openOrPrune()
}

// openOrPrune is openCurrent that makes room on a full disk. Caller holds
// s.mu.
func (s *BinarySink) openOrPrune() error {
	err := s.openCurrent()
	if err != nil && s.full.prune(err, s.curPath) {
		err = s.openCurrent()
	}
	return err
}

// noJournalHeader reports whether NewWriter failed because the file at
// the path is not a journal at all: shorter than a header, or without
// the magic. A header it cannot read for another reason (a newer
// format's incompat flags, an I/O error) is not that, and the file is
// left alone.
func noJournalHeader(err error) bool {
	return errors.Is(err, journalbin.ErrBadMagic) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// maybeRotateLocked checks the size + age triggers and rotates if
// either fires. Rename convention mirrors FileSink: current file
// becomes `<base>.<open_unix_ns>.journal` so operators see the same
// pattern across formats.
func (s *BinarySink) maybeRotateLocked() error {
	if time.Now().Before(s.retryAt) {
		return nil // a rotation just failed; give it a moment
	}
	st, err := os.Stat(s.curPath)
	if os.IsNotExist(err) || err == nil && s.curInfo != nil && !os.SameFile(st, s.curInfo) {
		// The file being written was removed (a vacuum that did not
		// know it was current), or logrotate put another in its
		// place: every event since went to an inode with no name, or
		// another one. Start a new file under the current name.
		_ = s.w.Close()
		s.w = nil
		if err := s.openCurrent(); err != nil {
			s.retryAt = time.Now().Add(reopenInterval)
			return err
		}
		return nil
	}
	if err != nil {
		return nil // stat failed — skip trigger this cycle
	}
	sizeTrig := s.maxSize > 0 && st.Size() >= s.maxSize
	ageTrig := s.maxAge > 0 && !s.openedAt.IsZero() && time.Since(s.openedAt) >= s.maxAge
	if !sizeTrig && !ageTrig {
		return nil
	}
	return s.rotateLocked()
}

// rotateLocked performs the actual rename+reopen without checking
// triggers — the shared body between maybeRotateLocked (checked) and
// Rotate (forced). Caller must hold s.mu.
func (s *BinarySink) rotateLocked() error {
	if s.w == nil {
		return nil
	}
	oldPath := s.curPath
	openNs := s.openedAt.UnixNano()
	// Close leaves the writer unusable even when it fails, so w is
	// dropped either way, and whatever fails below a writer is opened
	// again before returning (or by a later event). A failed rename or
	// reopen used to leave w nil for good: every event after it failed
	// with "binary sink closed" until the daemon restarted.
	closeErr := s.w.Close()
	s.w = nil
	base := oldPath[:len(oldPath)-len(".journal")]
	newPath := fmt.Sprintf("%s.%d.journal", base, openNs)
	var rotErr error
	renamed := false
	if err := os.Rename(oldPath, newPath); err != nil {
		if !os.IsNotExist(err) {
			rotErr = fmt.Errorf("journald: binary rotate rename: %w", err)
		}
		// ENOENT: the file is gone already (vacuumed); there is
		// nothing to rotate, only a new file to start.
	} else {
		renamed = true
		s.rotations.Add(1)
	}
	if rotErr == nil && closeErr != nil {
		rotErr = closeErr
	}
	if err := s.openOrPrune(); err != nil {
		s.retryAt = time.Now().Add(reopenInterval)
		return err
	}
	if rotErr != nil {
		s.retryAt = time.Now().Add(reopenInterval)
	}
	if renamed && s.rotatedHook != nil {
		s.rotatedHook(newPath, s.curPath)
	}
	return rotErr
}

// Flush persists any pending writer state to disk. Delegates to the
// underlying journalbin.Writer.Flush — a public entry point so the
// daemon's SIGUSR1 handler and `slinit-journalctl --sync` can force
// an fsync without going through Close.
func (s *BinarySink) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.w == nil {
		return nil
	}
	return s.flushLocked()
}

// flushLocked fsyncs the current file. Caller holds s.mu with s.w set.
func (s *BinarySink) flushLocked() error {
	if err := s.w.Flush(); err != nil {
		return err
	}
	s.unflushed = 0
	s.flushes.Add(1)
	return nil
}

// Rotate forces an immediate rotation regardless of size/age triggers.
// Called from operator-triggered maintenance (SIGUSR2 in the daemon,
// `slinit-journalctl --rotate`). Nil on no-op if the sink is already
// closed / empty.
func (s *BinarySink) Rotate() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.w == nil && !s.closed {
		// Lost its writer to an earlier failure: an operator's rotate
		// is the moment to try again, whatever the rate limit says.
		return s.openCurrent()
	}
	return s.rotateLocked()
}

// binaryCurrentFileName mirrors currentFileName but with the .journal
// extension. Kept separate so JSONL and binary layouts co-exist in
// the same directory without name collision.
func binaryCurrentFileName(t time.Time) string {
	return fmt.Sprintf("%04d-%02d-%02d.journal", t.Year(), int(t.Month()), t.Day())
}
