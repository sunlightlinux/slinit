package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Inhibitor locks that survive a restart of slinit-logind, the way
// systemd-logind's do (logind-inhibit.c): each lock is a named FIFO and
// a state file in a directory under /run. The client holds the FIFO's
// write end; the daemon holds the read end and sees EOF once every
// writer has gone. When the daemon dies the client's descriptor keeps
// the FIFO alive, so the next daemon reopens it by name and goes on
// waiting for the same EOF.
//
// With the locks held only as pipes in memory, the restart the
// supervisor does after a crash dropped every one of them: a screen
// locker's delay lock among them, so the next suspend did not wait for
// the lock screen, and nothing told the locker to take its lock again.
//
// The directory is trusted only when it is a real directory, owned by
// the daemon's user (root), and writable by nobody else; otherwise
// nothing in it is read and locks are kept in memory as before. Every
// file in it is opened relative to the directory's descriptor, without
// following symlinks, and checked for type, owner and size before use.

// inhibitStoreOwner is the uid the store must belong to. A variable for
// the tests, which cannot chown.
var inhibitStoreOwner = os.Geteuid

// inhibitStateMax bounds a state file. Who and why are at most
// inhibitStringMax bytes each, which JSON's \u00XX escapes can grow
// sixfold; anything larger was not written by this daemon.
const inhibitStateMax = 64 << 10

// inhibitStoreBudgetPerUID bounds the state one uid's locks may keep
// in the store. /run is a tmpfs, and anyone may take a lock: who and
// why are up to inhibitStringMax bytes each, which escaping grows to
// about 49 KB a lock, so InhibitorsMax= of them would be 400 MB of
// memory. A lock past its user's budget is still granted, and held in
// memory only, as every lock was before the store; it does not survive
// a restart. Per uid, so that one user filling theirs cannot keep
// another's screen locker from being persisted. 1 MiB is some
// thousands of ordinary locks. A variable for the tests.
var inhibitStoreBudgetPerUID = 1 << 20

// inhibitorState is the state file, <id>.json. Private runtime state
// (STABILITY.md): read back only by the next slinit-logind.
type inhibitorState struct {
	ID        uint32 `json:"id"`
	What      string `json:"what"`
	Who       string `json:"who"`
	Why       string `json:"why"`
	Mode      string `json:"mode"`
	UID       uint32 `json:"uid"`
	PID       uint32 `json:"pid"`
	PIDFDID   uint64 `json:"pidfd_id,omitempty"`
	SinceUSec int64  `json:"since_usec"`
}

func inhibitStateName(id uint32) string { return strconv.FormatUint(uint64(id), 10) + ".json" }
func inhibitFIFOName(id uint32) string  { return strconv.FormatUint(uint64(id), 10) + ".ref" }

// openStore opens, creating it if needed, the directory locks are kept
// in. A directory that is a symlink, belongs to another user or that
// group or others may write in is refused: the files in it would decide
// what blocks a shutdown. One left 0755 by an older version is
// tightened to 0700.
func (r *inhibitRegistry) openStore(path string) error {
	if err := unix.Mkdir(path, 0o700); err != nil && err != unix.EEXIST {
		return fmt.Errorf("mkdir %s: %w", path, err)
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return fmt.Errorf("stat %s: %w", path, err)
	}
	if owner := inhibitStoreOwner(); int(st.Uid) != owner {
		unix.Close(fd)
		return fmt.Errorf("%s belongs to uid %d, not %d", path, st.Uid, owner)
	}
	if st.Mode&0o022 != 0 {
		unix.Close(fd)
		return fmt.Errorf("%s is writable by group or others (mode %#o)", path, st.Mode&0o7777)
	}
	if st.Mode&0o7777 != 0o700 {
		if err := unix.Fchmod(fd, 0o700); err != nil {
			unix.Close(fd)
			return fmt.Errorf("chmod %s: %w", path, err)
		}
	}
	r.mu.Lock()
	if r.dirfd >= 0 {
		unix.Close(r.dirfd)
	}
	r.dirfd = fd
	r.mu.Unlock()
	return nil
}

// closeStore stops using the directory. The files stay: they are what
// the next daemon reloads.
func (r *inhibitRegistry) closeStore() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.dirfd >= 0 {
		unix.Close(r.dirfd)
		r.dirfd = -1
	}
}

// openFIFOLocked makes lock id's FIFO and opens it: the read end first,
// then the write end the client gets — systemd's inhibitor_create_fifo
// order, which is what makes the reader see a hangup once the writers
// are gone (Linux reports POLLHUP on a FIFO only after a writer has
// opened it since the reader did).
func (r *inhibitRegistry) openFIFOLocked(id uint32) (ourEnd, clientEnd *os.File, err error) {
	name := inhibitFIFOName(id)
	// No lock has this id, so whatever has the name is stale.
	_ = unix.Unlinkat(r.dirfd, name, 0)
	if err := unix.Mkfifoat(r.dirfd, name, 0o600); err != nil {
		return nil, nil, fmt.Errorf("mkfifo %s: %w", name, err)
	}
	rfd, err := unix.Openat(r.dirfd, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		_ = unix.Unlinkat(r.dirfd, name, 0)
		return nil, nil, fmt.Errorf("open %s: %w", name, err)
	}
	wfd, err := unix.Openat(r.dirfd, name, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		unix.Close(rfd)
		_ = unix.Unlinkat(r.dirfd, name, 0)
		return nil, nil, fmt.Errorf("open %s: %w", name, err)
	}
	// Non-blocking descriptors go to the runtime poller: waitRelease
	// parks a goroutine, not a thread.
	return os.NewFile(uintptr(rfd), name), os.NewFile(uintptr(wfd), name), nil
}

// encodeState is lock in's state file. HTML escaping is off: nothing
// but load reads the file, and it would only grow <, > and & sixfold.
func encodeState(in *inhibitor) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(inhibitorState{
		ID: in.ID, What: in.What, Who: in.Who, Why: in.Why, Mode: in.Mode,
		UID: in.UID, PID: in.PID, PIDFDID: in.PIDFDID, SinceUSec: in.Since.UnixMicro(),
	})
	return b.Bytes(), err
}

// fitsBudgetLocked reports whether size more bytes of uid's state stay
// within inhibitStoreBudgetPerUID, and logs once each time a uid
// reaches it.
func (r *inhibitRegistry) fitsBudgetLocked(uid uint32, size int) bool {
	if r.stored[uid]+size <= inhibitStoreBudgetPerUID {
		delete(r.overBudget, uid)
		return true
	}
	if !r.overBudget[uid] {
		if r.overBudget == nil {
			r.overBudget = map[uint32]bool{}
		}
		r.overBudget[uid] = true
		fmt.Fprintf(os.Stderr, "slinit-logind: uid %d's inhibitor locks have reached %d bytes of saved state; "+
			"further ones hold but will not survive a restart\n", uid, inhibitStoreBudgetPerUID)
	}
	return false
}

// storeFailedLocked logs that lock id could not be saved, once for as long
// as none can be: anyone may take and release a lock in a loop.
func (r *inhibitRegistry) storeFailedLocked(id uint32, err error) {
	if r.storeFailing {
		return
	}
	r.storeFailing = true
	fmt.Fprintf(os.Stderr, "slinit-logind: inhibitor %d will not survive a restart, nor will others until one can be saved: %v\n", id, err)
}

// chargeLocked counts a saved state file against its uid.
func (r *inhibitRegistry) chargeLocked(in *inhibitor, size int) {
	if r.stored == nil {
		r.stored = map[uint32]int{}
	}
	in.stateSize = size
	r.stored[in.UID] += size
}

// saveLocked writes lock in's state file, data: a temporary file
// renamed over the name, so a reader never sees half of one.
func (r *inhibitRegistry) saveLocked(in *inhibitor, data []byte) error {
	tmp := ".#" + inhibitStateName(in.ID)
	_ = unix.Unlinkat(r.dirfd, tmp, 0)
	fd, err := unix.Openat(r.dirfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), tmp)
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = unix.Renameat(r.dirfd, tmp, r.dirfd, inhibitStateName(in.ID))
	}
	if werr != nil {
		_ = unix.Unlinkat(r.dirfd, tmp, 0)
	}
	return werr
}

// unlinkLocked removes lock id's files.
func (r *inhibitRegistry) unlinkLocked(id uint32) {
	if r.dirfd < 0 {
		return
	}
	_ = unix.Unlinkat(r.dirfd, inhibitStateName(id), 0)
	_ = unix.Unlinkat(r.dirfd, inhibitFIFOName(id), 0)
}

// load reloads the locks a previous daemon left, as systemd's
// manager_enumerate_inhibitors and inhibitor_load: each FIFO's read end
// is reopened, and a lock whose holder has since let go — no writer
// left — is dropped now rather than counted until something notices.
// At most limit() locks are loaded, each counted against its user's
// budget. Everything that is not a lock that could be loaded is
// removed. It returns how many were loaded.
func (r *inhibitRegistry) load() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.dirfd < 0 {
		return 0
	}
	dfd, err := unix.Openat(r.dirfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0
	}
	d := os.NewFile(uintptr(dfd), "inhibitors")
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-logind: reading the inhibitor store: %v\n", err)
		return 0
	}

	var ids []uint32
	refs := map[uint32]bool{}
	for _, name := range names {
		base, ext, _ := strings.Cut(name, ".")
		n, err := strconv.ParseUint(base, 10, 32)
		canonical := err == nil && n > 0 && strconv.FormatUint(n, 10) == base
		switch {
		case canonical && ext == "json":
			ids = append(ids, uint32(n))
		case canonical && ext == "ref":
			refs[uint32(n)] = true
		default:
			_ = unix.Unlinkat(r.dirfd, name, 0)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	loaded := 0
	for _, id := range ids {
		delete(refs, id)
		if id > r.next {
			r.next = id
		}
		if uint64(len(r.m)) >= r.limitLocked() {
			fmt.Fprintf(os.Stderr, "slinit-logind: inhibitor %d dropped: maximum number of inhibitors (%d) reached\n",
				id, r.limitLocked())
			r.unlinkLocked(id)
			continue
		}
		in, size, err := r.loadOneLocked(id)
		if err != nil {
			fmt.Fprintf(os.Stderr, "slinit-logind: inhibitor %d not reloaded: %v\n", id, err)
			r.unlinkLocked(id)
			continue
		}
		if in == nil {
			r.unlinkLocked(id) // released while we were down
			continue
		}
		r.m[id] = in
		r.chargeLocked(in, size)
		go r.waitRelease(in)
		loaded++
	}
	for id := range refs { // a FIFO with no state file
		_ = unix.Unlinkat(r.dirfd, inhibitFIFOName(id), 0)
	}
	return loaded
}

// loadOneLocked reads lock id back, with its state file's size. A nil
// lock with no error is one whose holder has let go.
func (r *inhibitRegistry) loadOneLocked(id uint32) (*inhibitor, int, error) {
	owner := uint32(inhibitStoreOwner())
	jfd, err := unix.Openat(r.dirfd, inhibitStateName(id), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, 0, err
	}
	jf := os.NewFile(uintptr(jfd), inhibitStateName(id))
	defer jf.Close()
	var st unix.Stat_t
	if err := unix.Fstat(jfd, &st); err != nil {
		return nil, 0, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != owner {
		return nil, 0, errors.New("state is not a regular file of ours")
	}
	if st.Size > inhibitStateMax {
		return nil, 0, fmt.Errorf("state file is %d bytes, more than %d", st.Size, inhibitStateMax)
	}
	data, err := io.ReadAll(io.LimitReader(jf, inhibitStateMax+1))
	if err != nil {
		return nil, 0, err
	}
	if len(data) > inhibitStateMax {
		return nil, 0, errors.New("state file grew past its limit")
	}
	var s inhibitorState
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, 0, err
	}
	if s.ID != id {
		return nil, 0, fmt.Errorf("state says id %d", s.ID)
	}
	for _, v := range []string{s.What, s.Who, s.Why, s.Mode} {
		if len(v) > inhibitStringMax {
			return nil, 0, errors.New("a string is longer than an Inhibit call allows")
		}
	}
	if err := checkInhibitArgs(s.What, s.Mode); err != nil {
		return nil, 0, err
	}
	// A pid that has been reused names someone else: forget it, as
	// systemd does when the pidfd id no longer matches.
	if s.PID != 0 && s.PIDFDID != 0 && pidfdID(s.PID) != s.PIDFDID {
		s.PID, s.PIDFDID = 0, 0
	}

	rfd, err := unix.Openat(r.dirfd, inhibitFIFOName(id), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, 0, fmt.Errorf("reopening its FIFO: %w", err)
	}
	if err := unix.Fstat(rfd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFIFO ||
		st.Uid != owner || st.Mode&0o077 != 0 {
		unix.Close(rfd)
		return nil, 0, errors.New("its FIFO is not a FIFO of ours, mode 0600")
	}
	// systemd's inhibitor_load opens and closes a writer here too. On
	// Linux that only matters when no writer held the FIFO as the reader
	// opened (fifo_open then withholds the hangup until one comes), and
	// that case is a lock already released, which fifoWriterGone drops.
	if fifoWriterGone(rfd) {
		unix.Close(rfd)
		return nil, 0, nil
	}
	return &inhibitor{
		ID: id, What: s.What, Who: s.Who, Why: s.Why, Mode: s.Mode,
		UID: s.UID, PID: s.PID, PIDFDID: s.PIDFDID, Since: time.UnixMicro(s.SinceUSec),
		ourEnd: os.NewFile(uintptr(rfd), inhibitFIFOName(id)),
	}, len(data), nil
}

// fifoWriterGone reports whether no writer holds the FIFO whose
// non-blocking read end is fd: a read returns EOF rather than EAGAIN.
// Bytes a client wrote are not a release, and are drained (a pipe holds
// at most a megabyte, so the loop is bounded).
func fifoWriterGone(fd int) bool {
	buf := make([]byte, 4096)
	for i := 0; i < 1024; i++ {
		n, err := unix.Read(fd, buf)
		switch {
		case err == unix.EINTR:
			continue
		case err != nil:
			return false // EAGAIN: a writer is there
		case n == 0:
			return true
		}
	}
	return false
}
