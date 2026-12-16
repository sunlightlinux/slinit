package process

import (
	"errors"
	"syscall"
)

// IsShortage reports whether err says that slinit or the system was out
// of descriptors or memory at that moment: the call told nothing about
// the file or process it was made for, and the same call can succeed a
// little later.
func IsShortage(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) ||
		errors.Is(err, syscall.ENOMEM) || errors.Is(err, syscall.ENOBUFS)
}
