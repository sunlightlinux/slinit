package config

import (
	"fmt"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// systemd-oomd's per-unit settings (systemd.resource-control(5)) map to
// slinit's managed-oom-* (pkg/service/oomd.go), which PID 1 acts on
// itself. OOMRules= names rulesets in oomd's rules.d, which slinit has
// no counterpart for.
func sdRegisterManagedOOM() {
	registerService("ManagedOOMMemoryPressure", resScalar("managed-oom-memory-pressure", false, convManagedOOMMode))
	registerService("ManagedOOMSwap", resScalar("managed-oom-swap", false, convManagedOOMMode))
	registerService("ManagedOOMMemoryPressureLimit", resScalar("managed-oom-memory-pressure-limit", false, convManagedOOMLimit))
	registerService("ManagedOOMMemoryPressureDurationSec",
		resScalar("managed-oom-memory-pressure-duration", false, convManagedOOMDuration))
	registerService("ManagedOOMPreference", resScalar("managed-oom-preference", false, convManagedOOMPreference))
	sdServiceNoEquivalent["OOMRules"] = sdGap{why: "slinit has no oomd rulesets (oomd.conf(5) rules.d); " +
		"managed-oom-memory-pressure and managed-oom-swap are the per-service kills it has"}
	registerFinisher(finishManagedOOM)
}

// An empty value is the default in systemd, which for the modes and the
// preference is also what slinit leaves unset.
func convManagedOOMMode(v string) (string, []SystemdWarning, error) {
	if v == "" || v == "auto" {
		return "", nil, nil
	}
	m, err := service.ParseManagedOOMMode(v)
	if err != nil {
		return "", nil, err
	}
	return m.String(), nil, nil
}

func convManagedOOMPreference(v string) (string, []SystemdWarning, error) {
	if v == "" || v == "none" {
		return "", nil, nil
	}
	p, err := service.ParseManagedOOMPreference(v)
	if err != nil {
		return "", nil, err
	}
	return p.String(), nil, nil
}

// convManagedOOMLimit takes parse_permyriad's forms (%, ‰, ‱) and writes
// percent with two decimals. 0% is systemd's "use the default", as is
// an empty value.
func convManagedOOMLimit(v string) (string, []SystemdWarning, error) {
	if v == "" {
		return "", nil, nil
	}
	p, ok, err := sdPermyriad(v, true)
	if err != nil {
		return "", nil, err
	}
	if !ok {
		return "", nil, fmt.Errorf("%q is not a percentage", v)
	}
	if p == 0 {
		return "", nil, nil
	}
	return service.FormatPermyriad(p), nil, nil
}

// convManagedOOMDuration: at least 1s and finite, or systemd ignores it.
func convManagedOOMDuration(v string) (string, []SystemdWarning, error) {
	if v == "" {
		return "", nil, nil
	}
	if v == "infinity" {
		return "", nil, fmt.Errorf("must be at least 1s and less than infinity")
	}
	usec, ok := sdTimespanUsec(v)
	if !ok {
		return "", nil, fmt.Errorf("invalid time span %q", v)
	}
	if usec < 1_000_000 {
		return "", nil, fmt.Errorf("must be at least 1s and less than infinity")
	}
	return fmt.Sprintf("%dus", usec), nil, nil
}

// finishManagedOOM drops the kills of a unit without slice= or cgroup=:
// slinit refuses to load managed-oom on a cgroup that is not the
// service's own, which systemd gives every service. The unit is kept
// loadable and the operator told what to add.
func finishManagedOOM(cfg *SystemdConfig) []SystemdWarning {
	var on []string
	for _, k := range []string{"managed-oom-memory-pressure", "managed-oom-swap"} {
		if v, ok := cfg.hasMapped(k); ok && v == "kill" {
			on = append(on, k)
		}
	}
	if len(on) == 0 {
		return nil
	}
	if _, ok := cfg.hasMapped("slice"); ok {
		return nil
	}
	if _, ok := cfg.hasMapped("cgroup"); ok {
		return nil
	}
	for _, k := range on {
		cfg.dropMapped(k)
	}
	return []SystemdWarning{{"WARN", strings.Join(on, " and ") + " = kill dropped: the managed-oom monitor needs " +
		"a cgroup of the service's own, which systemd gives every service; add Slice= to the unit (or slice = system.slice " +
		"to the slinit service) to keep it"}}
}
