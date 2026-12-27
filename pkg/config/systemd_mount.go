package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/autofs"
	"github.com/sunlightlinux/slinit/pkg/fstab"
	"github.com/sunlightlinux/slinit/pkg/mounts"
	"github.com/sunlightlinux/slinit/pkg/unitname"
)

// .mount, .automount and .swap units.
//
// Each is a service of its own, under its whole name: srv-data.mount is the
// service "srv-data.mount", which slinitctl starts, stops and enables as
// any other. A .mount or .swap unit is a scripted service whose command and
// stop-command are slinit-mount's one-shot commands, which run mount(8),
// umount(8), swapon(8) and swapoff(8) as systemd does (src/core/mount.c,
// swap.c). A .automount unit is slinit-mount's daemon for that one mount
// point; it reads what to mount from the .mount unit beside it.
//
// [Unit] and [Install] are read as a .service's. The dependencies systemd
// adds by itself are these here:
//
//   - the mount units on the way to the mount point and to a What= that is
//     a path: depends-on, where such units are in /etc or /run; /etc/fstab's
//     mount points on the way are checked at the start (assert-mounts-for);
//   - the device: slinit has no device units, so the start waits for the
//     node to appear, 90 s as DefaultDeviceTimeoutSec=;
//   - local-fs-pre.target and remote-fs-pre.target: after the services that
//     go by the names in sdFilesystemServices, which mount /etc/fstab's;
//   - network-online.target for a network filesystem or _netdev: waits-for
//     the first of sdNetworkServices there is.

// sdFilesystemServices are the names a service that makes the root
// filesystem writable and mounts /etc/fstab goes by: slinit-init-maker's,
// Sunlight's, the LSB facility's and OpenRC's.
var sdFilesystemServices = []string{"root-rw", "system-mounts", "filesystems", "local-fs", "localmount"}

// sdNetworkServices are the names of the service that has the network up,
// the best first.
var sdNetworkServices = []string{"network-online", "network", "net-online", "net"}

// Systemd's default for both is 90 s. The stop is shorter so that it ends
// before a shutdown does without it (--emergency-timeout, 90 s).
const (
	sdMountTimeout     = 90
	sdMountStopTimeout = 60
	sdDeviceTimeout    = 90
)

// sdMount is a .mount, .automount or .swap unit as read.
type sdMount struct {
	suffix  string // ".mount", ".automount", ".swap"
	section string // "Mount", "Automount", "Swap"

	what, where, fstype, options string
	timeout                      int // seconds, 0 for none
	dirMode                      string
	sloppy, lazy, force, rwOnly  bool
	priority                     string
	idle                         int // TimeoutIdleSec=, seconds
	extra                        string

	defaultDeps bool // DefaultDependencies=
}

// mountUnitSuffix is the suffix of a unit name of one of the three types,
// or "".
func mountUnitSuffix(unit string) string {
	switch ext := filepath.Ext(unit); ext {
	case ".mount", ".automount", ".swap":
		if len(unit) > len(ext) {
			return ext
		}
	}
	return ""
}

func newSdMount(suffix string) *sdMount {
	m := &sdMount{suffix: suffix, timeout: sdMountTimeout, dirMode: "0755", defaultDeps: true}
	m.section = strings.ToUpper(suffix[1:2]) + suffix[2:]
	return m
}

// network reports a mount or a swap that needs the network
// (mount_is_network).
func (m *sdMount) network() bool {
	return m.hasOption("_netdev") || mounts.IsNetwork(m.fstype)
}

func (m *sdMount) hasOption(names ...string) bool {
	return slices.ContainsFunc(strings.Split(m.options, ","), func(o string) bool {
		name, _, _ := strings.Cut(o, "=")
		return slices.Contains(names, name)
	})
}

func (m *sdMount) bind() bool {
	return m.fstype == "bind" || m.fstype == "rbind" || m.hasOption("bind", "rbind")
}

// apply reads one assignment of the unit's own section. val is as written:
// systemd unquotes none of these.
func (m *sdMount) apply(cfg *SystemdConfig, section, key, val string) []SystemdWarning {
	if section != m.section {
		if section != "" && !strings.HasPrefix(section, "X-") {
			return []SystemdWarning{{"WARN", fmt.Sprintf("[%s] %s= ignored: not a section of a %s unit", section, key, m.suffix)}}
		}
		return nil
	}
	ignored := func(why string) []SystemdWarning {
		return []SystemdWarning{{"WARN", fmt.Sprintf("[%s] %s=%s ignored, as systemd ignores it: %s", section, key, val, why)}}
	}
	text := func(dst *string) []SystemdWarning {
		v, warns := expandSpecifiers(cfg, key, val)
		if len(warns) == 0 {
			*dst = v
		}
		return warns
	}
	seconds := func(dst *int) []SystemdWarning {
		us, ok := sdTimespanUsec(val)
		if val != "" && !ok {
			return ignored("no time span")
		}
		*dst = int(min((us+999_999)/1_000_000, uint64(maxConfigDuration/1_000_000_000)))
		return nil
	}
	switch m.section + "." + key {
	case "Mount.What", "Swap.What":
		return text(&m.what)
	case "Mount.Where", "Automount.Where":
		where := ""
		if warns := text(&where); len(warns) > 0 {
			return warns
		}
		if where != "" && (where[0] != '/' || slices.Contains(strings.Split(where, "/"), "..")) {
			return ignored("not a normalized absolute path")
		}
		m.where = where
	case "Mount.Type":
		return text(&m.fstype)
	case "Mount.Options", "Swap.Options":
		return text(&m.options)
	case "Automount.ExtraOptions":
		return text(&m.extra)
	case "Mount.TimeoutSec", "Swap.TimeoutSec":
		if val == "" {
			m.timeout = sdMountTimeout
			return nil
		}
		return seconds(&m.timeout)
	case "Automount.TimeoutIdleSec":
		return seconds(&m.idle)
	case "Mount.DirectoryMode", "Automount.DirectoryMode":
		if n, err := strconv.ParseUint(val, 8, 32); val != "" && (err != nil || n > 0o7777) {
			return ignored("no octal mode")
		} else if val == "" {
			m.dirMode = "0755"
		} else {
			m.dirMode = fmt.Sprintf("%04o", n)
		}
	case "Mount.SloppyOptions":
		return setBool(&m.sloppy, cfg.svcName, key, val)
	case "Mount.LazyUnmount":
		return setBool(&m.lazy, cfg.svcName, key, val)
	case "Mount.ForceUnmount":
		return setBool(&m.force, cfg.svcName, key, val)
	case "Mount.ReadWriteOnly":
		return setBool(&m.rwOnly, cfg.svcName, key, val)
	case "Swap.Priority":
		n, err := strconv.Atoi(val)
		if val != "" && (err != nil || n < -1 || n > 32767) {
			return ignored("no priority from -1 to 32767")
		}
		m.priority = val
	default:
		return []SystemdWarning{{"WARN", fmt.Sprintf("[%s] %s=%s not carried: slinit reads the settings of the mount alone, "+
			"not those of the environment mount(8) runs in", section, key, val)}}
	}
	return nil
}

// sdAPIMounts are the mount points systemd refuses a unit for
// (mount_point_is_api, mount_point_ignore): the kernel's own, there before
// any service.
var sdAPIMounts = []string{
	"/proc", "/sys", "/dev", "/sys/kernel/security", "/sys/fs/smackfs", "/dev/shm", "/dev/pts", "/run",
	"/sys/fs/cgroup", "/sys/fs/pstore", "/sys/firmware/efi/efivars", "/sys/fs/bpf",
	"/sys/fs/selinux", "/dev/console", "/proc/kmsg", "/proc/sys", "/proc/sys/kernel/random/boot_id",
}

// verify settles the unit's path and checks it against the unit's name, as
// mount_verify, automount_verify and swap_verify do.
func (m *sdMount) verify(unit string) error {
	path, key := &m.where, "Where"
	if m.suffix == ".swap" {
		path, key = &m.what, "What"
	}
	if *path == "" {
		p, err := unitname.PathUnescape(strings.TrimSuffix(unit, m.suffix))
		if err != nil {
			return fmt.Errorf("%s= is not set and the unit's name is no path", key)
		}
		*path = p
	}
	of := *path
	if m.suffix == ".swap" {
		of = autofs.UdevNode(of)
	}
	if !filepath.IsAbs(of) {
		return fmt.Errorf("%s=%s is not an absolute path", key, *path)
	}
	name, err := unitname.FromPath(of, m.suffix)
	if err != nil {
		return fmt.Errorf("%s=%s: %v", key, *path, err)
	}
	if name != unit {
		return fmt.Errorf("%s=%s does not match the unit's name, which would be %s; systemd refuses the unit too", key, *path, name)
	}
	if m.suffix == ".swap" {
		if of == *path {
			*path = filepath.Clean(of)
		}
		return nil
	}
	*path = filepath.Clean(of)
	switch {
	case *path == "/":
		return fmt.Errorf("the root filesystem is mounted before slinit runs")
	case slices.Contains(sdAPIMounts, *path), strings.HasPrefix(*path, "/sys/fs/cgroup/"), underPath(*path, "/run/host"):
		return fmt.Errorf("%s=%s is an API filesystem's, mounted already; systemd refuses the unit too", key, *path)
	}
	if m.suffix == ".mount" && m.what == "" {
		return fmt.Errorf("What= is missing; systemd refuses the unit too")
	}
	return nil
}

func underPath(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

// extrinsic reports a mount outside the usual start and shutdown order
// (fstab_is_extrinsic).
func (m *sdMount) extrinsic() bool {
	return slices.Contains([]string{"/", "/usr", "/etc"}, m.where) || m.hasOption("x-initrd.mount") ||
		slices.ContainsFunc([]string{"/run/initramfs", "/run/nextroot", "/proc", "/sys", "/dev"},
			func(d string) bool { return underPath(m.where, d) })
}

// convertMountUnit converts the .mount, .automount or .swap unit at abs.
func convertMountUnit(cfg *SystemdConfig, abs, unit string, unitDirs []string) (*SystemdConfig, []SystemdWarning, error) {
	texts, read, warns, err := readUnitAndDropins(cfg.sources, cfg.scope, abs, unitDirs, unit)
	if err != nil {
		return nil, nil, fmt.Errorf("read: %w", err)
	}
	m := newSdMount(mountUnitSuffix(unit))
	cfg.mount = m
	cfg.svcName, cfg.specUnit, cfg.unitPath, cfg.unitDirs = unit, unit, abs, unitDirs
	cfg.svcType, cfg.unitType, cfg.restart = "scripted", "oneshot", "no"
	cfg.startTimeoutSet = true
	if err := ValidateServiceName(unit); err != nil {
		return nil, nil, err
	}

	pre, post := 0, 0
	for _, text := range texts {
		warns = append(warns, parseSystemdFile(cfg, text, &pre, &post)...)
	}
	if err := m.verify(unit); err != nil {
		return nil, nil, err
	}
	// systemd stops no unit because what pulled it in has stopped. slinit
	// stops any service then, but here that would unmount a filesystem that
	// is in use, or that was mounted by hand before.
	if v, _ := cfg.hasMapped("stop-when-unneeded"); v != "yes" {
		cfg.setMapped("stop-when-unneeded", "never")
	}
	switch m.suffix {
	case ".mount":
		m.mountService(cfg)
	case ".swap":
		m.swapService(cfg)
	case ".automount":
		w, err := m.automountService(cfg)
		if err != nil {
			return nil, nil, err
		}
		warns = append(warns, w...)
	}
	if cfg.description == "" {
		cfg.description = m.where
		if m.suffix == ".swap" {
			cfg.description = m.what
		}
	}
	warns = append(warns, m.implicitMounts(cfg)...)
	if m.defaultDeps && !m.extrinsic() && !cfg.scope.IsUser() {
		cfg.mountOrder = &mountOrder{network: m.network(), fs: m.suffix != ".swap" || !strings.HasPrefix(autofs.UdevNode(m.what), "/dev/")}
		if !cfg.live {
			warns = append(warns, cfg.mountOrder.note())
		}
	}
	warns = append(warns, finishSystemdUnit(cfg)...)
	if !cfg.live {
		warns = append(warns, openLoops(cfg)...)
	}

	if applied := read[1:]; len(applied) > 0 {
		warns = append(warns, SystemdWarning{"NOTE", "drop-ins applied: " + strings.Join(applied, " ")})
		cfg.comments = append(cfg.comments, "With drop-ins: "+strings.Join(applied, " "))
	}
	return finishConversion(cfg, abs, warns)
}

// command is a slinit command line of slinit-mount's.
func (m *sdMount) command(words ...string) foldCmd {
	argv := []string{slinitMountPath()}
	for _, w := range words {
		argv = append(argv, literalDollars(w))
	}
	value, _ := slinitCommandValue(argv)
	return foldCmd{argv: argv, value: value}
}

// slinitMountPath is where slinit-mount is: beside the program that reads
// the unit, or in a system directory. A var for tests.
var slinitMountPath = func() string {
	dirs := []string{"/usr/bin", "/usr/sbin", "/bin", "/sbin", "/usr/local/bin", "/usr/local/sbin"}
	if self, err := os.Executable(); err == nil {
		dirs = append([]string{filepath.Dir(self)}, dirs...)
	}
	for _, d := range dirs {
		p := filepath.Join(d, "slinit-mount")
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return "/usr/bin/slinit-mount"
}

func (cfg *SystemdConfig) setCommands(start, stop foldCmd) {
	cfg.command, cfg.commandAll, cfg.commandArgv = start.value, []foldCmd{start}, start.argv
	if stop.value != "" {
		cfg.stopCommand, cfg.stopAll = stop.value, []foldCmd{stop}
	}
}

// setTimeouts bounds the start, with the time a device may take to appear,
// and the stop.
func (m *sdMount) setTimeouts(cfg *SystemdConfig, device bool) {
	start, stop := m.timeout, m.timeout
	if m.timeout == sdMountTimeout {
		stop = sdMountStopTimeout
	}
	if device && start > 0 {
		start += sdDeviceTimeout
	}
	cfg.startTimeout, cfg.stopTimeout = strconv.Itoa(start), strconv.Itoa(stop)
}

// onDevice reports a source that is a device's (mount_add_device_dependencies).
func (m *sdMount) onDevice() bool {
	node := autofs.UdevNode(m.what)
	return !m.bind() && strings.HasPrefix(node, "/dev/") && node != "/dev/root" && node != "/dev/nfs"
}

// mountFlags are the options of slinit-mount's mount and automount for the
// mount itself; modeFlag names that of the directory mode.
func (m *sdMount) mountFlags(modeFlag string) []string {
	var f []string
	if m.sloppy {
		f = append(f, "-s")
	}
	if m.rwOnly {
		f = append(f, "-w")
	}
	if m.fstype != "" {
		f = append(f, "-t", m.fstype)
	}
	if m.options != "" {
		f = append(f, "-o", m.options)
	}
	if m.dirMode != "0755" {
		f = append(f, modeFlag, m.dirMode)
	}
	if m.onDevice() {
		f = append(f, "--device-timeout", strconv.Itoa(sdDeviceTimeout))
	}
	return f
}

func (m *sdMount) mountService(cfg *SystemdConfig) {
	args := append(m.mountFlags("-m"), "--", m.what, m.where)
	umount := []string{"umount"}
	if m.lazy {
		umount = append(umount, "-l")
	}
	if m.force {
		umount = append(umount, "-f")
	}
	cfg.setCommands(m.command(append([]string{"mount"}, args...)...), m.command(append(umount, "--", m.where)...))
	cfg.setMapped("reload-command", m.command(append([]string{"mount", "--remount"}, args...)...).value)
	m.setTimeouts(cfg, m.onDevice())
}

func (m *sdMount) swapService(cfg *SystemdConfig) {
	options := m.options
	if m.priority != "" && !m.hasOption("pri") {
		options = strings.TrimPrefix(options+",pri="+m.priority, ",")
	}
	args := []string{"swapon"}
	if options != "" {
		args = append(args, "-o", options)
	}
	if m.onDevice() {
		args = append(args, "--device-timeout", strconv.Itoa(sdDeviceTimeout))
	}
	cfg.setCommands(m.command(append(args, "--", m.what)...), m.command("swapoff", "--", m.what))
	m.setTimeouts(cfg, m.onDevice())
}

// automountService reads the .mount unit the automount is for, which must
// be there, and has the daemon mount what it says.
func (m *sdMount) automountService(cfg *SystemdConfig) ([]SystemdWarning, error) {
	unit := strings.TrimSuffix(cfg.svcName, ".automount") + ".mount"
	path := cfg.mountUnitFile(unit)
	if path == "" {
		return nil, fmt.Errorf("there is no %s for it to mount; systemd refuses the unit too", unit)
	}
	mnt, warns, err := cfg.readMountUnit(path, unit)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", unit, err)
	}
	for _, o := range strings.Split(m.extra, ",") {
		if name, _, _ := strings.Cut(o, "="); slices.Contains([]string{"fd", "pgrp", "minproto", "maxproto", "direct", "indirect"}, name) {
			return nil, fmt.Errorf("ExtraOptions= may not contain %s; systemd refuses the unit too", name)
		}
	}
	if m.extra != "" {
		warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("[Automount] ExtraOptions=%s not carried", m.extra)})
	}
	args := append([]string{"automount"}, mnt.mountFlags("--mount-mode")...)
	if m.dirMode != "0755" {
		args = append(args, "-m", m.dirMode)
	}
	if m.idle > 0 {
		args = append(args, "--idle", strconv.Itoa(m.idle))
	}
	if mnt.timeout > 0 {
		limit := mnt.timeout
		if mnt.onDevice() {
			limit += sdDeviceTimeout
		}
		args = append(args, "--mount-timeout", strconv.Itoa(limit))
	}
	cfg.setCommands(m.command(append(args, "--ready-fd", "3", "--", mnt.what, m.where)...), foldCmd{})
	cfg.svcType, cfg.unitType, cfg.restart = "process", "exec", "on-failure"
	cfg.setMapped("ready-notification", "pipefd:3")
	// What the mount needs, the automount waits for: it is mounted by the
	// daemon, not by the service of the .mount unit.
	m.what, m.fstype, m.options = mnt.what, mnt.fstype, mnt.options
	return append(warns, SystemdWarning{"NOTE", unit + " read: slinit-mount mounts it at the first access, whatever " +
		"else its [Unit] asks for, and the service " + unit + " stays stopped"}), nil
}

// readMountUnit reads the unit at path for its mount alone, and checks it.
func (cfg *SystemdConfig) readMountUnit(path, unit string) (*sdMount, []SystemdWarning, error) {
	texts, _, warns, err := readUnitAndDropins(cfg.sources, cfg.scope, path, cfg.unitDirs, unit)
	if err != nil {
		return nil, warns, err
	}
	m := newSdMount(mountUnitSuffix(unit))
	other := &SystemdConfig{scope: cfg.scope, live: cfg.live, svcName: unit, specUnit: unit, unitPath: path, unitDirs: cfg.unitDirs}
	for _, text := range texts {
		section := ""
		for _, raw := range joinSystemdLines(text) {
			line := strings.TrimSpace(raw)
			if strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			if s := sectionRe().FindStringSubmatch(line); s != nil {
				section = s[1]
			} else if kv := kvRe().FindStringSubmatch(line); kv != nil && section == m.section {
				warns = append(warns, m.apply(other, section, kv[1], strings.TrimSpace(kv[2]))...)
			}
		}
	}
	return m, warns, m.verify(unit)
}

// mountUnitFile is the file of a unit the service of that name is read
// from, "" where there is none, it is masked, or a slinit description has
// the name.
func (cfg *SystemdConfig) mountUnitFile(unit string) string {
	path := firstUnitEntry(unit, append(slices.Clone(cfg.unitDirs), filepath.Dir(cfg.unitPath)))
	if path == "" || !IsSystemdUnit(path) || systemdUnitMasked(path) || cfg.isUnit != nil && !cfg.isUnit(unit) {
		return ""
	}
	return path
}

// mountUnitsOn are the mount units on the way to path, the ones systemd
// would order a unit with RequiresMountsFor=path after. One systemd would
// not load is left out.
//
// Those of a package are apart, and start nothing: systemd would mount them,
// but a machine that has run without may have files in the directory, which
// a mount hides (a packaged tmp.mount, over a /tmp in use). One for a mount
// point /etc/fstab has too is not even among them: systemd takes the
// entry's, and here the services that mount /etc/fstab see to it.
func mountUnitsOn(cfg *SystemdConfig, path string) (units, packaged []string) {
	for p := filepath.Clean(path); filepath.IsAbs(p) && p != "/"; p = filepath.Dir(p) {
		unit, err := unitname.FromPath(p, ".mount")
		if err != nil || unit == cfg.svcName || slices.Contains(units, unit) {
			continue
		}
		file := cfg.mountUnitFile(unit)
		if file == "" || packagedUnit(file) && inFstab(p) {
			continue
		}
		if f, _ := cfg.mountUnitLoads(unit); f == "" {
			continue
		}
		if packagedUnit(file) {
			packaged = append(packaged, unit)
		} else {
			units = append(units, unit)
		}
	}
	return units, packaged
}

// packagedUnit reports a unit in another directory than the administrator's
// and the running system's.
func packagedUnit(path string) bool {
	return !slices.ContainsFunc(sdAdminDirs, func(d string) bool { return underPath(path, d) })
}

var sdAdminDirs = []string{"/etc", "/run"} // for tests

var sdFstabPath = fstab.DefaultPath // for tests

func inFstab(where string) bool {
	entries, err := fstab.ReadFile(sdFstabPath)
	return err == nil && slices.ContainsFunc(entries, func(e fstab.Entry) bool {
		return e.VFSType != "swap" && filepath.Clean(e.File) == where
	})
}

// finishMountsFor adds the mount units of /etc and /run on the way to the
// paths of RequiresMountsFor= and WantsMountsFor=, which mapRequiresMountsFor and
// mapWantsMountsFor have made checks of /etc/fstab's mount points.
func finishMountsFor(cfg *SystemdConfig) []SystemdWarning {
	if cfg.probe {
		return nil
	}
	var warns []SystemdWarning
	for _, u := range cfg.packagedMounts {
		if !slices.Contains(cfg.before, u) && !slices.Contains(cfg.after, u) {
			cfg.after = append(cfg.after, u)
		}
	}
	add := func(key, path, setting string, list *[]string) {
		units, packaged := mountUnitsOn(cfg, path)
		// Where something else starts them, this unit still comes after:
		// what it wrote before the mount would be hidden by it.
		cfg.after = append(cfg.after, packaged...)
		for _, u := range packaged {
			if !slices.Contains(cfg.depends, u) && !slices.Contains(cfg.waitsFor, u) {
				warns = append(warns, packagedMountNote(key+"="+path, u, setting))
			}
		}
		for _, u := range units {
			if slices.Contains(cfg.depends, u) || slices.Contains(*list, u) {
				continue
			}
			*list = append(*list, u)
			warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s=%s: %s %s, a mount unit on the way", key, path, setting, u)})
		}
	}
	for _, c := range cfg.conditions {
		if c.name == "assert-mounts-for" {
			add("RequiresMountsFor", strings.ReplaceAll(c.value, "$$", "$"), "depends-on:", &cfg.depends)
		}
	}
	if v, ok := cfg.hasMapped("wants-mounts-for"); ok {
		for _, p := range strings.Fields(v) {
			n := len(cfg.waitsFor)
			add("WantsMountsFor", p, "waits-for:", &cfg.waitsFor)
			cfg.after = append(cfg.after, cfg.waitsFor[n:]...)
		}
	}
	return warns
}

// implicitMounts is RequiresMountsFor= for what the unit is on: the
// directory above the mount point, a source that is a path, a swap file.
func (m *sdMount) implicitMounts(cfg *SystemdConfig) []SystemdWarning {
	var paths []string
	if m.where != "" {
		paths = append(paths, filepath.Dir(m.where))
	}
	if m.suffix != ".automount" && strings.HasPrefix(m.what, "/") && !strings.HasPrefix(m.what, "/dev/") &&
		(m.bind() || m.hasOption("loop") || !m.network()) {
		paths = append(paths, filepath.Clean(m.what))
	}
	for _, p := range paths {
		c := condDir{"assert-mounts-for", literalDollars(p)}
		if p != "/" && !slices.Contains(cfg.conditions, c) {
			cfg.conditions = append(cfg.conditions, c)
		}
	}
	return nil
}

// mountRefs handles the .mount, .automount and .swap units a dependency
// setting of any unit names, and returns the other names, for applyUnitKey.
// One that the loader reads as a service becomes that dependency, under its
// whole name. One there is no unit of (a mount of /etc/fstab alone, -.mount,
// which slinit does not mount), a masked one and one that does not load stay
// among the others, which leaves them out with a note.
//
// A package's is not started for the unit, as in mountUnitsOn: the unit only
// comes after it.
func (cfg *SystemdConfig) mountRefs(key, val string) (string, []SystemdWarning) {
	var list *[]string
	pulls := "" // the setting that starts the other unit
	switch key {
	case "After":
		list = &cfg.after
	case "Before":
		list = &cfg.before
	case "PartOf":
		list = &cfg.partOf
	case "Requires", "RequiresOverridable", "BindsTo", "BindTo":
		list, pulls = &cfg.depends, "depends-on:"
	case "Wants":
		list, pulls = &cfg.waitsFor, "waits-for:"
	default:
		return val, nil
	}
	if cfg.probe {
		return val, nil
	}
	var rest []string
	var warns []SystemdWarning
	for _, u := range strings.Fields(val) {
		if mountUnitSuffix(u) == "" || u == cfg.svcName {
			rest = append(rest, u)
			continue
		}
		file, where := cfg.mountUnitLoads(u)
		switch {
		case file == "":
			rest = append(rest, u)
		case pulls != "" && packagedUnit(file):
			if slices.Contains(cfg.packagedMounts, u) {
				continue
			}
			cfg.packagedMounts = append(cfg.packagedMounts, u)
			// The services that mount /etc/fstab see to one it has.
			if where == "" || !inFstab(where) {
				warns = append(warns, packagedMountNote(key+"="+u, u, pulls))
			}
		default:
			if !slices.Contains(*list, u) {
				*list = append(*list, u)
			}
			if key == "BindsTo" || key == "BindTo" {
				cfg.bindsTo = append(cfg.bindsTo, u)
			}
		}
	}
	return strings.Join(rest, " "), warns
}

// mountUnitLoads is the file of a mount, automount or swap unit that loads
// as a service, and its mount point; "" where it does not.
func (cfg *SystemdConfig) mountUnitLoads(unit string) (file, where string) {
	file = cfg.mountUnitFile(unit)
	if file == "" {
		return "", ""
	}
	m, _, err := cfg.readMountUnit(file, unit)
	if err != nil {
		return "", ""
	}
	// All that refuses it when it is loaded: its name, its [Unit] settings,
	// the .mount unit beside a .automount.
	probe := &SystemdConfig{scope: cfg.scope, live: cfg.live, isUnit: cfg.isUnit, sources: cfg.sources, noLoops: true, probe: true}
	if _, _, err := convertMountUnit(probe, file, unit, cfg.unitDirs); err != nil {
		return "", ""
	}
	return file, m.where
}

// packagedMountNote says that unit, a package's, is not started for the
// setting that asks for it, and what to add to have it.
func packagedMountNote(setting, unit, add string) SystemdWarning {
	why := "the mount would hide what is in the directory now"
	if strings.HasSuffix(unit, ".swap") {
		why = "a package's file alone does not change the swap of a running system"
	}
	return SystemdWarning{"NOTE", fmt.Sprintf("%s: %s, a package's unit, comes before it but is not started for it, "+
		"as systemd would: %s. To have it, add `%s %s`", setting, unit, why, add, unit)}
}

// mountOrder is what a mount or swap unit is ordered after by default, by
// the names of services the loader has to look for.
type mountOrder struct {
	network bool // sdNetworkServices
	fs      bool // sdFilesystemServices
}

func (o *mountOrder) note() SystemdWarning {
	msg := "add `after:` with the service that mounts /etc/fstab"
	if o.network {
		msg += " and `waits-for:` with the one that has the network up"
	}
	return SystemdWarning{"NOTE", msg + " — systemd orders the unit after them by itself, as slinit does when it reads the unit directly"}
}

// orderMountUnit adds desc's mountOrder. Only services there are count; a
// loop it would close is opened like that of any other unit (ordercycle.go).
func (dl *DirLoader) orderMountUnit(desc *ServiceDescription, name string) {
	o := desc.mountOrder
	if o == nil {
		return
	}
	if o.fs {
		for _, n := range sdFilesystemServices {
			if n != name && !slices.Contains(desc.After, n) && dl.descriptionExists(n) {
				desc.After = append(desc.After, n)
			}
		}
	}
	if o.network {
		for _, n := range sdNetworkServices {
			if dl.descriptionExists(n) {
				if !slices.Contains(desc.WaitsFor, n) {
					desc.WaitsFor = append(desc.WaitsFor, n)
				}
				if !slices.Contains(desc.After, n) {
					desc.After = append(desc.After, n)
				}
				break
			}
		}
	}
}
