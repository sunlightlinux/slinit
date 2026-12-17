package process

import (
	"errors"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// Some things slinit must be able to do with its descriptor table full:
// kill what a stopped service left in its cgroup, thaw a service, and take
// the machine down. Each needs a descriptor for a moment, so a few are
// held back for them.

// reserveSize is more than one because a freed descriptor is open to
// everybody: a listener waiting to accept can take the first ones given
// up. It also covers what running the shutdown hook opens at once.
const reserveSize = 16

// reserveRefillDelay is how long after a failed refill the next one is
// tried. A test changes it.
var reserveRefillDelay = time.Second

type descriptorReserve struct {
	mu      sync.Mutex
	held    bool // the reserve is kept full
	pending bool // a refill is due
	fds     []int
}

var reserve descriptorReserve

// HoldDescriptorReserve opens the reserve. slinit calls it as it starts;
// without it WithDescriptorReserve only runs its function.
func HoldDescriptorReserve() {
	reserve.mu.Lock()
	defer reserve.mu.Unlock()
	reserve.held = true
	reserve.refillLocked()
}

// ReleaseDescriptorReserve gives the whole reserve up for good, for the
// shutdown: the hook, the mount table and the sync child then find
// descriptors.
func ReleaseDescriptorReserve() {
	reserve.mu.Lock()
	defer reserve.mu.Unlock()
	reserve.held = false
	for reserve.giveUpLocked() {
	}
}

// WithDescriptorReserve runs op, and when op fails for want of a
// descriptor runs it again with one of the reserve given up, and so on
// while there are any. op must close what it opens.
func WithDescriptorReserve(op func() error) error {
	err := op()
	if !noDescriptorLeft(err) {
		return err
	}
	reserve.mu.Lock()
	defer reserve.mu.Unlock()
	defer reserve.refillLocked()
	for noDescriptorLeft(err) && reserve.giveUpLocked() {
		err = op()
	}
	return err
}

func noDescriptorLeft(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE)
}

func (r *descriptorReserve) giveUpLocked() bool {
	if len(r.fds) == 0 {
		return false
	}
	last := len(r.fds) - 1
	unix.Close(r.fds[last])
	r.fds = r.fds[:last]
	return true
}

// refillLocked tops the reserve up, and tries again later when it cannot.
func (r *descriptorReserve) refillLocked() {
	for r.held && len(r.fds) < reserveSize {
		// An eventfd needs no file system mounted.
		fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
		if err != nil {
			if !r.pending {
				r.pending = true
				crashguard.Go("process.refillDescriptorReserve", r.refillLater)
			}
			return
		}
		r.fds = append(r.fds, fd)
	}
}

func (r *descriptorReserve) refillLater() {
	time.Sleep(reserveRefillDelay)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending = false
	r.refillLocked()
}
