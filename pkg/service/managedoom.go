package service

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ManagedOOM is systemd's ManagedOOM*= subset (systemd.resource-control(5)),
// acted on by the monitor in oomd.go rather than by a systemd-oomd
// daemon: managed-oom-memory-pressure, managed-oom-memory-pressure-limit,
// managed-oom-memory-pressure-duration, managed-oom-swap and
// managed-oom-preference. The zero value is systemd's default: nothing
// monitored, the oomd.conf limits, no preference.
type ManagedOOM struct {
	// MemoryPressure kills the service's cgroup when its memory
	// pressure (full avg10) stays above the limit for the duration.
	MemoryPressure ManagedOOMMode
	// MemoryPressureLimit is the limit in hundredths of a percent
	// (permyriad, 0..10000). 0 is the default, 60%, as systemd's
	// ManagedOOMMemoryPressureLimit=0% is.
	MemoryPressureLimit int
	// MemoryPressureDuration is how long the pressure has to stay above
	// the limit; 0 is the default, 30s. At least 1s when set.
	MemoryPressureDuration time.Duration
	// Swap makes the service a candidate for the system-wide swap kill.
	Swap ManagedOOMMode
	// Preference orders the candidates: avoid goes last, omit never.
	Preference ManagedOOMPreference
}

// Monitored reports whether the monitor watches the service at all.
func (m ManagedOOM) Monitored() bool {
	return m.MemoryPressure == ManagedOOMKill || m.Swap == ManagedOOMKill
}

// EffectiveLimit is the memory pressure limit in permyriad, the default
// filled in.
func (m ManagedOOM) EffectiveLimit() int {
	if m.MemoryPressureLimit <= 0 {
		return DefaultManagedOOMMemoryPressureLimit
	}
	return m.MemoryPressureLimit
}

// EffectiveDuration is the memory pressure duration, the default filled
// in.
func (m ManagedOOM) EffectiveDuration() time.Duration {
	if m.MemoryPressureDuration <= 0 {
		return DefaultManagedOOMMemoryPressureDuration
	}
	return m.MemoryPressureDuration
}

// The oomd.conf(5) defaults, which slinit has no file for: the limits a
// unit does not override.
const (
	// DefaultManagedOOMMemoryPressureLimit is DefaultMemoryPressureLimit=60%.
	DefaultManagedOOMMemoryPressureLimit = 6000
	// DefaultManagedOOMMemoryPressureDuration is
	// DefaultMemoryPressureDurationSec=30s.
	DefaultManagedOOMMemoryPressureDuration = 30 * time.Second
	// ManagedOOMSwapUsedLimit is SwapUsedLimit=90%: the swap kill acts
	// once both memory and swap are more than this full.
	ManagedOOMSwapUsedLimit = 9000
	// MinManagedOOMMemoryPressureDuration is systemd's floor for
	// ManagedOOMMemoryPressureDurationSec=.
	MinManagedOOMMemoryPressureDuration = time.Second
)

// ManagedOOMMode is ManagedOOMSwap= and ManagedOOMMemoryPressure=.
type ManagedOOMMode uint8

const (
	// ManagedOOMAuto is systemd's auto: the cgroup's data is not used.
	// systemd can still kill such a unit for an ancestor slice set to
	// kill; slinit has no such slices, so auto is off.
	ManagedOOMAuto ManagedOOMMode = iota
	// ManagedOOMKill monitors the cgroup and kills it.
	ManagedOOMKill
)

func (m ManagedOOMMode) String() string {
	if m == ManagedOOMKill {
		return "kill"
	}
	return "auto"
}

// ParseManagedOOMMode takes auto or kill, as systemd's
// managed_oom_mode_from_string.
func ParseManagedOOMMode(s string) (ManagedOOMMode, error) {
	switch strings.TrimSpace(s) {
	case "auto":
		return ManagedOOMAuto, nil
	case "kill":
		return ManagedOOMKill, nil
	}
	return 0, fmt.Errorf("invalid value %q (expected auto or kill)", s)
}

// ManagedOOMPreference is ManagedOOMPreference=.
type ManagedOOMPreference uint8

const (
	ManagedOOMPreferenceNone ManagedOOMPreference = iota
	// ManagedOOMPreferenceAvoid is killed only when no other candidate is.
	ManagedOOMPreferenceAvoid
	// ManagedOOMPreferenceOmit is never killed by the monitor.
	ManagedOOMPreferenceOmit
)

func (p ManagedOOMPreference) String() string {
	switch p {
	case ManagedOOMPreferenceAvoid:
		return "avoid"
	case ManagedOOMPreferenceOmit:
		return "omit"
	}
	return "none"
}

// ParseManagedOOMPreference takes none, avoid or omit.
func ParseManagedOOMPreference(s string) (ManagedOOMPreference, error) {
	switch strings.TrimSpace(s) {
	case "none":
		return ManagedOOMPreferenceNone, nil
	case "avoid":
		return ManagedOOMPreferenceAvoid, nil
	case "omit":
		return ManagedOOMPreferenceOmit, nil
	}
	return 0, fmt.Errorf("invalid value %q (expected none, avoid or omit)", s)
}

// ParsePercentPermyriad parses a percentage between 0% and 100%
// inclusive, with at most two decimals ("60%", "12.5%", "33.33%"), into
// hundredths of a percent. The sign is required, as systemd's
// parse_permyriad requires one of its signs.
func ParsePercentPermyriad(s string) (int, error) {
	v := strings.TrimSpace(s)
	num, ok := strings.CutSuffix(v, "%")
	if !ok {
		return 0, fmt.Errorf("invalid percentage %q (expected a value such as 60%% or 12.5%%)", s)
	}
	whole, frac, dotted := strings.Cut(num, ".")
	if whole == "" || !allDigits(whole) || (dotted && (frac == "" || len(frac) > 2 || !allDigits(frac))) {
		return 0, fmt.Errorf("invalid percentage %q (expected 0%% to 100%%, at most two decimals)", s)
	}
	if len(whole) > 3 {
		return 0, fmt.Errorf("percentage %q is above 100%%", s)
	}
	w, _ := strconv.Atoi(whole)
	f := 0
	if dotted {
		f, _ = strconv.Atoi(frac)
		if len(frac) == 1 {
			f *= 10
		}
	}
	r := w*100 + f
	if r > 10000 {
		return 0, fmt.Errorf("percentage %q is above 100%%", s)
	}
	return r, nil
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// FormatPermyriad renders hundredths of a percent as "60.00%", the form
// systemd prints them in.
func FormatPermyriad(p int) string {
	return fmt.Sprintf("%d.%02d%%", p/100, p%100)
}

// ParseManagedOOMDuration parses managed-oom-memory-pressure-duration:
// a duration with a unit ("30s", "1m30s"), at least 1s, as systemd's
// config_parse_managed_oom_mem_pressure_duration_sec wants it.
func ParseManagedOOMDuration(s string) (time.Duration, error) {
	d, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q (expected a value with a unit, such as 30s)", s)
	}
	if d < MinManagedOOMMemoryPressureDuration {
		return 0, fmt.Errorf("duration %q is below the minimum of 1s", s)
	}
	return d, nil
}

// SetManagedOOM records the managed-oom-* settings. They take effect at
// the next start: the monitor copies them when the service starts.
func (sr *ServiceRecord) SetManagedOOM(m ManagedOOM) { sr.managedOOM = m }

// ManagedOOM reports the managed-oom-* settings.
func (sr *ServiceRecord) ManagedOOM() ManagedOOM { return sr.managedOOM }

// ManagedOOMKills reports how many times the monitor killed the service
// since it was loaded, and the time and reason of the last kill. The
// monitor writes them under queueMu; read them under it.
func (sr *ServiceRecord) ManagedOOMKills() (n uint64, last time.Time, detail string) {
	return sr.managedOOMKills, sr.managedOOMLast, sr.managedOOMLastDetail
}
