// Package persist implements durable operator-intent storage —
// currently pin state, potentially wider "activation intent" later.
//
// Rationale: slinit's in-memory activation flags are lost on every
// daemon restart / reboot. For most services that matches the operator
// mental model ("I started it once at boot, restart brings it back
// via the boot graph"), but a manually pinned-stopped service should
// STAY down across reboots too — otherwise the operator has to run
// `stop --pin` again on every boot.
//
// Format: one file per service under a configured directory
// (typically /var/lib/slinit/intent). File name equals the service
// name. Contents is one line, one of:
//
//	pinned-started
//	pinned-stopped
//
// Absent file means "no persistent intent for this service" — its
// activation follows the normal boot graph.
//
// Errors are logged but non-fatal: a full disk or read-only /var must
// not stop the daemon from booting, just from PERSISTING intents
// until the underlying issue is fixed.
package persist

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/sunlightlinux/slinit/internal/statefile"
)

// Intent values recorded on disk. Keep as untyped strings so
// forward-compat additions (activated, deactivated, …) don't require
// a wire-format bump.
const (
	IntentPinnedStarted = "pinned-started"
	IntentPinnedStopped = "pinned-stopped"
)

// PinStore is the disk-backed pin-intent persistence layer. A zero
// value with dir=="" is a valid no-op store — the daemon uses that
// when `--persist-intent` isn't set, so every hook site can call the
// same methods unconditionally.
type PinStore struct {
	mu  sync.Mutex
	dir string
}

// NewPinStore creates a store rooted at dir. Empty dir returns a
// no-op store. The directory is created lazily on the first write
// so a fresh install doesn't need a preseed.
func NewPinStore(dir string) *PinStore {
	return &PinStore{dir: dir}
}

// Enabled reports whether persistence is active — cheap check used
// to short-circuit at call sites that would otherwise do work only
// needed when writing.
func (p *PinStore) Enabled() bool { return p != nil && p.dir != "" }

// Set writes intent for the given service, replacing any prior file.
// intent must be one of the IntentPinned* constants; any other value
// is treated as a programming error and rejected.
func (p *PinStore) Set(name, intent string) error {
	if !p.Enabled() {
		return nil
	}
	switch intent {
	case IntentPinnedStarted, IntentPinnedStopped:
	default:
		return fmt.Errorf("persist: unknown intent %q", intent)
	}
	if err := validName(name); err != nil {
		return err
	}
	defer statefile.Begin()()
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := os.MkdirAll(p.dir, 0755); err != nil {
		return fmt.Errorf("persist: mkdir %s: %w", p.dir, err)
	}
	// Atomic write: temp file + fsync + rename so a crash mid-write
	// can't leave a truncated intent that would be misparsed at boot —
	// without the fsync, a power cut can leave the renamed file empty
	// and Load drops the pin. The directory is synced after so the
	// rename itself survives. Same pattern as pkg/snapshot's Write.
	// The temp name starts with '.', which no service name does, so
	// Load can tell it from a pin; "<name>.tmp" was a valid service
	// name, and Load used to skip that service's pin.
	path := filepath.Join(p.dir, name)
	tmp := filepath.Join(p.dir, "."+name+".tmp")
	// One left by a crash, or anything else at that name, goes first: a
	// link there was written through, and opening a FIFO waits for good.
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return fmt.Errorf("persist: write %s: %w", tmp, err)
	}
	if _, err := f.WriteString(intent + "\n"); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("persist: write %s: %w", tmp, err)
	}
	if err := statefile.Commit(f, path); err != nil {
		return fmt.Errorf("persist: write %s: %w", path, err)
	}
	return nil
}

// Clear removes the intent file for the given service. Missing file
// is not an error — the caller reaches Clear via `unpin` / `release`,
// both of which are idempotent from the operator's perspective.
func (p *PinStore) Clear(name string) error {
	if !p.Enabled() {
		return nil
	}
	if err := validName(name); err != nil {
		return err
	}
	defer statefile.Begin()()
	p.mu.Lock()
	defer p.mu.Unlock()
	err := os.Remove(filepath.Join(p.dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("persist: remove %s: %w", name, err)
	}
	// Without it a power cut soon after an unpin brings the pin back.
	statefile.SyncDir(p.dir)
	return nil
}

// Load returns every recorded intent as a name→intent map. Callers
// use this at boot to replay pins BEFORE the boot graph starts
// cascading — pinning a service stopped after it's already been
// started via a dep is legal but noisier than pinning before.
//
// Files that cannot be read, or hold no intent, are skipped and named in
// the returned errors, one each and of one line whatever the name holds:
// a broken file for one service can't gate the whole restore, and its pin
// is not lost without a word.
func (p *PinStore) Load() (map[string]string, []error) {
	if !p.Enabled() {
		return nil, nil
	}
	defer statefile.Begin()()
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]string)
	entries, err := os.ReadDir(p.dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return out, nil
		}
		return out, []error{fmt.Errorf("the pins cannot be read: %w", err)}
	}
	var bad []error
	for _, e := range entries {
		// A leading '.' is Set's temp file: no service name has one.
		// Only a regular file is a pin: reading a FIFO would block the
		// boot for ever, and a link could name any file at all.
		if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		name := e.Name()
		if err := validName(name); err != nil {
			continue
		}
		data, err := readIntent(filepath.Join(p.dir, name))
		if err != nil {
			var pe *fs.PathError
			if errors.As(err, &pe) {
				err = pe.Err // without the path, which holds the name as it is
			}
			bad = append(bad, fmt.Errorf("the pin of %q is lost: %w", name, err))
			continue
		}
		v := strings.TrimSpace(string(data))
		switch v {
		case IntentPinnedStarted, IntentPinnedStopped:
			out[name] = v
		default:
			bad = append(bad, fmt.Errorf("the pin of %q is lost: its file holds %.40q", name, v))
		}
	}
	return out, bad
}

// readIntent reads one intent file, which is a few dozen bytes: it is
// opened without following a link or waiting for a writer, must be a
// regular file (it may have been replaced since the directory was
// listed), and at most 256 bytes are read.
func readIntent(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	return io.ReadAll(io.LimitReader(f, 256))
}

// validName rejects service names that could escape the persistence
// dir (path traversal) or otherwise land the store in a wedged state.
// The daemon's own ValidateServiceName is stricter but importing it
// would cycle; the checks below cover the concrete attack surface.
func validName(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("persist: invalid service name %q", name)
	}
	if strings.ContainsAny(name, "/\x00") {
		return fmt.Errorf("persist: invalid service name %q", name)
	}
	return nil
}
