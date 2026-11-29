package config

import (
	"math"
	"time"
)

// SystemdTimespan parses a systemd time span ("30min", "1h 30s", "250ms",
// a bare number of seconds), for the tools outside this package that read
// systemd's configuration files.
func SystemdTimespan(v string) (time.Duration, bool) {
	us, ok := sdTimespanUsec(v)
	if !ok || us > uint64(math.MaxInt64/int64(time.Microsecond)) {
		return 0, false
	}
	return time.Duration(us) * time.Microsecond, true
}
