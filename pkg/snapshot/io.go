package snapshot

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"unicode/utf8"

	"github.com/sunlightlinux/slinit/internal/statefile"
)

// DefaultPath is where snapshots live when no override is supplied.
// Same parent as the boot-time clock guard so distros only need to
// provision /var/lib/slinit once.
const DefaultPath = "/var/lib/slinit/snapshot.json"

// maxSize is far more than the services and variables of any machine take.
const maxSize = 64 << 20

// Read parses a snapshot file from disk. One that is not a regular file is
// an error, not something to wait for: PID 1 reads it before its event loop
// runs.
//
// Returns an error wrapping os.ErrNotExist if the file is missing —
// callers can treat that as "no prior snapshot, fresh boot" without
// having to import errors.Is themselves at the boundary.
//
// A snapshot whose Version is newer than CurrentVersion is rejected:
// the daemon refuses to silently misinterpret a file written by a
// future binary. Older versions are read as-is — that is the whole
// point of additive named fields.
func Read(path string) (*Snapshot, error) {
	data, err := statefile.Read(path, maxSize)
	if err != nil {
		return nil, err
	}

	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("snapshot %s: parse: %w", path, err)
	}

	if snap.Version > CurrentVersion {
		return nil, fmt.Errorf("snapshot %s: version %d is newer than %d",
			path, snap.Version, CurrentVersion)
	}

	for _, kv := range snap.GlobalEnvRaw {
		snap.GlobalEnv = append(snap.GlobalEnv, string(kv))
	}
	snap.GlobalEnvRaw = nil
	for i := range snap.Services {
		if s := &snap.Services[i]; len(s.NameRaw) > 0 {
			s.Name, s.NameRaw = string(s.NameRaw), nil
		}
	}

	return &snap, nil
}

// Write atomically persists snap to path.
//
// The write is durable across crashes: marshal → write to a sibling
// `.tmp` file → fsync → rename → fsync of the directory. After a power cut the operator sees
// either the old snapshot or the new one, never a half-written file.
//
// The parent directory is created with 0o755 if missing; the snapshot
// itself is written 0o600 because it can include process arguments and
// environment variables that the operator may consider sensitive.
func Write(path string, snap *Snapshot) error {
	if snap.Version == 0 {
		snap.Version = CurrentVersion
	}

	data, err := json.MarshalIndent(rawForm(snap), "", "  ")
	if err != nil {
		return fmt.Errorf("snapshot marshal: %w", err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("snapshot mkdir %s: %w", dir, err)
	}

	// Whatever is at the temporary name goes first: opening a FIFO there
	// waits for good, and a link would be written through.
	tmp := path + ".tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("snapshot create %s: %w", tmp, err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("snapshot write %s: %w", tmp, err)
	}
	if err := statefile.Commit(f, path); err != nil {
		return fmt.Errorf("snapshot %s: %w", path, err)
	}
	return nil
}

// rawForm is snap with what is not UTF-8 in the fields that keep it
// (GlobalEnvRaw, NameRaw). snap itself is not changed.
func rawForm(snap *Snapshot) *Snapshot {
	out := *snap
	out.GlobalEnv = nil
	for _, kv := range snap.GlobalEnv {
		if utf8.ValidString(kv) {
			out.GlobalEnv = append(out.GlobalEnv, kv)
		} else {
			out.GlobalEnvRaw = append(out.GlobalEnvRaw, []byte(kv))
		}
	}
	out.Services = slices.Clone(snap.Services)
	for i := range out.Services {
		if s := &out.Services[i]; !utf8.ValidString(s.Name) {
			s.NameRaw = []byte(s.Name)
		}
	}
	return &out
}
