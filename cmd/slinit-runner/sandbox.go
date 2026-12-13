package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// sandboxSpec is the parsed set of slinit-runner flags that drive the
// filesystem-sandbox setup. Fields mirror their systemd counterparts;
// see slinit-service(5) for user-facing semantics.
type sandboxSpec struct {
	serviceDirs         []serviceDir // --service-dir, with protect-system
	privateTmp          bool
	privateDevices      bool   // privatedev.go
	protectSystem       string // "" | "yes" | "full" | "strict"
	readOnlyPaths       []string
	readWritePaths      []string
	protectHome         string // "" | "yes" | "read-only" | "tmpfs"
	inaccessiblePaths   []string
	noExecPaths         []string
	execPaths           []string
	netnsPath           string   // network-namespace-path (netns.go)
	ipcnsPath           string   // ipc-namespace-path (netns.go)
	protectProc         string   // "" | "noaccess" | "invisible" | "ptraceable"
	procSubset          string   // "" | "pid"
	bindPaths           []string // "src:dst" entries, writable
	bindROPaths         []string // "src:dst" entries, read-only
	temporaryFilesystem []string // "path[:opts]" entries
}

// active reports whether any sandbox knob is set. Used by main() to
// skip the (privileged, ns-clobbering) setup path entirely when nothing
// was requested.
func (s sandboxSpec) active() bool {
	return len(s.serviceDirs) > 0 || s.privateTmp || s.privateDevices ||
		s.protectSystem != "" || len(s.readOnlyPaths) > 0 || len(s.readWritePaths) > 0 ||
		s.protectHome != "" || len(s.inaccessiblePaths) > 0 ||
		len(s.noExecPaths) > 0 || len(s.execPaths) > 0 || s.netnsPath != "" || s.ipcnsPath != "" ||
		s.protectProc != "" || s.procSubset != "" ||
		len(s.bindPaths) > 0 || len(s.bindROPaths) > 0 ||
		len(s.temporaryFilesystem) > 0
}

// applySandbox configures the calling task's mount namespace per spec.
// It assumes the runner has already been clone()'d into a fresh
// CLONE_NEWNS by the parent — the kernel propagates the parent's mounts
// into it, so the first thing this function does is mark them MS_PRIVATE
// so subsequent mount(2) calls don't leak back to the host.
//
// Order of operations (matters):
//  1. Detach the namespace: rec MS_PRIVATE on /, and make the service's
//     own directories mount points while they still have the host's flags
//  2. PrivateTmp — replace /tmp and /var/tmp with fresh tmpfs (so
//     ProtectSystem doesn't have to special-case them)
//  3. ProtectSystem — ro remount of system paths
//  4. ReadWritePaths — punch writable holes through ProtectSystem
//  5. ReadOnlyPaths — additional ro overlays on writable paths
//
// On any failure the sandbox fails closed: a half-applied sandbox is
// indistinguishable from the host filesystem to the service, which is
// exactly the surprise we must not produce.
func applySandbox(s sandboxSpec) (err error) {
	if err := requireProc(); err != nil {
		return err
	}
	// Check first, create after: every configured path is resolved once
	// before anything is made or mounted, so a link the rule refuses
	// fails the start with nothing done. What a later failure leaves
	// (a mount point made for one entry, when the next cannot be
	// mounted) is removed again.
	if err := s.checkPaths(); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			removeCreatedDirs()
		} else {
			forgetCreatedDirs()
		}
	}()
	if err := mountSyscall("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make / private: %w", err)
	}

	// The service's own directories become mount points of their own
	// before anything is made read-only, so that protect-system and
	// protect-home pass over them and they keep the host's flags, the
	// mounts below them included, as systemd binds them before it
	// makes the rest read-only. Bound by descriptor, not by path.
	own, err := bindServiceDirs(s.serviceDirs)
	if err != nil {
		return err
	}
	defer func() {
		for _, d := range own {
			unix.Close(d.fd)
		}
	}()
	var ownPaths []string
	for _, d := range own {
		ownPaths = append(ownPaths, d.real)
	}

	// The network namespace first: the /sys remount it needs is the
	// base the protections below act on.
	if s.netnsPath != "" {
		if err := joinNetworkNamespace(s.netnsPath); err != nil {
			return err
		}
	}

	// Order matches systemd's documented application order: replace
	// virtual filesystems and broad protections first, then layer
	// specific overrides on top. The earlier MS_PRIVATE makes every
	// subsequent mount(2) confined to this namespace.

	// /dev first, as systemd mounts it before the rest.
	if s.privateDevices {
		if err := mountPrivateDev(); err != nil {
			return err
		}
		if err := dropPrivateDevCaps(); err != nil {
			return err
		}
	}

	// After /dev, so a private one does not hide the mqueue it mounts.
	if s.ipcnsPath != "" {
		if err := joinIPCNamespace(s.ipcnsPath); err != nil {
			return err
		}
	}

	// canon maps a configured path to the link-free path it resolved to
	// (mounttarget.go), for the comparisons made further down.
	canon := map[string]string{}
	c := func(p string) string {
		if r, ok := canon[p]; ok {
			return r
		}
		return p
	}

	if s.privateTmp {
		if err := mountPrivateTmpfs("/tmp"); err != nil {
			return err
		}
		if err := mountPrivateTmpfs("/var/tmp"); err != nil {
			return err
		}
	}

	if err := applyProtectHome(s.protectHome, ownPaths); err != nil {
		return err
	}

	// A read-only tmpfs is mounted writable and made read-only after
	// the binds, which may need to create their targets in it (systemd's
	// own TemporaryFileSystem=/var:ro + BindReadOnlyPaths=/var/lib/x).
	type roTmpfs struct {
		path  string
		flags uintptr
	}
	var roLater []roTmpfs
	for _, entry := range s.temporaryFilesystem {
		path, _, _ := strings.Cut(entry, ":")
		real, flags, err := mountTmpfsEntry(entry)
		if err != nil {
			return err
		}
		canon[path] = real
		if flags&unix.MS_RDONLY != 0 {
			roLater = append(roLater, roTmpfs{real, flags})
		}
	}

	// The writable mounts made above stay writable under protect-system,
	// as systemd keeps them.
	var keep []string
	for _, entry := range s.temporaryFilesystem {
		path, _, _ := strings.Cut(entry, ":")
		keep = append(keep, c(path))
	}
	keep = append(keep, ownPaths...)
	if err := applyProtectSystem(s.protectSystem, keep); err != nil {
		return err
	}

	if err := applyProtectProc(s.protectProc, s.procSubset); err != nil {
		return err
	}

	// Bind-mounts: writable first so a read-only overlay later (either
	// from BindReadOnlyPaths or ReadOnlyPaths) can still re-flip the
	// same dst to ro. systemd's order is the same.
	for _, entry := range s.bindPaths {
		src, dst, err := resolveBindEntry(entry)
		if err != nil {
			return err
		}
		_, conf, _ := strings.Cut(entry, ":")
		canon[conf] = dst
		if err := bindMount(src, dst, false); err != nil {
			return err
		}
	}
	// A temporary-filesystem or bind-paths mount above a service
	// directory hides it: bind it again inside, as systemd mounts it on
	// top. Before the read-only remount of a tmpfs, which may need the
	// mount point made, and before the read-only binds that may go below
	// it.
	var covers []string
	for _, e := range s.temporaryFilesystem {
		path, _, _ := strings.Cut(e, ":")
		covers = append(covers, c(path))
	}
	for _, e := range s.bindPaths {
		_, dst, _ := strings.Cut(e, ":")
		covers = append(covers, c(dst))
	}
	if err := rebindHiddenServiceDirs(own, covers); err != nil {
		return err
	}
	// A read-only bind above one of the service's own directories leaves
	// it writable, the deeper path winning as in systemd; one on the
	// directory itself or below it makes it (or that part) read-only.
	for _, entry := range s.bindROPaths {
		src, dst, err := resolveBindEntry(entry)
		if err != nil {
			return err
		}
		_, conf, _ := strings.Cut(entry, ":")
		canon[conf] = dst
		if err := bindMount(src, dst, true, ownBelow(dst, ownPaths)...); err != nil {
			return err
		}
	}
	for _, t := range roLater {
		if err := mountOn("", t.path, "", unix.MS_REMOUNT|unix.MS_BIND|t.flags, ""); err != nil {
			return fmt.Errorf("tmpfs %s read-only: %w", t.path, err)
		}
	}

	// A read-write-path above a read-only mount another directive made
	// leaves it read-only, and so does one on the same path: in systemd
	// the deeper path wins, and of two on one path the read-only one.
	// The writable bind turned back every mount below it that was made
	// read-only, so read-write-paths=/run made /run/user/UID writable
	// under protect-home=read-only.
	var pinned []string
	if s.protectHome == "read-only" {
		for _, h := range []string{"/home", "/root", "/run/user"} {
			real, ok, err := resolveExisting(h)
			if err != nil {
				return fmt.Errorf("protect-home %s: %w", h, err)
			}
			if ok {
				pinned = append(pinned, real)
			}
		}
	}
	for _, entry := range s.bindROPaths {
		_, dst, _ := strings.Cut(entry, ":")
		pinned = append(pinned, c(dst))
	}
	for _, p := range s.readWritePaths {
		real, err := resolvePath(p, false)
		if err != nil {
			return fmt.Errorf("read-write-path %q: %w", p, err)
		}
		canon[p] = real
		if err := bindMount(real, real, false, pinned...); err != nil {
			return fmt.Errorf("read-write-path %q: %w", p, err)
		}
	}

	// A read-write-path below a read-only-path stays a writable hole in
	// it: the deeper path wins, as in systemd. The read-only remount
	// covers the submounts its recursive bind brings along, the
	// read-write binds made just above among them, so they are kept.
	for _, p := range s.readOnlyPaths {
		real, err := resolvePath(p, false)
		if err != nil {
			return fmt.Errorf("read-only-path %q: %w", p, err)
		}
		var holes []string
		for _, rw := range s.readWritePaths {
			if rw := c(rw); rw != real && underAny(rw, []string{real}) {
				holes = append(holes, rw)
			}
		}
		// The service's own directories as well; one on the same path
		// stays read-only, as systemd lets the read-only entry win.
		for _, o := range ownPaths {
			if o != real && underAny(o, []string{real}) {
				holes = append(holes, o)
			}
		}
		if err := bindMount(real, real, true, holes...); err != nil {
			return fmt.Errorf("read-only-path %q: %w", p, err)
		}
	}

	// noexec after read-only, as systemd flips it in a later round
	// (namespace.c's apply_mounts), and before the inaccessible mounts.
	// The sandbox's own noexec mounts stay noexec under an exec path
	// above them, as systemd's deny list keeps every mount it made
	// (namespace.c): a temporary-filesystem asked noexec among them.
	var ownNoexec []string
	for _, entry := range s.temporaryFilesystem {
		if path, opts, _ := strings.Cut(entry, ":"); strings.Contains(","+opts+",", ",noexec,") {
			ownNoexec = append(ownNoexec, c(path))
		}
	}
	if s.privateDevices {
		ownNoexec = append(ownNoexec, "/dev")
	}
	if s.protectProc != "" || s.procSubset != "" {
		ownNoexec = append(ownNoexec, "/proc")
	}
	if err := applyExecPaths(s.noExecPaths, s.execPaths, ownNoexec...); err != nil {
		return err
	}

	// A mount made above one of the service's own directories that
	// still hides it (a bind-read-only-paths from a tree without it) would
	// have the service run without the directory it was given, or with
	// whatever is at that path in what covers it. Refused, as a bind that
	// failed is. An inaccessible path above it is the admin's to set:
	// it hides the directory on purpose, as systemd lets it.
	var exact []string
	for _, e := range append(append([]string{}, s.bindPaths...), s.bindROPaths...) {
		_, dst, _ := strings.Cut(e, ":")
		exact = append(exact, dst, c(dst))
	}
	for _, e := range s.temporaryFilesystem {
		path, _, _ := strings.Cut(e, ":")
		exact = append(exact, path, c(path))
	}
	for _, d := range own {
		if err := checkServiceDirVisible(d, exact); err != nil {
			return err
		}
	}

	// Inaccessible paths come last so an earlier bind cannot
	// accidentally unhide them.
	for _, p := range s.inaccessiblePaths {
		// On "/" the empty mount would be passed under by every absolute
		// path: nothing would be hidden (errRootTarget).
		if real, ok, err := resolveExisting(p); err == nil && ok && real == "/" {
			return fmt.Errorf("inaccessible-path %q: %w", p, errRootTarget)
		}
		if err := mountInaccessible(p); err != nil {
			return fmt.Errorf("inaccessible-path %q: %w", p, err)
		}
	}

	return nil
}

// checkPaths resolves every configured path of s without creating or
// mounting anything, and returns the first refusal. A path that is
// missing passes: its setting creates it, skips it or fails on it later.
// So does one below the destination of a temporary-filesystem or a bind
// of this service: it will be looked up in what is mounted there.
func (s sandboxSpec) checkPaths() error {
	var covers []string
	for _, e := range s.temporaryFilesystem {
		path, _, _ := strings.Cut(e, ":")
		covers = append(covers, filepath.Clean(path))
	}
	for _, e := range append(append([]string{}, s.bindPaths...), s.bindROPaths...) {
		if _, dst, ok := strings.Cut(e, ":"); ok {
			covers = append(covers, filepath.Clean(dst))
		}
	}
	check := func(setting, path string) error {
		if path == "" {
			return nil
		}
		for _, c := range covers {
			if under(filepath.Clean(path), c) {
				return nil
			}
		}
		if _, _, err := resolveExisting(path); err != nil {
			return fmt.Errorf("%s %s: %w", setting, path, err)
		}
		return nil
	}
	for _, e := range s.temporaryFilesystem {
		path, _, _ := strings.Cut(e, ":")
		if err := check("temporary-filesystem", path); err != nil {
			return err
		}
	}
	for _, e := range append(append([]string{}, s.bindPaths...), s.bindROPaths...) {
		src, dst, _ := strings.Cut(e, ":")
		if err := check("bind source", src); err != nil {
			return err
		}
		if err := check("bind destination", dst); err != nil {
			return err
		}
	}
	for setting, paths := range map[string][]string{
		"read-write-path": s.readWritePaths, "read-only-path": s.readOnlyPaths,
		"inaccessible-path": s.inaccessiblePaths, "no-exec-path": s.noExecPaths, "exec-path": s.execPaths,
	} {
		for _, p := range paths {
			if err := check(setting, p); err != nil {
				return err
			}
		}
	}
	return nil
}

// applyProtectHome hides /home, /root and /run/user according to mode:
//   - "yes"       → over-mount with an empty inaccessible tmpfs
//   - "read-only" → ro remount via bind
//   - "tmpfs"     → fresh empty read-only tmpfs, mode 0755 (/root 0700),
//     as systemd's protect_home_tmpfs_table mounts them
//
// Paths that don't exist are silently skipped (minimal containers may
// legitimately lack /root or /run/user).
func applyProtectHome(mode string, keep []string) error {
	if mode == "" {
		return nil
	}
	targets := []string{"/home", "/root", "/run/user"}
	for _, t := range targets {
		if _, ok, err := resolveExisting(t); err != nil {
			return fmt.Errorf("protect-home %s: %w", t, err)
		} else if !ok {
			continue
		}
		switch mode {
		case "yes":
			if err := mountInaccessible(t); err != nil {
				return fmt.Errorf("protect-home %s: %w", t, err)
			}
		case "read-only":
			if err := remountROExcept(t, keep); err != nil {
				return fmt.Errorf("protect-home %s: %w", t, err)
			}
		case "tmpfs":
			mode := "mode=0755"
			if t == "/root" {
				mode = "mode=0700"
			}
			real, err := resolvePath(t, false)
			if err == nil {
				err = mountOn("tmpfs", real, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_RDONLY, mode)
			}
			if err != nil {
				return fmt.Errorf("protect-home tmpfs %s: %w", t, err)
			}
		default:
			return fmt.Errorf("unknown protect-home mode %q", mode)
		}
	}
	return nil
}

// applyProtectProc mounts a new procfs instance on /proc with hidepid=
// and/or subset= options, as systemd's mount_procfs does.
//
// It used to remount the /proc it found. procfs options belong to the
// superblock, not to the mount, and CLONE_NEWNS copies mounts but shares
// their superblocks — so the remount, made in the service's own mount
// namespace, changed the host's /proc too. After one service with
// protect-proc + proc-subset the whole system saw hidepid=invisible,
// subset=pid: /proc/meminfo, /proc/stat and /proc/uptime were gone, and
// htop, free and uptime stopped working. A new instance is the service's
// alone. (A remount that changes subset= is also refused with EINVAL by
// newer kernels, so the old way failed there outright.)
func applyProtectProc(hidepid, subset string) error {
	if hidepid == "" && subset == "" {
		return nil
	}
	var opts []string
	if hidepid != "" {
		opts = append(opts, "hidepid="+hidepid)
	}
	if subset != "" {
		opts = append(opts, "subset="+subset)
	}
	data := strings.Join(opts, ",")
	if err := unix.Mount("proc", "/proc", "proc",
		unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, data); err != nil {
		return fmt.Errorf("mount /proc with %q: %w", data, err)
	}
	return nil
}

// mountTmpfsEntry mounts a fresh tmpfs at the requested path. Entries
// have the form "path" or "path:options" where options is forwarded
// verbatim to mount(2) (e.g. "size=64m,mode=0700"). Missing target dirs
// are created so the operator does not have to script that on top.
func mountTmpfsEntry(entry string) (string, uintptr, error) {
	path, opts, _ := strings.Cut(entry, ":")
	if path == "" {
		return "", 0, fmt.Errorf("tmpfs entry has no path: %q", entry)
	}
	real, err := resolvePath(path, true)
	if err != nil {
		return "", 0, fmt.Errorf("temporary-filesystem %s: %w", path, err)
	}
	if real == "/" {
		return "", 0, fmt.Errorf("temporary-filesystem %s: %w", path, errRootTarget)
	}
	// mode=0755 unless the entry says otherwise, as systemd prepends it
	// (namespace.c, append_tmpfs_mounts): the kernel's default is 1777,
	// which made any path named here writable by every user.
	flags, data := tmpfsOptions("mode=0755," + opts)
	// Read-only comes later (applySandbox), after the binds into it.
	if err := mountOn("tmpfs", real, "tmpfs", flags&^unix.MS_RDONLY, data); err != nil {
		return "", 0, fmt.Errorf("tmpfs mount %s: %w", path, err)
	}
	return real, flags, nil
}

// errRootTarget refuses a bind or a tmpfs on the root directory. A path
// lookup starts at the process's root without crossing a mount stacked
// on it, but ".." into the root does cross it (see isRootDir): the
// service would see the old tree at every absolute path and the new
// mount through "/..", so such a mount neither replaces the root nor
// stays out of the way, and under protect-system=strict it was a
// writable way around it. Making it the service's root takes a pivot
// into a tree built aside, as systemd does for TemporaryFileSystem=/,
// which this sandbox does not do.
var errRootTarget = errors.New("a mount on the root directory is not supported: " +
	"it would not replace the root, and would be reachable through \"..\" only " +
	"(chroot gives a service another root)")

// tmpfsMountFlags are the options that are mount flags, not tmpfs data;
// passed to tmpfs, which refuses them, they failed the mount (EINVAL).
// suid and dev are not among them: the tmpfs is always nosuid and nodev.
var tmpfsMountFlags = map[string]uintptr{
	"ro": unix.MS_RDONLY, "noexec": unix.MS_NOEXEC, "nosymfollow": unix.MS_NOSYMFOLLOW,
	"noatime": unix.MS_NOATIME, "nodiratime": unix.MS_NODIRATIME,
	"relatime": unix.MS_RELATIME, "strictatime": unix.MS_STRICTATIME,
	"nosuid": 0, "nodev": 0,
}

// tmpfsNegations clear a flag, the later of the two winning (ro,rw is
// writable), as in systemd's mount_option_mangle.
var tmpfsNegations = map[string]uintptr{
	"rw": unix.MS_RDONLY, "exec": unix.MS_NOEXEC, "symfollow": unix.MS_NOSYMFOLLOW,
	"atime": unix.MS_NOATIME, "diratime": unix.MS_NODIRATIME,
	"norelatime": unix.MS_RELATIME, "nostrictatime": unix.MS_STRICTATIME,
}

// tmpfsOptions splits a temporary-filesystem option list into mount
// flags and tmpfs data, as systemd's mount_option_mangle does. suid and
// dev are dropped: the tmpfs stays nosuid and nodev.
func tmpfsOptions(opts string) (uintptr, string) {
	flags := uintptr(unix.MS_NOSUID | unix.MS_NODEV)
	var data []string
	for _, o := range strings.Split(opts, ",") {
		if f, ok := tmpfsNegations[o]; ok {
			flags &^= f
			continue
		}
		switch f, ok := tmpfsMountFlags[o]; {
		case o == "" || o == "suid" || o == "dev":
		case ok:
			flags |= f
		default:
			data = append(data, o)
		}
	}
	return flags, strings.Join(data, ",")
}

// resolveBindEntry resolves the two sides of one "src:dst" entry of
// --bind-path or --bind-ro-path (mounttarget.go): the source must
// exist; the destination is created as a directory if missing,
// matching systemd's documented behaviour, each component made in the
// directory before it and never through a link the rule refuses. The
// source goes through the same rule as the destination: a link the
// service's user planted in it would bind a tree of the user's choosing
// into the sandbox, past what inaccessible-paths and protect-home hide.
func resolveBindEntry(entry string) (src, dst string, err error) {
	csrc, cdst, ok := strings.Cut(entry, ":")
	if !ok {
		return "", "", fmt.Errorf("bind entry missing ':' delimiter: %q", entry)
	}
	if src, err = resolvePath(csrc, false); err != nil {
		return "", "", fmt.Errorf("bind source %s: %w", csrc, err)
	}
	if dst, err = resolvePath(cdst, true); err != nil {
		return "", "", fmt.Errorf("bind destination %s: %w", cdst, err)
	}
	if dst == "/" {
		return "", "", fmt.Errorf("bind destination %s: %w", cdst, errRootTarget)
	}
	return src, dst, nil
}

// ownBelow lists the service's own directories strictly below real, the
// resolved destination of a bind entry.
func ownBelow(real string, own []string) []string {
	var out []string
	for _, o := range own {
		if o != real && underAny(o, []string{real}) {
			out = append(out, o)
		}
	}
	return out
}

// mountInaccessible over-mounts target with an empty restrictively-
// permissioned mount, hiding whatever was there from the service. The
// systemd implementation uses a per-target inaccessible inode in
// /run/systemd/inaccessible/; we use a fresh tmpfs (which is logically
// identical from the service's point of view) since slinit has no such
// helper directory and shipping one is unnecessary complexity.
func mountInaccessible(target string) error {
	real, ok, err := resolveExisting(target)
	if err != nil {
		return fmt.Errorf("inaccessible %s: %w", target, err)
	}
	if !ok {
		return nil
	}
	dir, err := isDirAt(real)
	if err != nil {
		return fmt.Errorf("inaccessible stat %s: %w", target, err)
	}
	if dir {
		if err := mountOn("tmpfs", real, "tmpfs",
			unix.MS_NOSUID|unix.MS_NODEV|unix.MS_RDONLY, "mode=0000"); err != nil {
			return fmt.Errorf("inaccessible tmpfs %s: %w", target, err)
		}
		return nil
	}
	// Non-directory: shadow it with /dev/null. The service then sees an
	// empty unreadable file, which matches the systemd semantics.
	if err := mountOn("/dev/null", real, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("inaccessible bind /dev/null over %s: %w", target, err)
	}
	return nil
}

// mountPrivateTmpfs replaces target with a fresh tmpfs (mode 1777). The
// service sees an empty /tmp that nothing else can read or write —
// systemd's PrivateTmp= semantics. We pass nosuid/nodev to match
// systemd's defaults; the size is left at the kernel's default
// (half of RAM) for now.
func mountPrivateTmpfs(target string) error {
	// target missing — nothing to shadow, treat as success.
	// /var/tmp may be absent in minimal containers.
	real, ok, err := resolveExisting(target)
	if err != nil {
		return fmt.Errorf("private-tmp %s: %w", target, err)
	}
	if !ok {
		return nil
	}
	if err := mountOn("tmpfs", real, "tmpfs",
		unix.MS_NOSUID|unix.MS_NODEV, "mode=1777"); err != nil {
		return fmt.Errorf("private-tmp mount %s: %w", target, err)
	}
	return nil
}

// applyProtectSystem ro-remounts the system paths matching the requested
// level, with every mount below them. "yes" → /usr,/boot,/efi; "full"
// adds /etc; "strict" makes the whole rootfs ro except for the standard
// writable mountpoints and any caller-supplied read-write-paths (which
// are bind-mounted writable after this returns). Mounts at or below keep
// are left as they are.
//
// remountRO is silent for paths that don't exist — minimal containers
// often lack /boot or /efi and that should not fail the start.
func applyProtectSystem(level string, keep []string) error {
	switch level {
	case "":
		return nil
	case "yes":
		return remountROAll([]string{"/usr", "/boot", "/efi"}, keep)
	case "full":
		return remountROAll([]string{"/usr", "/boot", "/efi", "/etc"}, keep)
	case "strict":
		// "strict" means ro everywhere except the API filesystems
		// systemd excepts (/dev, /proc, /sys) plus any caller-supplied
		// read-write-paths and the service's own directories. The
		// simplest correct implementation is: remount / ro, then the
		// rwPaths loop in applySandbox punches writable holes back
		// through. /tmp and /var/tmp stay writable only where they are
		// separate mounts: on a system without a tmpfs there they go
		// read-only with /.
		//
		// /run is not excepted, as systemd 263 no longer excepts it
		// (6fb25f93b6): it is the host's, and a service left free to
		// write it could plant sockets, pid files and credentials other
		// services trust. A runtime-directory gets its writable hole;
		// anything else under /run is a read-write-paths entry.
		keep = append([]string{"/dev", "/proc", "/sys", "/tmp", "/var/tmp"}, keep...)
		return remountROExcept("/", keep)
	default:
		return fmt.Errorf("unknown protect-system level %q", level)
	}
}

func remountROAll(paths, keep []string) error {
	for _, p := range paths {
		if err := remountROExcept(p, keep); err != nil {
			return err
		}
	}
	return nil
}

// remountRO marks an existing mount point as read-only, and every mount
// below it. For a path that isn't already a mount point we first bind it
// onto itself so the kernel will accept the MS_REMOUNT (the
// remount-with-MS_RDONLY flag only applies to mount points). Paths that
// don't exist are silently skipped: minimal rootfs may legitimately lack
// /boot or /efi.
func remountRO(path string) error {
	return remountROExcept(path, nil)
}

// remountROExcept is remountRO leaving the mounts at or below keep as
// they are.
func remountROExcept(path string, keep []string) error {
	real, ok, err := resolveExisting(path)
	if err != nil {
		return fmt.Errorf("protect-system %s: %w", path, err)
	}
	if !ok {
		return nil
	}
	path = real
	// Bind first so we have something to remount, then flip ro. The
	// bind silently succeeds for an already-mounted path; flipping ro
	// is the operation we actually care about. Not for the root: see
	// isRootDir.
	if !isRootDir(path) {
		if err := bindOn(path, path, unix.MS_BIND|unix.MS_REC); err != nil {
			return fmt.Errorf("protect-system bind %s: %w", path, err)
		}
	}
	if err := remountTreeRO(path, keep); err != nil {
		return fmt.Errorf("protect-system %w", err)
	}
	return nil
}

// bindMount bind-mounts src onto dst. When ro is true we follow the
// kernel's two-step quirk: bind first, then remount with MS_RDONLY
// (the kernel ignores the rdonly flag on the initial bind). Recursive
// (MS_REC) so a directory tree containing other mount points propagates
// the visibility as the operator expects.
//
// keep names mounts below dst that a read-only bind leaves as they are;
// for a writable bind it names read-only mounts, at or below dst, that
// stay read-only.
//
// src, dst and keep are paths free of symbolic links (resolvePath's),
// as are the paths of every function below this one: none of them
// follows a link, and each mount is made by descriptor.
func bindMount(src, dst string, ro bool, keep ...string) error {
	if !(isRootDir(src) && isRootDir(dst)) {
		if err := bindOn(src, dst, unix.MS_BIND|unix.MS_REC); err != nil {
			return fmt.Errorf("bind %s -> %s: %w", src, dst, err)
		}
	}
	if !ro {
		// A bind inherits the flags of the mount it comes from, so under a
		// read-only / a read-write path stayed read-only until said otherwise.
		return remountTreeRW(src, dst, keep)
	}
	return remountTreeRO(dst, keep)
}

// isRootDir reports whether path names the root directory. The root is
// never bound onto itself: a path lookup starts at the process's root
// without crossing a mount stacked on it, but ".." into the root does
// cross it. So after "mount --rbind / /" the plain paths led to the old
// tree, which was then made read-only, and "/..", or "dir/.." for any
// top-level dir, led to the copy on top, which stayed writable:
// protect-system=strict and read-only-paths=/ were undone by writing
// "/../etc/passwd". The root is a mount point already (the sandbox fails
// earlier where it is not, in a chroot), so its flags are changed in
// place.
func isRootDir(path string) bool {
	return filepath.Clean(path) == "/"
}

// reenterWorkingDir enters the working directory again, by its path. A
// working directory is a reference to a directory in one mount, taken
// before the sandbox mounted over paths: it kept naming what was there
// before, so relative paths wrote into a tree read-only-paths or
// protect-system had made read-only for every absolute path, and read a
// directory that inaccessible-paths, protect-home or private-tmp had
// hidden. A path that no longer leads anywhere becomes "/", where systemd
// starts a service that has no WorkingDirectory=.
func reenterWorkingDir() error {
	if wd, err := unix.Getwd(); err == nil && strings.HasPrefix(wd, "/") {
		if unix.Chdir(wd) == nil {
			return nil
		}
	}
	if err := unix.Chdir("/"); err != nil {
		return fmt.Errorf("sandbox: chdir /: %w", err)
	}
	return nil
}

// madeRO holds the mount points remountTreeRO turned read-only, so that
// a writable bind made later turns back exactly those and leaves read-only
// what was read-only before the sandbox.
var madeRO = map[string]bool{}

// remountTreeRO turns top read-only and with it every mount below top
// that is not at or below keep. A remount acts on the one mount at the
// path it is given, so the submounts a recursive bind brings along stayed
// writable until each got its own: /proc/sys/fs/binfmt_misc under
// protect-kernel-tunables, /run/user/UID under protect-home=read-only.
//
// Each remount repeats the mount's own flags: a bind remount replaces
// them, so MS_RDONLY alone cleared nosuid, nodev and noexec, and where
// they are locked (a user namespace below the mount's) failed with EPERM.
func remountTreeRO(top string, keep []string) error {
	return remountTree("remount-ro", top, treeRemount{
		skip:  func(i int, m mountPoint) bool { return i > 0 && underAny(m.point, keep) },
		flags: func(m mountPoint) uintptr { return unix.MS_RDONLY | m.flags },
		done:  func(m mountPoint) bool { return m.ro },
		made: func(m mountPoint) {
			if !m.ro {
				madeRO[m.point] = true
			}
		},
	})
}

// remountTreeRW makes dst, a recursive bind of src, writable: dst itself,
// and every mount below it whose source remountTreeRO turned read-only.
// Mounts at or below a keep path that is at or below dst are left
// read-only. The flags it had otherwise are kept, as remountTreeRO keeps
// them.
func remountTreeRW(src, dst string, keep []string) error {
	top := filepath.Clean(dst)
	var pinned []string
	for _, k := range keep {
		if underAny(k, []string{top}) {
			pinned = append(pinned, k)
		}
	}
	return remountTree("remount-rw", dst, treeRemount{
		skip: func(i int, m mountPoint) bool {
			if underAny(m.point, pinned) {
				return true
			}
			return i > 0 && !madeRO[filepath.Join(src, strings.TrimPrefix(m.point, top))]
		},
		flags: func(m mountPoint) uintptr { return m.flags },
		done:  func(m mountPoint) bool { return !m.ro },
	})
}

// treeRemount says what remountTree does to the mounts of a tree.
type treeRemount struct {
	// skip leaves a mount as it is; i is 0 for the top of the tree.
	skip func(i int, m mountPoint) bool
	// flags are the per-mount flags to remount m with, MS_REMOUNT and
	// MS_BIND aside.
	flags func(m mountPoint) uintptr
	// done reports, from the flags the mount table lists for m, that m
	// is as wanted.
	done func(m mountPoint) bool
	// made, when set, is called for each mount remounted.
	made func(m mountPoint)
}

// remountPasses bounds how often remountTree reads the mount table
// again for mounts it could not reach.
const remountPasses = 4

// remountTree remounts top and the mounts below it, each by identity.
// The mount table names mount points by path, and a path is what a
// user who owns a directory above a mount point can change while the
// service starts (renameat2 with RENAME_EXCHANGE swaps the directory
// for another): remounted by path, the submount was then not found,
// which was taken for "covered by a later mount" and skipped, and the
// service started with the submount writable under protect-system =
// strict. So a mount is remounted only through a descriptor that lies
// on the very mount the table lists (the mount id of fdinfo), and one
// that is not reached is skipped only on proof that nothing can reach
// it (proveUnreachable). The table is then read again, and what is
// neither as wanted nor unreachable is tried again; after
// remountPasses the start fails, naming the mount.
//
// The mounts a pass did not reach are judged together, at the cost of
// one more look at the table for all of them, and a verdict holds for
// as long as the table lists the same mounts at the same places
// (unreachable): protect-home = yes hides every mount below /home, and
// protect-system = strict then meets each of them, in every pass and
// again for every read-write-paths entry.
func remountTree(what, top string, r treeRemount) error {
	real := filepath.Clean(top)
	pending := ""
	// settled is the table a proof of the pass before ended on, read
	// after everything that pass did: the next pass starts from it.
	var settled []mountEntry
	for pass := 0; pass < remountPasses; pass++ {
		entries := settled
		settled = nil
		if entries == nil {
			table, err := readMountinfo()
			if err != nil {
				return err
			}
			entries = parseMountTable(table)
		}
		tree := mountTreeOf(entries, real)
		if len(tree) == 0 || tree[0].point != real {
			return fmt.Errorf("%s: not a mount point", top)
		}
		shape := mountShape(entries)
		known := unreachable.under(shape)
		var missed []missedMount
		trusted, tried := "", false
		pending = ""
		for i, m := range tree {
			if r.skip(i, m) || (pass > 0 && r.done(m)) {
				continue
			}
			if i > 0 && known[m.id] {
				trusted = m.point
				continue
			}
			tried = true
			reached, openErr, err := remountByID(m, r.flags(m))
			if err != nil {
				return fmt.Errorf("%s %s: %w", what, m.point, err)
			}
			switch {
			case reached:
				if r.made != nil {
					r.made(m)
				}
			case i == 0:
				pending = m.point
			default:
				missed = append(missed, missedMount{m, openErr})
			}
		}
		if len(missed) > 0 {
			var proven map[int]bool
			proven, settled = proveUnreachable(missed)
			for _, u := range missed {
				if !proven[u.m.id] && pending == "" {
					pending = u.m.point
				}
			}
		} else if trusted != "" && tried && pass > 0 {
			// This pass may be the last, and it took time: the verdicts
			// taken over were for a table of this shape, which it had
			// when the pass began, and they stand if it has that shape
			// still. (The first pass is never the last; the next one
			// reads the table again.)
			after, ok := stableMountinfo()
			if !ok || mountShape(parseMountTable(after)) != shape {
				unreachable.under("")
				pending = trusted
			}
		}
		if pending == "" && pass > 0 {
			return nil
		}
	}
	if pending == "" {
		return nil
	}
	return fmt.Errorf("%s %s: the mount was not found at its path in %d attempts (a directory above it is being "+
		"renamed while the service starts); the service is not started with it left as it is",
		what, pending, remountPasses)
}

// remountByID remounts m with flags through a descriptor opened at its
// path, when that descriptor lies on m itself. reached is false, with
// no error, when the path does not lead to m now; openErr is then why
// it could not be opened, if it could not. err is a failure of the
// remount itself, which is never skipped.
func remountByID(m mountPoint, flags uintptr) (reached bool, openErr, err error) {
	fd, openErr := openNoFollow(m.point)
	if openErr != nil {
		if errors.Is(openErr, errNoProc) {
			return false, nil, openErr
		}
		return false, openErr, nil
	}
	defer unix.Close(fd)
	id, err := mountIDOf(fd)
	if err != nil {
		return false, nil, err
	}
	if id != m.id {
		return false, nil, nil
	}
	if err := mountFD(-1, "", fd, "", unix.MS_REMOUNT|unix.MS_BIND|flags, ""); err != nil {
		return false, nil, err
	}
	return true, nil, nil
}

// missedMount is a mount of a tree that its path did not lead to, with
// the error that kept the path from being opened, if one did.
type missedMount struct {
	m       mountPoint
	openErr error
}

// unreachable holds the mounts proven out of reach, for as long as the
// table lists the same mounts with the same parents at the same places
// (shape): a later pass, or the remount of another tree, tries their
// paths again but does not prove them again. A remount changes flags,
// not the shape; a mount the sandbox makes, or a rename above a mount
// point, changes it, and everything is proven anew.
var unreachable provenUnreachable

type provenUnreachable struct {
	shape string
	ids   map[int]bool
}

// under returns the mounts proven out of reach under a table of that
// shape: none when the shape is another.
func (p *provenUnreachable) under(shape string) map[int]bool {
	if p.shape != shape {
		p.shape, p.ids = shape, nil
	}
	return p.ids
}

func (p *provenUnreachable) add(shape string, ids map[int]bool) {
	if p.shape != shape || p.ids == nil {
		p.shape, p.ids = shape, map[int]bool{}
	}
	for id := range ids {
		p.ids[id] = true
	}
}

// mountShape is what a proof of proveUnreachable rests on: each mount's
// id, parent and mount point, in the table's order.
func mountShape(entries []mountEntry) string {
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(strconv.Itoa(e.id))
		b.WriteByte(' ')
		b.WriteString(strconv.Itoa(e.parent))
		b.WriteByte(' ')
		b.WriteString(e.point)
		b.WriteByte('\n')
	}
	return b.String()
}

// proveUnreachable returns those of missed that can be reached by
// nobody through their path, so that leaving them as they are leaves
// nothing open. For a mount that takes all of:
//
//   - the table still lists it at that path;
//   - by the table the path leads to another mount, one mounted later
//     on it or on a directory above it (shadowed), and following the
//     path as far as it goes does arrive on that mount; or the path
//     ends with EACCES in a directory of a mount it hangs below (in a
//     user namespace /sys/kernel/debug is mode 0700 and owned by a
//     root that is not ours, so /sys/kernel/debug/tracing is out of
//     reach; the service cannot get there either); or the directory it
//     is mounted on was removed, which the kernel marks with a suffix
//     no file name can hold;
//   - the table read the same before and after that, twice in a row
//     each time: a table read while a directory is renamed can list
//     two mounts by names they never had together.
//
// A path that merely leads elsewhere at the moment, as during a
// rename, passes none of this, and the caller tries again. The table
// is read and indexed once for all of missed, and a directory on the
// way to several of them is opened once. With the verdicts comes the
// table they were reached on, nil when there is none.
func proveUnreachable(missed []missedMount) (map[int]bool, []mountEntry) {
	before, ok := stableMountinfo()
	if !ok {
		return nil, nil
	}
	entries := parseMountTable(before)
	idx := indexMounts(entries)
	reach := newDeepestWalker()
	defer reach.close()
	proven := map[int]bool{}
	for _, u := range missed {
		m := u.m
		if !idx.listedAt(m.id, m.point) {
			continue
		}
		if strings.HasSuffix(m.point, "//deleted") {
			proven[m.id] = true
			continue
		}
		last, lastErr := reach.deepest(m.point)
		if last < 0 {
			continue
		}
		var w *walkError
		switch {
		case idx.atPath(m.point) != m.id:
			proven[m.id] = last == idx.atPath(m.point)
		case errors.As(lastErr, &w) && errors.Is(w.err, unix.EACCES):
			proven[m.id] = idx.hangsBelow(m.id, last)
		}
		if !proven[m.id] {
			delete(proven, m.id)
		}
	}
	if len(proven) == 0 {
		return nil, nil
	}
	after, ok := stableMountinfo()
	if !ok || after != before {
		return nil, nil
	}
	unreachable.add(mountShape(entries), proven)
	return proven, entries
}

// stableMountinfo reads the mount table until two reads in a row give
// the same text; ok is false when they never do.
func stableMountinfo() (table string, ok bool) {
	prev, err := readMountinfo()
	if err != nil {
		return "", false
	}
	for range 5 {
		next, err := readMountinfo()
		if err != nil {
			return "", false
		}
		if next == prev {
			return next, true
		}
		prev = next
	}
	return "", false
}

// deepestWalker follows mount points, as the table lists them, as far
// as each can be opened, and remembers every directory it has asked:
// the mounts below one hidden directory share the way to it, and the
// directory they lie in stays open from one to the next.
type deepestWalker struct {
	steps map[string]deepestStep
	dir   string // the directory held open, "" for none
	fd    int
}

type deepestStep struct {
	id  int // the mount the directory lies on, -1 when it was not opened
	err error
}

func newDeepestWalker() *deepestWalker {
	return &deepestWalker{steps: map[string]deepestStep{}, fd: -1}
}

func (w *deepestWalker) close() {
	if w.fd >= 0 {
		unix.Close(w.fd)
	}
	w.dir, w.fd = "", -1
}

// deepest returns the id of the mount the path arrives on where it can
// be followed no further (-1 when that cannot be told), with the error
// that stopped it, nil at the end of the path.
func (w *deepestWalker) deepest(path string) (int, error) {
	last := -1
	prefix := "/"
	comps := strings.Split(strings.Trim(path, "/"), "/")
	for k := 0; k <= len(comps); k++ {
		parent := prefix
		if k > 0 {
			if comps[k-1] == "" {
				continue
			}
			prefix = strings.TrimSuffix(prefix, "/") + "/" + comps[k-1]
		}
		step, ok := w.steps[prefix]
		if !ok {
			var fd int
			var err error
			if k == 0 {
				fd, err = openNoFollow("/")
			} else {
				fd, err = w.openIn(parent, comps[k-1])
			}
			if errors.Is(err, errUnsettled) {
				return -1, err
			}
			step = deepestStep{id: -1, err: err}
			if err == nil {
				step.id, err = mountIDOf(fd)
				unix.Close(fd)
				if err != nil {
					// It is there and its mount cannot be told: no
					// verdict rests on that.
					return -1, err
				}
			}
			w.steps[prefix] = step
		}
		if step.id < 0 {
			return last, step.err
		}
		last = step.id
	}
	return last, nil
}

// errUnsettled is a directory that was opened a moment ago and cannot
// be opened now.
var errUnsettled = errors.New("the directory changed")

// openIn opens name in the directory dir, which the walker has opened
// before, the way walk opens a component of a path it follows no link
// on: a directory, or what a mount on a file is mounted on.
func (w *deepestWalker) openIn(dir, name string) (int, error) {
	if w.dir != dir {
		w.close()
		fd, err := openNoFollow(dir)
		if err != nil {
			return -1, errUnsettled
		}
		w.dir, w.fd = dir, fd
	}
	fd, err := walkOpenat(w.fd, name, openDir, 0)
	if err == unix.ENOTDIR {
		fd, err = walkOpenat(w.fd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == nil {
			var st unix.Stat_t
			if serr := unix.Fstat(fd, &st); serr != nil || st.Mode&unix.S_IFMT == unix.S_IFLNK {
				unix.Close(fd)
				if serr == nil {
					serr = unix.ELOOP
				}
				return -1, &walkError{name, serr}
			}
		}
	}
	if err != nil {
		return -1, &walkError{name, err}
	}
	return fd, nil
}

// mountIndex is a mount table arranged for following paths through it.
type mountIndex struct {
	byID map[int]mountEntry
	// child is the mount with that parent at that mount point; a later
	// line wins among several, which only siblings on one directory are.
	child map[mountChild]int
	root  int
}

type mountChild struct {
	parent int
	point  string
}

func indexMounts(entries []mountEntry) *mountIndex {
	x := &mountIndex{byID: make(map[int]mountEntry, len(entries)), child: make(map[mountChild]int, len(entries)), root: -1}
	for _, e := range entries {
		x.byID[e.id] = e
	}
	for _, e := range entries {
		if _, ok := x.byID[e.parent]; e.point == "/" && (!ok || e.parent == e.id) {
			x.root = e.id
			continue
		}
		if e.parent != e.id {
			x.child[mountChild{e.parent, e.point}] = e.id
		}
	}
	return x
}

// atPath follows path through the table as a lookup follows it through
// the mounts: from the root's mount, at each directory of the path
// onto the mount whose parent is the mount arrived on and whose mount
// point is that directory, and onto what is stacked on that. It
// returns the id of the mount arrived at, -1 for a table without a
// root. Mount points are compared as text: two mounts listed at one
// path with different parents (a mount and its copy under a recursive
// bind of a directory above) are told apart by the parent, and so are
// two stacked on one path, whichever the table lists first.
func (x *mountIndex) atPath(path string) int {
	if x.root < 0 {
		return -1
	}
	cur, steps := x.root, 0
	onto := func(point string) {
		for steps <= len(x.byID) {
			next, ok := x.child[mountChild{cur, point}]
			if !ok {
				return
			}
			cur = next
			steps++
		}
	}
	onto("/")
	prefix := ""
	for _, c := range strings.Split(strings.Trim(path, "/"), "/") {
		if c == "" {
			continue
		}
		prefix += "/" + c
		onto(prefix)
	}
	return cur
}

// listedAt reports whether the table lists mount id at point.
func (x *mountIndex) listedAt(id int, point string) bool {
	e, ok := x.byID[id]
	return ok && e.point == point
}

// hangsBelow reports whether mount id hangs below mount anc: anc is
// its parent, the parent's parent, and so on up to the root.
func (x *mountIndex) hangsBelow(id, anc int) bool {
	e, ok := x.byID[id]
	for steps := 0; ok && steps <= len(x.byID); steps++ {
		if e.parent == e.id {
			return false
		}
		if e.parent == anc {
			return true
		}
		e, ok = x.byID[e.parent]
	}
	return false
}

// mountShadowed reports whether the path of mount id leads, by the
// table, to another mount: one mounted later on that path or on a
// directory above it lies in the way. A path lookup crosses onto such
// a mount at its mount point and stays on it, so it never arrives at
// the directory id is mounted on.
func mountShadowed(entries []mountEntry, id int) bool {
	x := indexMounts(entries)
	e, ok := x.byID[id]
	return ok && x.atPath(e.point) != id
}

// mountAtPath is mountIndex.atPath for a table used once.
func mountAtPath(entries []mountEntry, path string) int {
	return indexMounts(entries).atPath(path)
}

// mountPoint is one mount listed in /proc/self/mountinfo.
type mountPoint struct {
	// id is the mount's id, the first field of its line.
	id    int
	point string
	ro    bool
	// flags are the per-mount flags a bind remount must repeat to keep
	// them, MS_RDONLY aside.
	flags uintptr
}

// mountEntry is a line of mountinfo.
type mountEntry struct {
	mountPoint
	parent int
	fstype string
}

// mountTree lists top, which must be a mount point, and the mounts below
// it that can be remounted, the topmost one for each path. An autofs
// mount is skipped: remounting it would trigger it, and the mount it
// triggers is listed on its own. top is a path free of symbolic links,
// compared with mountinfo's as it is.
func mountTree(top string) ([]mountPoint, error) {
	real := filepath.Clean(top)
	data, err := readMountinfo()
	if err != nil {
		return nil, err
	}
	tree := parseMountTree(data, real)
	if len(tree) == 0 || tree[0].point != real {
		return nil, fmt.Errorf("%s: not a mount point", top)
	}
	return tree, nil
}

// parseMountTable reads the text of a mountinfo file, in its order.
func parseMountTable(mountinfo string) []mountEntry {
	var out []mountEntry
	for _, line := range strings.Split(mountinfo, "\n") {
		f := strings.Fields(line)
		sep := -1
		for i := 6; i < len(f); i++ {
			if f[i] == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+1 >= len(f) {
			continue
		}
		id, err1 := strconv.Atoi(f[0])
		parent, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		e := mountEntry{parent: parent, fstype: f[sep+1]}
		e.id, e.point = id, unescapeMountinfo(f[4])
		e.ro, e.flags = parseMountOpts(f[5])
		out = append(out, e)
	}
	return out
}

// parseMountTree is mountTree on the text of a mountinfo file, top first.
func parseMountTree(mountinfo, top string) []mountPoint {
	return mountTreeOf(parseMountTable(mountinfo), top)
}

// mountTreeOf lists, top first, the mounts at and below top that can be
// remounted, one for each mount point: the one the path leads to by
// the table, and where the path leads to none of them (all are under
// another mount) the one on top of the others. Which mount is on top
// is read from the parent ids, not from the order of the lines: the
// table is in the order the mounts were made, and a mount moved onto a
// newer one is listed before it.
func mountTreeOf(entries []mountEntry, top string) []mountPoint {
	order := []string{top}
	at := map[string][]mountEntry{}
	for _, e := range entries {
		if !underAny(e.point, []string{top}) {
			continue
		}
		if _, ok := at[e.point]; !ok && e.point != top {
			order = append(order, e.point)
		}
		at[e.point] = append(at[e.point], e)
	}
	var idx *mountIndex
	var out []mountPoint
	for _, p := range order {
		here := at[p]
		if len(here) == 0 {
			continue
		}
		pick := here[0]
		if len(here) > 1 {
			if idx == nil {
				idx = indexMounts(entries)
			}
			if e, ok := idx.byID[idx.atPath(p)]; ok && e.point == p {
				pick = e
			} else {
				// None is where the path leads: the one no other of
				// them is mounted on, the last listed of several.
				under := map[int]bool{}
				for _, e := range here {
					under[e.parent] = true
				}
				for _, e := range here {
					if !under[e.id] {
						pick = e
					}
				}
			}
		}
		if pick.fstype != "autofs" {
			out = append(out, pick.mountPoint)
		}
	}
	return out
}

// parseMountOpts reads a mountinfo per-mount option list ("rw,nosuid,
// relatime").
func parseMountOpts(opts string) (ro bool, flags uintptr) {
	atime := false
	for _, o := range strings.Split(opts, ",") {
		switch o {
		case "ro":
			ro = true
		case "nosuid":
			flags |= unix.MS_NOSUID
		case "nodev":
			flags |= unix.MS_NODEV
		case "noexec":
			flags |= unix.MS_NOEXEC
		case "nosymfollow":
			flags |= unix.MS_NOSYMFOLLOW
		case "nodiratime":
			flags |= unix.MS_NODIRATIME
		case "noatime":
			flags |= unix.MS_NOATIME
			atime = true
		case "relatime":
			flags |= unix.MS_RELATIME
			atime = true
		}
	}
	// Neither listed is strictatime; left out, the remount would make it
	// relatime.
	if !atime {
		flags |= unix.MS_STRICTATIME
	}
	return ro, flags
}

// underAny reports whether path is one of dirs or lies below one.
func underAny(path string, dirs []string) bool {
	for _, d := range dirs {
		if d == "/" || path == d || strings.HasPrefix(path, strings.TrimSuffix(d, "/")+"/") {
			return true
		}
	}
	return false
}

// unescapeMountinfo reverses the octal escapes the kernel writes for a
// space, tab, newline or backslash in a mountinfo path.
func unescapeMountinfo(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// stringList implements flag.Value for repeated string args. The runner
// uses it for --read-only-path and --read-write-path which the parent
// emits once per configured path so the operator can mix multiple in a
// single service description.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	if v == "" {
		return fmt.Errorf("empty path")
	}
	*s = append(*s, v)
	return nil
}

// applyExecPaths is systemd's NoExecPaths= and ExecPaths=. Each path is
// made a mount point of its own first (bound onto itself), then a
// no-exec path is remounted MS_NOEXEC with every mount below it and an
// exec path has MS_NOEXEC cleared the same way, each skipping the other
// listed paths below it: the deeper path wins, so ExecPaths=/usr/bin
// under NoExecPaths=/usr keeps /usr/bin executable. Like systemd's, an
// exec path also clears a noexec the host mount had. A path that does
// not exist fails the start, as read-only-paths does (the systemd
// loader drops a "-" path that is missing).
//
// A path in both lists is no-exec, through a symlink alias too: systemd
// merges the two entries and no-exec wins. keep names mounts an exec
// path leaves noexec (the sandbox's own /dev and /proc).
func applyExecPaths(noexec, exec []string, keep ...string) error {
	if len(noexec)+len(exec) == 0 {
		return nil
	}
	type entry struct {
		path string
		exec bool
	}
	var all []entry
	for _, p := range noexec {
		all = append(all, entry{p, false})
	}
	for _, p := range exec {
		all = append(all, entry{p, true})
	}
	real := make([]string, len(all))
	for i, e := range all {
		r, err := resolvePath(e.path, false)
		if err != nil {
			return fmt.Errorf("%s %q: %w", execPathSetting(e.exec), e.path, err)
		}
		real[i] = r
		if _, err := mountTree(r); err != nil {
			// Not a mount point yet: bind it onto itself (recursively,
			// keeping what is mounted below it).
			if err := bindOn(r, r, unix.MS_BIND|unix.MS_REC); err != nil {
				return fmt.Errorf("%s %q: bind: %w", execPathSetting(e.exec), e.path, err)
			}
		}
	}
	noexecReal := map[string]bool{}
	for i, e := range all {
		if !e.exec {
			noexecReal[real[i]] = true
		}
	}
	for i, e := range all {
		if e.exec && noexecReal[real[i]] {
			continue // the same path is no-exec as well, and that wins
		}
		var below []string
		for j, r := range real {
			if j != i && r != real[i] && underAny(r, []string{real[i]}) {
				below = append(below, r)
			}
		}
		if e.exec {
			below = append(below, keep...)
		}
		if err := remountTreeExec(real[i], e.exec, below); err != nil {
			return fmt.Errorf("%s %q: %w", execPathSetting(e.exec), e.path, err)
		}
	}
	return nil
}

func execPathSetting(exec bool) string {
	if exec {
		return "exec-path"
	}
	return "no-exec-path"
}

// remountTreeExec sets (exec false) or clears MS_NOEXEC on top and every
// mount below it not at or below keep, repeating each mount's other
// flags as remountTreeRO does, its read-only state included.
func remountTreeExec(top string, exec bool, keep []string) error {
	return remountTree("remount", top, treeRemount{
		skip: func(i int, m mountPoint) bool { return i > 0 && underAny(m.point, keep) },
		flags: func(m mountPoint) uintptr {
			flags := m.flags
			if exec {
				flags &^= unix.MS_NOEXEC
			} else {
				flags |= unix.MS_NOEXEC
			}
			if m.ro {
				flags |= unix.MS_RDONLY
			}
			return flags
		},
		done: func(m mountPoint) bool { return (m.flags&unix.MS_NOEXEC == 0) == exec },
	})
}
