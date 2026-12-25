package journal

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// idHexLen is the 128-bit ID encoding used across systemd + slinit:
// 32 lowercase hex characters, no dashes. Matches sd_id128_t on-disk
// representation exactly, so /etc/machine-id written by systemd is
// consumable by slinit without translation and vice versa.
const idHexLen = 32

// BootIDPath is where slinit persists the current-boot ID. Lives on
// tmpfs so it disappears at reboot — that's how journalctl detects
// boot rollover. If /run is not writable (unusual for PID 1 but
// possible in containers), InitBootID falls back to an in-memory ID
// with a warning.
const BootIDPath = "/run/slinit/boot-id"

// MachineIDPath is the standard systemd machine-id location. slinit
// prefers reading an existing file over generating one to keep the
// invariant that a host's machine_id stays stable across init-system
// swaps (systemd → slinit and back).
// A variable rather than a constant so tests can point it somewhere
// that does not exist and exercise the transient branch on a host that
// has a machine-id of its own.
var MachineIDPath = "/etc/machine-id"

// warnOut is where the transient-ID warning goes. A variable so tests
// can capture it; it is deliberately not the logger, because InitIDs
// runs before the journal has a sink.
var warnOut io.Writer = os.Stderr

// transientIDWarning controls whether a missing /etc/machine-id is
// worth telling the operator about. See SetTransientIDWarning.
var transientIDWarning = true

// SetTransientIDWarning turns the "machine-id missing" warning on or
// off. It stays on for a normal boot, where a missing machine-id means
// the journal's host identity changes on every reboot and the operator
// should fix it.
//
// Containers turn it off: images routinely ship without
// /etc/machine-id, the container's identity is its runtime's business,
// and there is no reboot to stay stable across. Warning on every
// container start would be advice nobody can act on — and it was the
// first line of every `docker logs`.
func SetTransientIDWarning(v bool) { transientIDWarning = v }

// idCache holds the resolved IDs after Init. Both are set once at
// startup and never mutated, so plain values (no atomic) suffice
// under the guard of initOnce.
var (
	idCache struct {
		mu       sync.RWMutex
		boot     string
		machine  string
		hostname string
		initDone bool
	}
)

// InitIDs resolves BootID, MachineID, and Hostname exactly once,
// caching them for the lifetime of the process. slinit calls this at
// PID-1 startup from cmd/slinit/main.go so every event afterwards can
// stamp them via the cheap getters below.
//
// The runtime dir at /run/slinit is created if missing. Failure to
// write BootID is non-fatal: emit stamps whatever InitIDs returned,
// even if it never touched disk.
func InitIDs(hostname string) error {
	idCache.mu.Lock()
	defer idCache.mu.Unlock()

	if idCache.initDone {
		return nil
	}

	// A failure here is reported, never left as an uninitialised cache:
	// every event slinit emits stamps these IDs, and the getters panic
	// until initDone is set. A malformed /etc/machine-id used to return
	// early, and the first service event then panicked PID 1 (a kernel
	// panic at boot). An ID that cannot be resolved is replaced by a
	// transient one, as a missing machine-id already is.
	var errs []error
	boot, err := resolveBootID()
	if err != nil {
		errs = append(errs, fmt.Errorf("journal: resolve boot ID: %w", err))
		boot = fallbackID()
	}
	idCache.boot = boot

	machine, err := resolveMachineID()
	if err != nil {
		errs = append(errs, fmt.Errorf("journal: resolve machine ID: %w", err))
		machine = fallbackID()
	}
	idCache.machine = machine

	idCache.hostname = hostname
	idCache.initDone = true
	return errors.Join(errs...)
}

// fallbackID is a transient ID for one that could not be resolved, or
// all zeroes (systemd's SD_ID128_NULL) if not even that can be made.
func fallbackID() string {
	if id, err := newRandomID(); err == nil {
		return id
	}
	return strings.Repeat("0", idHexLen)
}

// BootID returns the current-boot 128-bit hex identifier. Panics if
// InitIDs has not been called — a programming error at PID 1 setup,
// not a runtime condition that emit code should handle.
func BootID() string {
	idCache.mu.RLock()
	defer idCache.mu.RUnlock()
	if !idCache.initDone {
		panic("journal: BootID() called before InitIDs — cmd/slinit must call InitIDs early in boot")
	}
	return idCache.boot
}

// trustedIDs returns BootID(), MachineID() and Hostname(), and panics
// as BootID does, under one read lock instead of three: every emit
// stamps all three.
func trustedIDs() (boot, machine, hostname string) {
	idCache.mu.RLock()
	defer idCache.mu.RUnlock()
	if !idCache.initDone {
		panic("journal: BootID() called before InitIDs — cmd/slinit must call InitIDs early in boot")
	}
	return idCache.boot, idCache.machine, idCache.hostname
}

// MachineID returns the persistent host identity.
func MachineID() string {
	idCache.mu.RLock()
	defer idCache.mu.RUnlock()
	if !idCache.initDone {
		panic("journal: MachineID() called before InitIDs")
	}
	return idCache.machine
}

// Hostname returns the resolved hostname (uname -n) captured at
// InitIDs time. slinit-journalctl output prefixes lines with this in
// "short" mode.
func Hostname() string {
	idCache.mu.RLock()
	defer idCache.mu.RUnlock()
	if !idCache.initDone {
		panic("journal: Hostname() called before InitIDs")
	}
	return idCache.hostname
}

// RefreshHostname takes the kernel's hostname, which may have changed since
// InitIDs, for the events from here on. Not for each event: call it where a
// new name is to be expected.
func RefreshHostname() {
	h, err := os.Hostname()
	if err != nil {
		return
	}
	idCache.mu.Lock()
	defer idCache.mu.Unlock()
	idCache.hostname = h
}

// hostnameFile can be polled: the kernel reports a new name with POLLERR.
const hostnameFile = "/proc/sys/kernel/hostname"

// WatchHostname calls RefreshHostname at every change of the kernel's
// hostname, as systemd-journald does. It returns only when it cannot, and
// holds a thread while it waits.
func WatchHostname() error {
	// Not os.Open: the runtime then polls the file too, and the kernel
	// tells of a change once for each open file. One in four was lost.
	fd, err := unix.Open(hostnameFile, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	// Again now that a change will be noticed: there may have been one.
	RefreshHostname()
	for {
		fds := []unix.PollFd{{Fd: int32(fd)}} // POLLERR needs no asking
		if _, err := unix.Poll(fds, -1); err != nil && err != unix.EINTR {
			return err
		}
		if fds[0].Revents&unix.POLLNVAL != 0 {
			return unix.EBADF
		}
		if fds[0].Revents != 0 {
			RefreshHostname()
		}
	}
}

// CachedIDs returns the boot ID, machine ID and hostname InitIDs
// resolved, or empty strings when it never succeeded. For slinit-journald,
// which keeps running when InitIDs fails and must not panic on a client's
// datagram.
func CachedIDs() (boot, machine, hostname string) {
	idCache.mu.RLock()
	defer idCache.mu.RUnlock()
	return idCache.boot, idCache.machine, idCache.hostname
}

// resolveBootID first tries to read an existing BootIDPath (in case
// slinit was restarted in-place via soft-reboot or exec-reload
// without a real reboot); if absent, generates a fresh 128-bit ID
// from crypto/rand and writes it to disk best-effort.
func resolveBootID() (string, error) {
	if existing, err := readIDFile(BootIDPath); err == nil {
		return existing, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		// I/O error on an existing file is worth surfacing.
		return "", fmt.Errorf("read %s: %w", BootIDPath, err)
	}

	// Generate.
	id, err := newRandomID()
	if err != nil {
		return "", err
	}

	// Best-effort persist; log-and-ignore the error path is fine
	// because in-memory ID still keeps the current boot consistent.
	if err := os.MkdirAll("/run/slinit", 0o755); err == nil {
		// 0o644 so anyone reading (slinit-journalctl running as
		// non-root) can see the current boot.
		if err := writeIDFile(BootIDPath, id); err != nil {
			// Don't fail InitIDs on this — the in-memory ID is
			// still valid for the current boot. Log via stderr
			// so at least it's visible in the catch-all logger.
			fmt.Fprintf(os.Stderr, "journal: warning: cannot persist boot-id to %s: %v\n",
				BootIDPath, err)
		}
	}
	return id, nil
}

// resolveMachineID reads /etc/machine-id if present. On first-boot
// systems (or container images that skipped machine-id-setup) the
// file is missing; we generate a random ID but do NOT persist to
// /etc/machine-id — that's the job of a first-boot service or
// the operator (the warning says how). Leaving persistence to a dedicated setup path
// keeps InitIDs read-only w.r.t. /etc and avoids surprises for
// operators who rely on the file being written by their own tooling.
func resolveMachineID() (string, error) {
	if existing, err := readIDFile(MachineIDPath); err == nil {
		return existing, nil
	} else if !errors.Is(err, fs.ErrNotExist) && !machineIDUnset(MachineIDPath) {
		return "", fmt.Errorf("read %s: %w", MachineIDPath, err)
	}

	// Fall back to a transient one. Warn but don't fail.
	if transientIDWarning {
		fmt.Fprintf(warnOut,
			"journal: warning: %[1]s missing; using transient machine ID (to make a lasting one: tr -d - < /proc/sys/kernel/random/uuid > %[1]s)\n",
			MachineIDPath)
	}
	return newRandomID()
}

// machineIDUnset reports whether the machine-id file is empty or holds
// "uninitialized": how an image ships one meant to be filled on first
// boot. systemd treats both as a missing file.
func machineIDUnset(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	t := strings.TrimSpace(string(b))
	return t == "" || t == "uninitialized"
}

// readIDFile parses a 32-hex-char ID file (systemd machine-id format).
// Trailing whitespace is tolerated. Anything else is treated as
// malformed and rejected — a partial write corrupts the ID space
// silently otherwise.
func readIDFile(path string) (string, error) {
	buf, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(buf))
	if !isValidID(s) {
		return "", fmt.Errorf("%s: malformed ID %q (want 32 lowercase hex chars)", path, s)
	}
	return s, nil
}

// writeIDFile writes the ID atomically via rename-in-place so a crash
// mid-write never leaves a truncated file that would fail isValidID
// on the next boot's read.
func writeIDFile(path, id string) error {
	tmp := path + ".tmp"
	err := os.WriteFile(tmp, []byte(id+"\n"), 0o644)
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp) // a full filesystem keeps what it did take
	}
	return err
}

// newRandomID generates a fresh 128-bit ID and encodes it as 32
// lowercase hex chars. crypto/rand.Read is documented to never fail
// on Linux (backed by getrandom(2)); the error path returns the raw
// error unwrapped so the caller can surface it cleanly.
func newRandomID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

// isValidID checks that s matches the sd_id128_t canonical form:
// exactly 32 lowercase hex chars. Uppercase and dashes are rejected
// — systemd + slinit + shell tools all agree on the lowercase-no-
// dashes form, so we don't accept variants that would round-trip
// inconsistently.
func isValidID(s string) bool {
	if len(s) != idHexLen {
		return false
	}
	for i := 0; i < idHexLen; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// resetIDsForTest resets the cache so a test can call InitIDs again
// with different inputs. Exposed only within the package's test
// binary; production code never calls it.
func resetIDsForTest() {
	idCache.mu.Lock()
	idCache.boot = ""
	idCache.machine = ""
	idCache.hostname = ""
	idCache.initDone = false
	idCache.mu.Unlock()
}
