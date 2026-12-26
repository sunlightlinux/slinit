package process

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
)

// The stored descriptors over a soft reboot: the outgoing image leaves
// copies of them open over the execve, with a list of whose they are in a
// sealed memfd, and gives the new one the memfd's number.

// carriedFD is one descriptor in that list.
type carriedFD struct {
	Service string `json:"service"`
	Name    string `json:"name"`
	FD      int    `json:"fd"`
	NoPoll  bool   `json:"no_poll,omitempty"`
}

const carrySeals = unix.F_SEAL_SEAL | unix.F_SEAL_SHRINK | unix.F_SEAL_GROW | unix.F_SEAL_WRITE

// CarryFDs copies the descriptors in stores, by service, for the program
// that is executed next, and returns the number of the memfd with their
// list, or -1 when there is nothing to pass. To be called right before the
// exec: a child started after it would get them all. With an error besides
// a number, some are not passed.
func CarryFDs(stores map[string][]FDStoreEntry) (int, error) {
	var list []carriedFD
	var errs []error
	for svc, entries := range stores {
		for _, e := range entries {
			// The copy is not close-on-exec, unlike the original.
			fd, err := unix.FcntlInt(e.File.Fd(), unix.F_DUPFD, 3)
			if err != nil {
				errs = append(errs, fmt.Errorf("service '%s': stored fd %q: %w", svc, e.Name, err))
				continue
			}
			list = append(list, carriedFD{svc, e.Name, fd, e.NoPoll})
		}
	}
	if len(list) == 0 {
		return -1, errors.Join(errs...)
	}
	fd, err := carryList(list)
	if err != nil {
		for _, c := range list {
			unix.Close(c.FD)
		}
		return -1, errors.Join(append(errs, err)...)
	}
	return fd, errors.Join(errs...)
}

func carryList(list []carriedFD) (int, error) {
	data, err := json.Marshal(list)
	if err != nil {
		return -1, err
	}
	fd, err := unix.MemfdCreate("slinit-stored-fds", unix.MFD_ALLOW_SEALING|unix.MFD_NOEXEC_SEAL)
	if err == unix.EINVAL { // before Linux 6.3
		fd, err = unix.MemfdCreate("slinit-stored-fds", unix.MFD_ALLOW_SEALING)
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
	unix.CloseOnExec(fd)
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
