package process

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
)

// The stored descriptors over a soft reboot: the outgoing image leaves
// copies of them open over the execve, with a list of whose they are in a
// sealed memfd, and gives the new one the memfd's number.

// StoredFDsOption is slinit's option for that number.
const StoredFDsOption = "stored-fds"

// Bounds on the search of KnowsStoredFDs: far more than a slinit has, or its
// disk takes.
const (
	knowsMaxSize = 256 << 20
	knowsMaxTime = 10 * time.Second
)

// KnowsStoredFDs reports whether the slinit at path takes StoredFDsOption,
// that is, whether the name is in the file. An older one ignores the option,
// and its services would inherit the descriptors: the socket's owner then
// finds its address in use until the machine is rebooted.
func KnowsStoredFDs(path string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0) // no wait for a FIFO's writer
	if err != nil {
		return false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return false
	}
	return containsText(io.LimitReader(f, knowsMaxSize), StoredFDsOption, time.Now().Add(knowsMaxTime))
}

// containsText reports whether text is in what r gives until the deadline.
func containsText(r io.Reader, text string, deadline time.Time) bool {
	buf := make([]byte, 256<<10)
	kept := 0 // the end of the block before, where text may begin
	for time.Now().Before(deadline) {
		n, err := r.Read(buf[kept:])
		if bytes.Contains(buf[:kept+n], []byte(text)) {
			return true
		}
		if err != nil {
			return false
		}
		kept = copy(buf, buf[max(kept+n-len(text)+1, 0):kept+n])
	}
	return false
}

// Carried is what CarryFDs has prepared for the next image: the copies and
// the memfd with their list. All are close-on-exec until Inherit.
type Carried struct {
	list int
	fds  []int
}

// carriedFD is one descriptor in that list.
type carriedFD struct {
	Service string `json:"service"`
	Name    string `json:"name"`
	FD      int    `json:"fd"`
	NoPoll  bool   `json:"no_poll,omitempty"`
}

const carrySeals = unix.F_SEAL_SEAL | unix.F_SEAL_SHRINK | unix.F_SEAL_GROW | unix.F_SEAL_WRITE

// CarryFDs copies the descriptors in stores, by service, for the program
// that is executed next. It returns nil when there is nothing to pass. With
// an error besides a result, some are not passed.
func CarryFDs(stores map[string][]FDStoreEntry) (*Carried, error) {
	var list []carriedFD
	var errs []error
	for svc, entries := range stores {
		for _, e := range entries {
			fd, err := unix.FcntlInt(e.File.Fd(), unix.F_DUPFD_CLOEXEC, 3)
			if err != nil {
				errs = append(errs, fmt.Errorf("service '%s': stored fd %q: %w", svc, e.Name, err))
				continue
			}
			list = append(list, carriedFD{svc, e.Name, fd, e.NoPoll})
		}
	}
	if len(list) == 0 {
		return nil, errors.Join(errs...)
	}
	c := &Carried{list: -1}
	for _, e := range list {
		c.fds = append(c.fds, e.FD)
	}
	var err error
	if c.list, err = carryList(list); err != nil {
		c.Close()
		return nil, errors.Join(append(errs, err)...)
	}
	return c, errors.Join(errs...)
}

// List is the memfd's number, for TakeCarriedFDs in the next image.
func (c *Carried) List() int { return c.list }

// FDs are the numbers of the copies, none for a nil Carried and one that is
// closed.
func (c *Carried) FDs() []int {
	if c == nil {
		return nil
	}
	return c.fds
}

// Inherit says whether what is executed gets the descriptors. With yes, for
// the exec itself only: the caller holds syscall.ForkLock, or a child started
// meanwhile would have them too.
func (c *Carried) Inherit(yes bool) error {
	flags := unix.FD_CLOEXEC
	if yes {
		flags = 0
	}
	var errs []error
	for _, fd := range append([]int{c.list}, c.fds...) {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, flags); err != nil {
			errs = append(errs, fmt.Errorf("stored fd %d: %w", fd, err))
		}
	}
	return errors.Join(errs...)
}

// Close closes them all, without waiting for a close that takes long. A nil
// Carried and one that is closed have none.
func (c *Carried) Close() {
	if c == nil {
		return
	}
	var closer unixsock.FDCloser
	for _, fd := range c.fds {
		closer.CloseFD(fd)
	}
	if c.list >= 0 {
		unix.Close(c.list)
	}
	c.list, c.fds = -1, nil
}

func carryList(list []carriedFD) (int, error) {
	data, err := json.Marshal(list)
	if err != nil {
		return -1, err
	}
	fd, err := unix.MemfdCreate("slinit-stored-fds", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING|unix.MFD_NOEXEC_SEAL)
	if err == unix.EINVAL { // before Linux 6.3
		fd, err = unix.MemfdCreate("slinit-stored-fds", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	}
	if err != nil {
		return -1, fmt.Errorf("memfd for the stored fds: %w", err)
	}
	for off := 0; off < len(data); {
		n, err := unix.Pwrite(fd, data[off:], int64(off))
		if err != nil {
			unix.Close(fd)
			return -1, fmt.Errorf("list of the stored fds: %w", err)
		}
		off += n
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, carrySeals); err != nil {
		unix.Close(fd)
		return -1, fmt.Errorf("list of the stored fds: %w", err)
	}
	return fd, nil
}

// TakeCarriedFDs takes over what CarryFDs of the previous image left, given
// the memfd's number, and closes the memfd. To be called before any child
// is started. A number that is not such a memfd's is left alone.
func TakeCarriedFDs(fd int) (map[string][]FDStoreEntry, error) {
	if seals, err := unix.FcntlInt(uintptr(fd), unix.F_GET_SEALS, 0); err != nil || seals&carrySeals != carrySeals {
		return nil, fmt.Errorf("descriptor %d is no list of stored fds", fd)
	}
	unix.CloseOnExec(fd) // it came over the exec
	f := os.NewFile(uintptr(fd), "stored-fds")
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	var list []carriedFD
	if err := json.NewDecoder(io.NewSectionReader(f, 0, st.Size)).Decode(&list); err != nil {
		return nil, fmt.Errorf("list of the stored fds: %w", err)
	}
	stores := make(map[string][]FDStoreEntry)
	seen := map[int]bool{fd: true}
	var closer unixsock.FDCloser
	var errs []error
	for _, c := range list {
		if c.FD < 3 || seen[c.FD] {
			errs = append(errs, fmt.Errorf("service '%s': stored fd %q: bad number %d", c.Service, c.Name, c.FD))
			continue
		}
		seen[c.FD] = true
		if _, err := unix.FcntlInt(uintptr(c.FD), unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
			errs = append(errs, fmt.Errorf("service '%s': stored fd %q: %w", c.Service, c.Name, err))
			continue
		}
		file, err := closer.File(c.FD)
		if err != nil {
			errs = append(errs, fmt.Errorf("service '%s': stored fd %q: %w", c.Service, c.Name, err))
			continue
		}
		stores[c.Service] = append(stores[c.Service], FDStoreEntry{Name: c.Name, File: file, NoPoll: c.NoPoll})
	}
	return stores, errors.Join(errs...)
}
