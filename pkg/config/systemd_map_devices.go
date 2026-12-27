package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/bpfbind"
	"github.com/sunlightlinux/slinit/pkg/bpfdev"
	"github.com/sunlightlinux/slinit/pkg/bpfiface"
	"github.com/sunlightlinux/slinit/pkg/bpfip"
)

// DevicePolicy= and DeviceAllow= map onto device-policy and
// device-allow, the same eBPF device filter (pkg/bpfdev builds the
// program systemd's bpf-devices.c builds). Both confine: a value slinit
// cannot take refuses the unit. The filter goes on a cgroup of the
// service's own, which systemd gives every service; a unit with neither
// Slice= nor a cgroup of its own gets slice = system.slice, systemd's
// default for a service, as the loader refuses the filter without one.

func sdRegisterDevices() {
	registerService("DevicePolicy", sdRule{key: "device-policy", class: sdConfine,
		conv: func(val string) (string, []SystemdWarning, error) {
			if strings.TrimSpace(trimQuotes(val)) == "" {
				// systemd logs an empty value and keeps the previous.
				return "", []SystemdWarning{{"NOTE", "DevicePolicy= empty: ignored, as systemd ignores it"}}, nil
			}
			p, err := bpfdev.ParsePolicy(trimQuotes(val))
			if err != nil {
				return "", nil, err
			}
			// auto too, so a drop-in relaxing an earlier strict wins.
			return string(p), nil, nil
		}})
	registerService("DeviceAllow", sdRule{custom: mapDeviceAllow})
	registerService("IPAddressAllow", sdRule{custom: mapIPAddressList})
	registerService("IPAddressDeny", sdRule{custom: mapIPAddressList})
	registerService("SocketBindAllow", sdRule{custom: mapSocketBind})
	registerService("SocketBindDeny", sdRule{custom: mapSocketBind})
	registerService("RestrictNetworkInterfaces", sdRule{custom: mapRestrictInterfaces})
	registerService("BindNetworkInterface", sdRule{custom: mapBindInterface})
	registerFinisher(finishDeviceFilter)
	registerFinisher(finishMountsFor)
	registerUnit("RequiresMountsFor", sdRule{custom: mapRequiresMountsFor})
	registerUnit("WantsMountsFor", sdRule{custom: mapWantsMountsFor})
}

// mapDeviceAllow: each assignment adds an entry, an empty one clears the
// list; the entry has a space in it, so each is a line of its own.
func mapDeviceAllow(cfg *SystemdConfig, key, val string) []SystemdWarning {
	v := strings.TrimSpace(trimQuotes(val))
	if v == "" {
		cfg.dropMapped("device-allow")
		return nil
	}
	// systemd expands the specifiers of the device word (unit_full_printf
	// in config_parse_device_allow), so /dev/%N is the unit's own node;
	// the access word has none.
	var warns []SystemdWarning
	dev, access := v, ""
	if i := strings.IndexAny(v, " \t"); i >= 0 {
		dev, access = v[:i], v[i:]
	}
	if strings.Contains(dev, "%") {
		dev, warns = expandSpecifiers(cfg, key, dev)
		v = dev + access
	}
	if _, err := bpfdev.ParseAllow(v); err != nil {
		secRefuse(cfg, key, val, err)
		return nil
	}
	cfg.mapped = append(cfg.mapped, kvPair{"device-allow", v})
	return warns
}

// mapIPAddressList: IPAddressAllow= / IPAddressDeny= onto
// ip-address-allow / -deny (pkg/bpfip, systemd's bpf-firewall.c
// program); each assignment adds, an empty one clears.
func mapIPAddressList(cfg *SystemdConfig, key, val string) []SystemdWarning {
	slinitKey := "ip-address-allow"
	if key == "IPAddressDeny" {
		slinitKey = "ip-address-deny"
	}
	v := strings.TrimSpace(trimQuotes(val))
	if v == "" {
		cfg.dropMapped(slinitKey)
		return nil
	}
	// systemd skips a word it cannot parse, with a warning. Skipping
	// one of IPAddressAllow= only drops more, so it is skipped here
	// too; one of IPAddressDeny= would let through what the unit
	// meant to keep out, so it refuses the unit.
	var kept []string
	var warns []SystemdWarning
	for _, w := range strings.Fields(v) {
		if _, err := bpfip.ParseList(w); err != nil {
			if key == "IPAddressDeny" {
				secRefuse(cfg, key, val, err)
				return nil
			}
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %v; skipped, as systemd skips it", key, err)})
			continue
		}
		kept = append(kept, w)
	}
	if len(kept) > 0 {
		cfg.mapped = append(cfg.mapped, kvPair{slinitKey, strings.Join(kept, " ")})
	}
	return warns
}

// mapSocketBind: SocketBindAllow= / SocketBindDeny= onto
// socket-bind-allow / -deny (pkg/bpfbind); each assignment adds one
// rule, an empty one clears. systemd skips a rule it cannot parse. A
// skipped allow rule only refuses more; a skipped deny rule would let
// through what the unit meant to refuse, so that refuses the unit.
func mapSocketBind(cfg *SystemdConfig, key, val string) []SystemdWarning {
	slinitKey := "socket-bind-allow"
	if key == "SocketBindDeny" {
		slinitKey = "socket-bind-deny"
	}
	v := strings.TrimSpace(trimQuotes(val))
	if v == "" {
		cfg.dropMapped(slinitKey)
		return nil
	}
	if _, err := bpfbind.Parse(v); err != nil {
		if key == "SocketBindDeny" {
			secRefuse(cfg, key, val, err)
			return nil
		}
		return []SystemdWarning{{"WARN", fmt.Sprintf("%s: %v; skipped, as systemd skips it", key, err)}}
	}
	cfg.mapped = append(cfg.mapped, kvPair{slinitKey, v})
	return nil
}

// mapRestrictInterfaces: RestrictNetworkInterfaces= onto
// restrict-network-interfaces, which adds the lines up as systemd does.
// systemd skips a name it cannot take. In a line without "~" that only
// allows less, so it is skipped here too, unless no name is left, which
// in systemd is no filter at all; in one with "~" it would leave open
// what the unit meant to close, so it refuses the unit.
func mapRestrictInterfaces(cfg *SystemdConfig, key, val string) []SystemdWarning {
	v := strings.TrimSpace(val)
	if v == "" {
		cfg.dropMapped("restrict-network-interfaces")
		return nil
	}
	deny, names := bpfiface.Words(v)
	var kept []string
	var warns []SystemdWarning
	for _, n := range names {
		if err := bpfiface.ValidName(n); err != nil {
			if deny {
				secRefuse(cfg, key, val, err)
				return nil
			}
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %v; skipped, as systemd skips it", key, err)})
			continue
		}
		kept = append(kept, n)
	}
	switch {
	case len(names) == 0: // "~" alone: no name, and nothing asked
		return []SystemdWarning{{"WARN", fmt.Sprintf("%s=%s names no interface: ignored, as systemd does", key, val)}}
	case len(kept) == 0:
		secRefuse(cfg, key, val, errors.New("none of its names is a network interface's"))
		return nil
	case !deny && strings.HasPrefix(kept[0], "~"):
		// Written first, an interface named "~eth0" would make a deny-list.
		secRefuse(cfg, key, val, errSDLateInvert)
		return nil
	}
	out := strings.Join(kept, " ")
	if deny {
		out = "~" + out
	}
	cfg.mapped = append(cfg.mapped, kvPair{"restrict-network-interfaces", out})
	return warns
}

// mapBindInterface: BindNetworkInterface= onto bind-network-interface.
// systemd ignores a name it cannot take, and the service then talks on
// every interface; here that refuses the unit.
func mapBindInterface(cfg *SystemdConfig, key, val string) []SystemdWarning {
	v, warns := expandSpecifiers(cfg, key, strings.TrimSpace(trimQuotes(val)))
	if v == "" {
		cfg.dropMapped("bind-network-interface")
		return warns
	}
	if err := bpfiface.ValidName(v); err != nil {
		secRefuse(cfg, key, val, err)
		return warns
	}
	cfg.takeBackRefusals(key) // this name replaces the one before
	cfg.setMapped("bind-network-interface", v)
	return warns
}

// finishDeviceFilter gives a unit with a device or IP filter a cgroup
// of its own: the slice systemd puts the unit in, as cgroupSlice does
// for the resource settings (app.slice for a user instance).
func finishDeviceFilter(cfg *SystemdConfig) []SystemdWarning {
	warns := protectClockDevices(cfg)
	if w := privateDevicesUnfiltered(cfg); len(w) > 0 {
		warns = w // the same filter is missing: said once
	}
	any := false
	for _, k := range []string{"device-allow", "ip-address-allow", "ip-address-deny", "socket-bind-allow", "socket-bind-deny",
		"restrict-network-interfaces", "bind-network-interface"} {
		if _, ok := cfg.hasMapped(k); ok {
			any = true
		}
	}
	if v, ok := cfg.hasMapped("device-policy"); ok && v != "auto" {
		any = true
	}
	if !any {
		return warns
	}
	if _, ok := cfg.hasMapped("slice"); ok {
		return warns
	}
	if _, ok := cfg.hasMapped("cgroup"); ok {
		return warns
	}
	slice := "system.slice"
	if cfg.scope.IsUser() {
		slice = "app.slice"
	}
	cfg.setMapped("slice", slice)
	cfg.filterSlice = slice
	return append(warns, SystemdWarning{"NOTE", filterSliceNote(slice)})
}

// deviceFiltered reports whether the unit has a device filter: a policy, or
// auto with a device allowed, which is closed.
func deviceFiltered(cfg *SystemdConfig) bool {
	if _, ok := cfg.hasMapped("device-allow"); ok {
		return true
	}
	v, ok := cfg.hasMapped("device-policy")
	return ok && v != "auto"
}

// deviceGapLevel is the level of a warning about a filter systemd has and
// slinit does not: for a service that is not root the nodes' permissions
// remain, which makes it a note.
func deviceGapLevel(cfg *SystemdConfig) string {
	if user, _, _ := strings.Cut(cfg.runAs, ":"); (user != "" && user != "root" && user != "0") || secStateOf(cfg).dyn.on {
		return "NOTE"
	}
	return "WARN"
}

// protectClockDevices is the DeviceAllow=char-rtc r that systemd adds with
// ProtectClock= (unit_patch_contexts). Beside a filter of the unit's own it
// lets the service read the clock; without one it makes DevicePolicy=auto
// into closed, so that a service that only asks for ProtectClock= opens no
// disk either. slinit's protect-clock has no filter, and that is said. A user
// instance attaches none, nor does systemd's.
func protectClockDevices(cfg *SystemdConfig) []SystemdWarning {
	on := false
	for _, kv := range cfg.mapped { // each line is there, and the last one counts
		if kv.key == "protect-clock" {
			on = kv.value == "yes"
		}
	}
	if !on || cfg.scope.IsUser() {
		return nil
	}
	if deviceFiltered(cfg) {
		cfg.mapped = append(cfg.mapped, kvPair{"device-allow", "char-rtc r"})
		return nil
	}
	return []SystemdWarning{{deviceGapLevel(cfg), "ProtectClock=yes: slinit keeps the service from setting the clock, but does not " +
		"add the device filter systemd adds with it, so one that runs as root can still open the host's devices, its disks too; " +
		"DevicePolicy=closed in the unit adds the filter"}}
}

// privateDevicesUnfiltered warns of a unit whose PrivateDevices= brings
// systemd's device filter along: unit_patch_contexts turns DevicePolicy=
// auto into closed. slinit's private-devices is the /dev alone. With
// DeviceAllow= there is a filter here too. With RootDirectory= the /dev is
// not made either, and secFinish warns of that. A user instance cannot
// attach a filter, systemd's no more than this one: nothing is missing
// there, and a DevicePolicy= would keep the service from starting.
func privateDevicesUnfiltered(cfg *SystemdConfig) []SystemdWarning {
	if cfg.scope.IsUser() {
		return nil
	}
	if v, ok := cfg.hasMapped("private-devices"); !ok || v != "yes" || strings.TrimSpace(cfg.chroot) != "" {
		return nil
	}
	if deviceFiltered(cfg) {
		return nil
	}
	return []SystemdWarning{{deviceGapLevel(cfg), "PrivateDevices=yes: slinit gives the service a private /dev but not the device " +
		"filter systemd adds, so one that runs as root can still open a host device it reaches elsewhere; " +
		"DevicePolicy=closed in the unit adds the filter"}}
}

func filterSliceNote(slice string) string {
	return "slice = " + slice + ": the device, IP and bind filters go on a cgroup of the " +
		"service's own, which systemd gives every service under " + slice
}

// dropFilterSlice is dropImpliedSlice for the slice finishDeviceFilter
// added: properties mapped on their own make no unit, and the cgroup is
// the caller's. Left among the lines it followed, and so replaced,
// slinitctl run's own --slice.
func dropFilterSlice(cfg *SystemdConfig, warns []SystemdWarning) []SystemdWarning {
	if cfg.filterSlice == "" {
		return warns
	}
	slice := cfg.filterSlice
	cfg.filterSlice = ""
	cfg.dropMapped("slice")
	out := warns[:0]
	for _, w := range warns {
		if w.Level == "NOTE" && w.Msg == filterSliceNote(slice) {
			w = SystemdWarning{"WARN", "device, IP and bind filters are attached to a cgroup of the service's own: " +
				"they need slice= or cgroup= (systemd gives every service one), and the service does not load without"}
		}
		out = append(out, w)
	}
	return out
}

// mapWantsMountsFor: WantsMountsFor=, the weak RequiresMountsFor=:
// systemd wants the mounts on the way to each path and orders the unit
// after them, and starts it when one is missing. wants-mounts-for logs
// a mount point /etc/fstab names on the way that is not mounted at the
// start, and starts the service all the same. An empty assignment
// clears the list.
func mapWantsMountsFor(cfg *SystemdConfig, key, val string) []SystemdWarning {
	v := strings.TrimSpace(trimQuotes(val))
	if v == "" {
		cfg.dropMapped("wants-mounts-for")
		return nil
	}
	var kept []string
	words, out := systemdPathWords(key, val)
	for _, w := range words {
		p, ok, w2 := systemdPath(key, w, false)
		out = append(out, w2...)
		if !ok {
			continue
		}
		kept = append(kept, p) // systemdPath refuses a "$"
	}
	if len(kept) == 0 {
		return out
	}
	cfg.appendMapped("wants-mounts-for", strings.Join(kept, " "))
	return append(out, SystemdWarning{"NOTE", key + "=" + v + " → wants-mounts-for: slinit mounts nothing for a " +
		"service and its boot graph orders the mounts; the start logs a mount point /etc/fstab names on the way " +
		"that is not mounted by then, and goes on, as systemd starts the unit without it"})
}

// mapRequiresMountsFor: systemd pulls in the mounts on the way to each
// path and orders the unit after them. slinit mounts nothing for a
// service; assert-mounts-for checks at each start that the /etc/fstab
// mount points on the way are mounted, and fails the start when one is
// not, rather than let the service write into the directory under it.
// An empty assignment clears the list.
func mapRequiresMountsFor(cfg *SystemdConfig, key, val string) []SystemdWarning {
	v := strings.TrimSpace(trimQuotes(val))
	if v == "" {
		kept := cfg.conditions[:0]
		for _, c := range cfg.conditions {
			if c.name != "assert-mounts-for" {
				kept = append(kept, c)
			}
		}
		cfg.conditions = kept
		return nil
	}
	words, warns := systemdPathWords(key, val)
	kept := false
	for _, w := range words {
		p, ok, w2 := systemdPath(key, w, false)
		warns = append(warns, w2...)
		if !ok {
			continue
		}
		kept = true
		c := condDir{"assert-mounts-for", strings.ReplaceAll(p, "$", "$$")}
		if !slices.Contains(cfg.conditions, c) {
			cfg.conditions = append(cfg.conditions, c)
		}
	}
	if !kept {
		return warns // each path left out says why
	}
	return append(warns, SystemdWarning{"NOTE", key + "=" + v + " → assert-mounts-for: slinit mounts nothing for a " +
		"service, so the start fails if a mount point /etc/fstab names on the way is not mounted by then"})
}
