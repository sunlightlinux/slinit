package util

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ParseDuration parses a duration string in seconds (decimal).
func ParseDuration(s string) (time.Duration, error) {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid duration: %w", err)
	}
	return time.Duration(f * float64(time.Second)), nil
}

// ParseSignal parses a signal name (e.g., "SIGTERM", "TERM") or number.
func ParseSignal(s string) (syscall.Signal, error) {
	signals := map[string]syscall.Signal{
		"SIGHUP":  syscall.SIGHUP,
		"SIGINT":  syscall.SIGINT,
		"SIGQUIT": syscall.SIGQUIT,
		"SIGKILL": syscall.SIGKILL,
		"SIGTERM": syscall.SIGTERM,
		"SIGUSR1": syscall.SIGUSR1,
		"SIGUSR2": syscall.SIGUSR2,
		"SIGCONT": syscall.SIGCONT,
		"SIGSTOP": syscall.SIGSTOP,
		// SIGINFO is BSD-only; on Linux it does not exist.
	}

	upper := strings.ToUpper(s)
	if sig, ok := signals[upper]; ok {
		return sig, nil
	}
	if sig, ok := signals["SIG"+upper]; ok {
		return sig, nil
	}

	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("unknown signal: %s", s)
	}
	return syscall.Signal(n), nil
}

// ParseID parses a numeric uid or gid. numeric is false if s is not a
// number (look it up as a name then). A number that is not an id is an
// error: cut to 32 bits 4294967296 is root, and 4294967295 (-1) means
// "no change" to the kernel.
func ParseID(s string) (id int, numeric bool, err error) {
	if _, err := strconv.ParseInt(s, 10, 64); err != nil && !errors.Is(err, strconv.ErrRange) {
		return -1, false, nil
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil || n == math.MaxUint32 {
		return -1, true, fmt.Errorf("%s is not a valid id", s)
	}
	return int(n), true, nil
}
