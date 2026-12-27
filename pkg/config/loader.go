package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/nss"
	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/platform"
	"github.com/sunlightlinux/slinit/pkg/posixglob"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
	"golang.org/x/sys/unix"
)

// ErrServiceNotFound is wrapped by ServiceLoadError when findAndParse
// cannot locate a service description across any configured directory.
// Callers that resolve best-effort references (e.g. init.d/OpenRC
// `after`/`before` advisory ordering) use errors.Is to distinguish a
// missing target from a real parse or filesystem error.
var ErrServiceNotFound = errors.New("service description not found")

// ErrServiceMasked is a masked service (slinitctl mask): a not-found that
// says why. A soft or ordering dependency on one is dropped, as systemd
// ignores Wants=, After= and Before= of a masked unit; a hard one fails.
var ErrServiceMasked = fmt.Errorf("%w: the service is masked", ErrServiceNotFound)

// ErrServiceBusy is a reload refused only for what the service is doing, a
// transition or a hook: the same one may do a moment later.
var ErrServiceBusy = errors.New("service is busy")

// Default init.d directories to search as fallback.
var DefaultInitDDirs = []string{"/etc/init.d", "/etc/rc.d"}

// outsideChroot lists the commands of a service with a chroot that get its
// sandbox and not the jail. One with the + prefix asks to run outside, and
// the hooks get no confinement at all.
func outsideChroot(desc *ServiceDescription) []string {
	var cmds []string
	for _, c := range []struct {
		name string
		cmd  []string
		plus bool
	}{
		{"stop-command", desc.StopCommand, desc.Privileged.Stop},
		{"reload-command", desc.ReloadCommand, desc.Privileged.Reload},
		{"reload-post-command", desc.ReloadPostCommand, desc.Privileged.ReloadPost},
	} {
		if len(c.cmd) > 0 && !c.plus {
			cmds = append(cmds, c.name)
		}
	}
	return cmds
}

// chrootMountConflicts lists the options set in desc that slinit-runner
// applies as mounts on host paths before it enters a chroot.
func chrootMountConflicts(desc *ServiceDescription) []string {
	var opts []string
	add := func(on bool, name string) {
		if on {
			opts = append(opts, name)
		}
	}
	add(desc.PrivateTmp, "private-tmp")
	add(desc.PrivateDevices, "private-devices")
	add(desc.ProtectSystem != "" && desc.ProtectSystem != "no", "protect-system")
	add(desc.ProtectHome != "" && desc.ProtectHome != "no", "protect-home")
	add(len(desc.ReadOnlyPaths) > 0, "read-only-paths")
	add(len(desc.ReadWritePaths) > 0, "read-write-paths")
	add(len(desc.InaccessiblePaths) > 0, "inaccessible-paths")
	add(len(desc.NoExecPaths) > 0, "no-exec-paths")
	add(len(desc.ExecPaths) > 0, "exec-paths")
	add(desc.NetworkNamespacePath != "", "network-namespace-path")
	add(desc.IPCNamespacePath != "", "ipc-namespace-path")
	add(desc.ProtectProc != "" && desc.ProtectProc != "default", "protect-proc")
	add(desc.ProcSubset != "" && desc.ProcSubset != "all", "proc-subset")
	add(len(desc.BindPaths) > 0, "bind-paths")
	add(len(desc.BindReadOnlyPaths) > 0, "bind-read-only-paths")
	add(len(desc.TemporaryFileSystem) > 0, "temporary-filesystem")
	add(desc.ProtectKernelTunables, "protect-kernel-tunables")
	add(desc.ProtectKernelModules, "protect-kernel-modules")
	add(desc.ProtectKernelLogs, "protect-kernel-logs")
	add(desc.ProtectControlGroups, "protect-control-groups")
	// Not mounts, but read through /proc and /sys after the chroot, so
	// the jail would decide whether the transition happens.
	add(desc.AppArmorSwitch != "", "apparmor-switch")
	add(desc.SELinuxContext != "", "selinux-context")
	add(desc.SMACKProcessLabel != "", "smack-process-label")
	add(desc.ProtectHostname, "protect-hostname")
	return opts
}

// EnableDefaultFallbackDirs sets the loader's scope (SetScope) and turns
// on the fallbacks that scope searches. For the system instance (scope nil) they are the init.d
// scripts of DefaultInitDDirs and the units of DefaultSystemdDirs, as
// PID 1 does. A user instance gets the user unit search path of its
// scope (ManagerScope.UnitDirs) and no init.d fallback: an init.d script
// and a unit in /usr/lib/systemd/system are system services, and a user
// instance that resolved a name against them ran a system daemon under
// the user's name. init.d scripts are auto-detected, in the directories
// that exist now; the unit directories are all searched at each load, as
// one may be made later (/run/systemd/system). systemd units are
// searched last, after native descriptions and init.d scripts, and only
// for a name something already asked for: a unit directory is never
// enumerated, so nothing is pulled into the boot graph just by being
// installed. slinit-check calls it too, with the scope of the instance
// it checks, so it judges a configuration as the daemon's loader will.
func (dl *DirLoader) EnableDefaultFallbackDirs(scope *ManagerScope) {
	dl.SetScope(scope)
	if !scope.IsUser() {
		if d := existingDirs(DefaultInitDDirs); len(d) > 0 {
			dl.SetInitDDirs(d)
		}
	}
	dl.SetSystemdDirs(scope.UnitSearchPath())
}

// SetScope sets the service manager the loader serves; nil, the
// default, is the system instance. It decides how a systemd unit is
// translated (its specifiers, User=) and under which roots the
// *-directory settings of every service are made (ManagerScope).
func (dl *DirLoader) SetScope(scope *ManagerScope) { dl.scope = scope }

// Scope returns the scope set by SetScope; nil is the system instance.
func (dl *DirLoader) Scope() *ManagerScope { return dl.scope }

func existingDirs(dirs []string) []string {
	var out []string
	for _, d := range dirs {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			out = append(out, d)
		}
	}
	return out
}

// DirLoader loads service descriptions from one or more directories.
//
// The `loading` map and `curDepth` counter are per-instance mutable
// state that the recursive load path both reads and writes. Public
// entry points (LoadService, ReloadService) serialise all callers
// through `mu` — concurrent calls from multiple control-socket
// connections would otherwise trip Go's map-race detector and
// panic the process (fatal when slinit is PID 1: kernel panic).
// Internal recursion through loadDependencies uses loadServiceLocked
// which relies on the caller already holding mu; do not call it
// from any path that hasn't taken the lock. Regression covered by
// TestDirLoader_ConcurrentLoadService.
type DirLoader struct {
	dirs        []string
	initDirs    []string      // init.d directories for fallback (empty = disabled)
	systemdDirs []string      // systemd unit directories for fallback (empty = disabled)
	scope       *ManagerScope // the instance served; nil = system (SetScope)
	overlayDirs []string      // conf.d overlay directories (default: /etc/slinit.conf.d)
	set         *service.ServiceSet
	loading     map[string]bool   // tracks loading state for circular dependency detection
	holdsDaemon func(string) bool // see SetHoldsDaemon
	// lookupGaveUp is when a load last gave a look-up up (lookUpRunAs).
	lookupGaveUp time.Time
	// systemdLoaded names the services whose description came from a
	// systemd unit (ordercycle.go prefers dropping their ordering edges).
	systemdLoaded map[string]bool
	systemdSweep  int // noteSystemd sweeps when there are more
	// touched collects the services a LoadService call loaded, for the
	// start-order cycle check once the whole tree is installed.
	touched []service.Service
	// openWants names the services further up the load that are loading a
	// service they want without waiting for it (resolveDependencies);
	// wantsLoop is set when a dependency led back to one of them: a loop
	// that is opened, or refused, once the tree is in (refuseLoops).
	openWants map[string]bool
	wantsLoop bool
	// loopFreeSays is loopFree's answer for the graph loopFreeGen
	// (loopfree.go).
	loopFreeKnown, loopFreeSays bool
	loopFreeGen                 uint64

	curDepth    int           // current recursion depth during loading
	scan        *scanBudget   // of the load under way
	platformSys platform.Type // detected (or overridden) platform for keyword filtering
	vttyDir     string        // vtty attach socket dir; see SetVTTYDir
	mu          sync.Mutex    // serialises loading + curDepth mutation
	allErrs     bool          // see ReportAllParseErrors

	// scripts is the context of the init.d scripts run for their
	// dependencies; stopScripts ends it (StopScripts).
	scripts     context.Context
	stopScripts context.CancelFunc
}

// ReportAllParseErrors makes a description that does not parse fail
// with the error of every bad line in it, its includes and overlays,
// joined (errors.Join), rather than with the first; slinit-check uses
// it to report them all at once. Nothing is installed for it either
// way. The daemon does not call it.
func (dl *DirLoader) ReportAllParseErrors() { dl.allErrs = true }

// SetVTTYDir sets where services with `vtty = yes` create their attach
// socket. slinit passes service.VTTYSocketDir for its mode; unset means
// the system instance's /run/slinit.
func (dl *DirLoader) SetVTTYDir(dir string) { dl.vttyDir = dir }

// SetHoldsDaemon gives the loader of the daemon the check whether a cgroup
// is, or is above, the one the daemon runs in (process.CgroupHoldsSelf). A
// tool, whose own cgroup says nothing about the daemon's, leaves it unset.
func (dl *DirLoader) SetHoldsDaemon(holds func(cgroup string) bool) { dl.holdsDaemon = holds }

func (dl *DirLoader) vttySockDir() string {
	if dl.vttyDir == "" {
		return service.VTTYSocketDir(false)
	}
	return dl.vttyDir
}

// defaultOverlayDir is the default conf.d overlay location.
const defaultOverlayDir = "/etc/slinit.conf.d"

// UserOverlayDir is a user instance's conf.d overlay directory (since
// 4.14.0): $XDG_CONFIG_HOME/slinit.conf.d, else ~/.config/slinit.conf.d,
// beside its slinit.d. /etc/slinit.conf.d holds the system's overlays:
// read by a user instance, one written for a system service applied to
// every user's service of that name too, and a user could not write
// there to make one of their own.
func UserOverlayDir() string {
	// A relative $XDG_CONFIG_HOME is ignored, as sd-path (and
	// ManagerScope) ignore it: it would name a directory that depends on
	// the working directory of the daemon and of slinitctl.
	if xdg := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "slinit.conf.d")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "slinit.conf.d")
}

// NewDirLoader creates a new directory-based service loader.
func NewDirLoader(set *service.ServiceSet, dirs []string) *DirLoader {
	scripts, stop := context.WithCancel(context.Background())
	return &DirLoader{
		dirs:        dirs,
		set:         set,
		loading:     make(map[string]bool),
		overlayDirs: []string{defaultOverlayDir},

		systemdLoaded: make(map[string]bool),
		openWants:     make(map[string]bool),
		scripts:       scripts,
		stopScripts:   stop,
	}
}

// SetPlatform sets the detected (or manually overridden) platform type.
// Services with matching keyword directives will be skipped during loading.
func (dl *DirLoader) SetPlatform(p platform.Type) {
	dl.platformSys = p
}

// Platform returns the configured platform type.
func (dl *DirLoader) Platform() platform.Type {
	return dl.platformSys
}

// SetInitDDirs configures init.d fallback directories.
// When set, the loader will search these directories for init.d scripts
// if a service is not found in the normal service directories.
func (dl *DirLoader) SetInitDDirs(dirs []string) {
	dl.initDirs = dirs
}

// SetSystemdDirs configures the systemd .service fallback directories.
// Passing nil disables it. Like the init.d fallback, this only resolves
// a name the caller already asked for — it never enumerates a directory
// and pulls units into the boot graph on its own.
func (dl *DirLoader) SetSystemdDirs(dirs []string) {
	dl.systemdDirs = dirs
}

// SetOverlayDirs configures the conf.d overlay directories. Passing nil or
// an empty slice disables overlay discovery entirely.
func (dl *DirLoader) SetOverlayDirs(dirs []string) {
	dl.overlayDirs = dirs
}

// OverlayDirs returns the configured overlay directories.
func (dl *DirLoader) OverlayDirs() []string {
	return dl.overlayDirs
}

// ServiceDirs returns the configured service directories.
func (dl *DirLoader) ServiceDirs() []string {
	return dl.dirs
}

// LoadService loads a service and its dependencies by name. Public
// entry point; takes the loader mutex to serialise concurrent
// callers, then delegates to loadServiceLocked. Recursive callers
// from loadDependencies must use loadServiceLocked directly to
// avoid deadlocking on this mutex.
func (dl *DirLoader) LoadService(name string) (service.Service, error) {
	dl.mu.Lock()
	defer dl.mu.Unlock()
	dl.touched, dl.wantsLoop = nil, false
	defer func() { dl.touched = nil }()
	dl.scan = newScanBudget()
	svc, err := dl.loadServiceLocked(name)
	return svc, dl.settleLoad(svc, err)
}

// loadServiceLocked is the mutex-bypass variant of LoadService.
// Caller MUST hold dl.mu. Used by the public LoadService wrapper
// and by loadDependencies for recursive dep resolution — the
// entire dep-tree load runs under a single lock acquisition on
// the entering goroutine.
func (dl *DirLoader) loadServiceLocked(name string) (service.Service, error) {
	// Check if already loaded
	if svc := dl.set.FindService(name, false); svc != nil {
		return svc, nil
	}
	svc, err := dl.loadServiceImpl(name, dl.curDepth)
	// name may be a systemd alias symlink: the unit is its target,
	// loaded under its own name, and name is that service's alias, as
	// systemd treats every name of a unit as the one unit. A target may
	// itself be an alias; the chain is followed here, a hop at a time,
	// and only the chain's own names are remembered. Two links naming
	// each other (a.service -> b.service, b.service -> a.service, both
	// resolving to regular files) would otherwise redirect for ever: a
	// stack overflow, which in PID 1 is a kernel panic. A name met again
	// in a later dependency is no loop: by then its target is loaded,
	// or being loaded, and FindService returns it.
	chain := []string{name}
	for {
		var alias *systemdAliasError
		if !errors.As(err, &alias) {
			break
		}
		target := alias.target
		if slices.Contains(chain, target) || len(chain) > maxAliasHops {
			return nil, &ServiceLoadError{ServiceName: name,
				Message: fmt.Sprintf("systemd alias loop: %s leads back to itself (%s)", name, strings.Join(append(chain, target), " -> "))}
		}
		chain = append(chain, target)
		if found := dl.set.FindService(target, false); found != nil {
			svc, err = found, nil
			break
		}
		svc, err = dl.loadServiceImpl(target, dl.curDepth)
	}
	if err == nil {
		for _, n := range chain[:len(chain)-1] {
			dl.set.RegisterAlias(n, svc)
		}
	}
	return svc, err
}

// Description is the description LoadService would install for name —
// a native file with its overlays, an init.d script or a systemd unit,
// checked as a load checks it — read without loading the service or
// anything it names. For tools that judge settings offline (slinitctl
// analyze security).
func (dl *DirLoader) Description(name string) (*ServiceDescription, string, error) {
	dl.mu.Lock()
	defer dl.mu.Unlock()
	dl.scan = newScanBudget()
	desc, path, err := dl.findAndParse(name)
	// Another name of the service (foo.service, or a systemd alias
	// link): the description is the target's, as a load would find it.
	for hops := 0; hops <= maxAliasHops; hops++ {
		var alias *systemdAliasError
		if !errors.As(err, &alias) {
			break
		}
		name = alias.target
		desc, path, err = dl.findAndParse(name)
	}
	if err != nil {
		return nil, "", err
	}
	if err := dl.validateDesc(name, desc); err != nil {
		return nil, "", err
	}
	return desc, path, nil
}

// serviceSuffixTarget reports the service that name, ending in
// ".service", is another name of: the name without the suffix. It is
// none for a name that is a description of its own - a file of exactly
// that name in a service directory (a mask is not one), or an init.d
// script - which keeps its name, as it always loaded; for a name with a
// second suffix under it (nat.service.service is not nat); for one
// with nothing, or only a template's "@", before the suffix; and for
// an instance of a native template (tp@x.service where a description
// tp exists), whose argument is then "x.service", suffix and all, as
// it always was: taken off, no instance could be given an argument
// that ends in ".service".
func (dl *DirLoader) serviceSuffixTarget(name string) (string, bool) {
	base, ok := strings.CutSuffix(name, ".service")
	if !ok || base == "" || strings.HasSuffix(base, "@") || strings.HasSuffix(base, "/") ||
		strings.HasSuffix(base, ".service") {
		return "", false
	}
	for _, elem := range strings.Split(name, "/") {
		if elem == ".." {
			return "", false // findAndParse refuses it by its own name
		}
	}
	// The file of that very name; and for an instance, the native
	// template it is an instance of, whose argument is its own:
	// tp@x.service is tp with the argument "x.service".
	files := []string{name}
	if at := strings.IndexByte(name, '@'); at > 0 {
		files = append(files, name[:at])
	}
	for _, dir := range dl.dirs {
		for _, f := range files {
			p := filepath.Join(dir, f)
			if _, err := os.Stat(p); err == nil && !IsMaskFile(p) {
				return "", false
			}
		}
	}
	for _, dir := range dl.initDirs {
		if IsInitDScript(filepath.Join(dir, name)) {
			return "", false
		}
	}
	return base, true
}

// suffixMask is the mask of the service name made in dir under its
// other name, the link name.service -> /dev/null, or "" when there is
// none. Only where name.service is another name of the service: where a
// real description of that name exists, in any directory, it is a
// service of its own and the mask is that service's, not name's.
func (dl *DirLoader) suffixMask(dir, name string) string {
	if strings.HasSuffix(name, ".service") {
		return ""
	}
	alt := filepath.Join(dir, name) + ".service"
	if !IsMaskFile(alt) {
		return ""
	}
	if target, ok := dl.serviceSuffixTarget(name + ".service"); !ok || target != name {
		return ""
	}
	return alt
}

// ServiceSuffixTarget is serviceSuffixTarget, for the control server:
// a name looked up without loading (find, the read-only socket) is
// found under the service's own name.
func (dl *DirLoader) ServiceSuffixTarget(name string) (string, bool) {
	return dl.serviceSuffixTarget(name)
}

// noteSystemd records whether name's description came from a systemd unit.
// Only those are kept: an entry outlives its service, and a name of its
// own for each run (slinitctl run) would add one for good. Instances of a
// unit are such names too: those of services unloaded since go when the
// entries have doubled.
func (dl *DirLoader) noteSystemd(name string, is bool) {
	if !is {
		delete(dl.systemdLoaded, name)
		return
	}
	dl.systemdLoaded[name] = true
	if len(dl.systemdLoaded) <= max(dl.systemdSweep, 256) {
		return
	}
	for n := range dl.systemdLoaded {
		// Another in the middle of its load is in the set already.
		if n != name && dl.set.FindService(n, false) == nil {
			delete(dl.systemdLoaded, n)
		}
	}
	dl.systemdSweep = 2 * len(dl.systemdLoaded)
}

// maxAliasHops bounds one chain of systemd alias redirects.
const maxAliasHops = 16

// systemdAliasError is findAndParse's answer for a name whose systemd
// unit file is a symlink to another unit's (dbus.service →
// dbus-broker.service): load target instead.
type systemdAliasError struct{ name, target string }

func (e *systemdAliasError) Error() string {
	return fmt.Sprintf("%s is an alias of %s", e.name, e.target)
}

// systemdAliasTarget reports the unit an alias symlink at path names,
// when it is another .service unit found under that name in dirs; ""
// otherwise (a plain file, a link to the same name or out of dirs, a
// template, or a target the search path would not find by its name).
func systemdAliasTarget(path, name string, dirs []string) string {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return ""
	}
	if systemdTemplate(name) != "" {
		return systemdInstanceAlias(path, name, dirs)
	}
	target, ok := strings.CutSuffix(aliasedUnit(path, dirs), ".service")
	base := strings.TrimSuffix(name, ".service")
	if !ok || target == base || strings.Contains(target, "@") || strings.Contains(base, "@") {
		return ""
	}
	if findUnitFile(target+".service", dirs) == "" {
		return ""
	}
	return target
}

// ReloadService reloads a service description from file.
// For stopped services: full replacement possible (including type change).
// For started services: in-place update with restrictions.
// For starting/stopping services: reload refused.
func (dl *DirLoader) ReloadService(svc service.Service) (reloaded service.Service, err error) {
	dl.mu.Lock()
	defer dl.mu.Unlock()
	// The edges a reload installs (and the services it loads for them)
	// can close a start-order cycle too.
	dl.touched, dl.wantsLoop = nil, false
	dl.scan = newScanBudget()
	name := svc.Name()
	wasSystemd := dl.systemdLoaded[name]
	defer func() {
		if err != nil {
			// The installed record is still the old description's.
			dl.noteSystemd(name, wasSystemd)
			if dl.wantsLoop {
				_ = dl.refuseLoops() // err says why the reload failed
			}
		}
		dl.dropDangling()
		roots := dl.touchedInSet()
		if err == nil && reloaded != nil {
			roots = append(roots, reloaded)
		}
		dl.breakOrderingCycles(roots)
		dl.touched = nil
	}()

	// Re-parse the config file
	desc, filePath, err := dl.findAndParse(name)
	if err != nil {
		return nil, err
	}
	// The checks below and the edges the reload installs follow the new
	// description's kind; restored above if the reload fails.
	dl.noteSystemd(name, desc.fromSystemd)
	// The same checks and rewrites a fresh load applies. Skipping them
	// let a reload install what a load refuses (chroot on a scripted
	// service, which then ran outside the jail) and turned a bundle into
	// an empty type = process, since bundle-of sets its type and deps here.
	if err := dl.validateDesc(name, desc); err != nil {
		return nil, err
	}

	// A hook the service's transition waits on runs off the
	// scheduling lock and reads the service's settings while it does
	// (a pre-start-command of an on-demand service, a smooth recovery's
	// env-generator: the service is STARTED). It is bounded by
	// hook-timeout; reload once it is done.
	if h, ok := svc.(interface{ RunningStateHook() string }); ok {
		if hook := h.RunningStateHook(); hook != "" {
			return nil, &ServiceLoadError{
				ServiceName: name,
				Message:     fmt.Sprintf("cannot reload service while its %s runs", hook),
				Err:         ErrServiceBusy,
			}
		}
	}

	// Its consumer reads its output pipe: it has to go on feeding one, as
	// in dinit, or the consumer would wait for output that never comes.
	if consumer := svc.Record().LogConsumer(); consumer != nil && !feedsConsumer(desc.Type, desc.LogType) {
		return nil, &ServiceLoadError{ServiceName: name, Message: cannotFeed(consumer)}
	}

	state := svc.State()
	switch state {
	case service.StateStopped:
		return dl.reloadStopped(svc, desc, filePath)
	case service.StateStarted:
		return dl.reloadStarted(svc, desc, filePath)
	default:
		return nil, &ServiceLoadError{
			ServiceName: name,
			Message:     fmt.Sprintf("cannot reload service in state %s", state),
			Err:         ErrServiceBusy,
		}
	}
}

// reloadStopped handles reload of a stopped service. Can change type.
func (dl *DirLoader) reloadStopped(svc service.Service, desc *ServiceDescription, filePath string) (service.Service, error) {
	typeChanged := desc.Type != svc.Type()

	if typeChanged {
		// STOPPED only until its restart-delay is over, it is still in
		// its run: its timer would go on to start the old record, in no
		// list any more. dinit has such a service STARTING, which is
		// refused too.
		if svc.Record().IsRestartPending() {
			return nil, &ServiceLoadError{
				ServiceName: svc.Name(),
				Message:     "cannot change type of a service waiting to restart",
			}
		}
		// Everything that can fail runs before an edge moves. A failure
		// after the dependents had been handed over left them pointing at
		// a record no longer in the set, and the old record stripped.
		if err := dl.checkCycle(svc, desc); err != nil {
			return nil, err
		}

		// Create new service record of the new type
		newSvc := dl.createService(svc.Name(), desc)
		newSvc.Record().SetSharedLoggerLossy(desc.SharedLoggerLossy)
		newSvc.Record().SetSharedLoggerQueueSize(desc.SharedLoggerQueueSize)
		recordSource(newSvc, desc, filePath)

		// Load dependencies for the new service
		dl.loading[svc.Name()] = true
		defer delete(dl.loading, svc.Name())

		deps, err := dl.resolveDependencies(newSvc, desc, filePath)
		if err != nil {
			return nil, err
		}
		if err := dl.checkResolvedCycle(svc, deps); err != nil {
			return nil, err
		}
		// As in loadServiceImpl: the shared-logger and consumer-of
		// lookups below are not dependencies and must not see a cycle.
		delete(dl.loading, svc.Name())

		if desc.SharedLogger != "" {
			if err := dl.setupSharedLogger(newSvc, desc); err != nil {
				return nil, err
			}
		}

		// Set up consumer-of for the new service. Last of the checks: on
		// success it links the producer to newSvc. A producer link the
		// old record already has and keeps is moved by transferConsumerOf.
		if changed, err := dl.consumerOfChanged(svc, desc); err != nil {
			return nil, err
		} else if changed {
			if desc.ConsumerOf != "" {
				if err := dl.setupConsumerOf(newSvc, desc); err != nil {
					return nil, err
				}
			}
			if p := svc.Record().ConsumerFor(); p != nil {
				svc.Record().SetConsumerFor(nil)
				dl.dropConsumer(p)
			}
		}

		// Nothing below can fail. The before: edges are held by their
		// targets and point at the old record; they are moved over with
		// the dependents below and then brought in line with deps.
		for _, d := range deps {
			if d.depType != service.DepBefore {
				newSvc.Record().AddDep(d.to, d.depType)
			}
		}

		// Apply common settings
		applyToService(newSvc, desc, dl.scope)
		dl.applyLoadOptions(newSvc, desc)
		newSvc.Record().SetProfiles(desc.Profiles)
		newSvc.Record().SetBundleMembers(desc.BundleMembers)

		// Transfer pipe fds and consumer links from old to new
		dl.transferConsumerOf(svc, newSvc)

		// Transfer dependents from old to new
		dl.transferDependents(svc, newSvc)
		// The BEFORE edges the old record holds were put there by other
		// services' before:, which still stands; removeDependencies would
		// drop them with the old record's own.
		for _, d := range svc.Record().Dependencies() {
			if d.DepType == service.DepBefore {
				newSvc.Record().AddDep(d.To, service.DepBefore)
			}
		}
		syncOwnedBefore(newSvc, deps)

		// Remove old deps
		dl.removeDependencies(svc)
		newSvc.Record().CarryState(svc.Record())

		// Replace in set. The watches the hooks keep move with it: the
		// old record is reported unloaded and the new one loaded, or a
		// path trigger went on starting the record no longer in the set.
		// With the watches unchanged it is only reported replaced:
		// loading re-arms them, and a watch whose condition already
		// holds fires on arm, starting a service the operator stopped.
		changed := watchChanged(svc, desc)
		timers := timersChanged(svc, desc)
		if changed && dl.set.OnServiceUnloaded != nil {
			dl.set.OnServiceUnloaded(svc)
		}
		// A filter the old record attached may still be on the cgroup
		// the new one inherits: the new record must know to detach it.
		newSvc.Record().CarryFilterState(svc.Record())
		newSvc.Record().CarryFDStore(svc.Record())
		dl.set.ReplaceService(svc, newSvc)
		switch {
		case changed && dl.set.OnServiceLoaded != nil:
			dl.set.OnServiceLoaded(newSvc)
		case !changed && dl.set.OnServiceReplaced != nil:
			dl.set.OnServiceReplaced(svc, newSvc)
		}
		if !changed && timers && dl.set.OnServiceTimersChanged != nil {
			dl.set.OnServiceTimersChanged(newSvc)
		}

		return newSvc, nil
	}

	return dl.updateInPlace(svc, desc, filePath)
}

// reloadStarted handles reload of a running service. Restricted changes only.
func (dl *DirLoader) reloadStarted(svc service.Service, desc *ServiceDescription, filePath string) (service.Service, error) {
	name := svc.Name()

	// Cannot change type
	if desc.Type != svc.Type() {
		return nil, &ServiceLoadError{
			ServiceName: name,
			Message:     "cannot change type of running service",
		}
	}

	// Cannot change console flags
	oldFlags := svc.Record().Flags
	if oldFlags.StartsOnConsole != desc.Flags.StartsOnConsole ||
		oldFlags.SharesConsole != desc.Flags.SharesConsole {
		return nil, &ServiceLoadError{
			ServiceName: name,
			Message:     "cannot change console flags for running service",
		}
	}

	// Cannot change log type
	if err := dl.validateLogTypeUnchanged(svc, desc); err != nil {
		return nil, err
	}

	// Cannot change pid-file for BGProcess
	if err := dl.validatePidFileUnchanged(svc, desc); err != nil {
		return nil, err
	}

	// New regular deps must already be STARTED
	if err := dl.validateNewRegularDeps(svc, desc); err != nil {
		return nil, err
	}

	return dl.updateInPlace(svc, desc, filePath)
}

// updateInPlace updates a service's configuration without replacing the record.
// Dependencies are updated first (may fail), then type-specific fields and
// common settings (cannot fail), so a dependency error does not leave the
// service in a partially-updated state.
func (dl *DirLoader) updateInPlace(svc service.Service, desc *ServiceDescription, filePath string) (service.Service, error) {
	// Check for cycles before modifying
	if err := dl.checkCycle(svc, desc); err != nil {
		return nil, err
	}

	// The consumer-of and shared-logger links can fail, so they are made
	// before the dependency diff and undone if it fails: made after it, a
	// failure left the new dependencies installed on the old settings.
	rec := svc.Record()
	consumerChanged, err := dl.consumerOfChanged(svc, desc)
	if err != nil {
		return nil, err
	}
	oldProducer := rec.ConsumerFor()
	if consumerChanged && desc.ConsumerOf != "" {
		if err := dl.setupConsumerOf(svc, desc); err != nil {
			return nil, err
		}
	}
	undoConsumer := func() {
		if consumerChanged && desc.ConsumerOf != "" {
			unlinkProducer(svc)
			rec.SetConsumerFor(oldProducer)
		}
	}
	// A running service goes on writing to the logger it started with
	// and takes the new one at its next start.
	oldLogger := rec.SharedLoggerName()
	if desc.SharedLogger == "" {
		rec.SetSharedLoggerName("")
	} else if desc.SharedLogger != oldLogger {
		if err := dl.setupSharedLogger(svc, desc); err != nil {
			undoConsumer()
			return nil, err
		}
	}

	// Update dependencies — this can fail (e.g. missing dep) and has rollback
	if err := dl.updateDependencies(svc, desc, filePath); err != nil {
		undoConsumer()
		rec.SetSharedLoggerName(oldLogger)
		return nil, err
	}
	if consumerChanged && oldProducer != nil {
		if desc.ConsumerOf == "" {
			rec.SetConsumerFor(nil)
		}
		dl.dropConsumer(oldProducer)
	}

	// Nothing below can fail. The hooks see the old configuration
	// unloaded and the new one loaded, so a watch on a changed
	// start-on-path-* or start-on-mount follows it. Only a changed one:
	// loading re-arms the watch, and one whose condition already holds
	// fires on arm, so an unchanged reload started a stopped service.
	changed := watchChanged(svc, desc)
	timers := timersChanged(svc, desc)
	if changed && dl.set.OnServiceUnloaded != nil {
		dl.set.OnServiceUnloaded(svc)
	}

	// Update type-specific fields (command, timeouts, etc.)
	dl.updateTypeSpecificFields(svc, desc)

	// Update common settings
	oldAlias := svc.Record().Provides()
	applyToService(svc, desc, dl.scope)
	// The set looks services up by their provides alias as well; keep
	// it in step, as AddService and ReplaceService do.
	if alias := svc.Record().Provides(); alias != oldAlias {
		dl.set.UnregisterAlias(oldAlias, svc)
		if alias != "" {
			dl.set.RegisterAlias(alias, svc)
		}
	}

	dl.applyLoadOptions(svc, desc)

	// A service that IS a shared-logger sink records its lossy /
	// queue-size on its own record; the loader reads them back when a
	// producer registers via setupSharedLogger.
	svc.Record().SetSharedLoggerLossy(desc.SharedLoggerLossy)
	svc.Record().SetSharedLoggerQueueSize(desc.SharedLoggerQueueSize)
	svc.Record().SetProfiles(desc.Profiles)
	svc.Record().SetBundleMembers(desc.BundleMembers)
	// The file read may be another than at the load (a copy earlier in
	// the path, a native description before the unit): its directory
	// and path are the service's now.
	recordSource(svc, desc, filePath)

	if changed && dl.set.OnServiceLoaded != nil {
		dl.set.OnServiceLoaded(svc)
	} else if timers && dl.set.OnServiceTimersChanged != nil {
		dl.set.OnServiceTimersChanged(svc)
	}

	return svc, nil
}

// consumerOfChanged reports whether desc names another producer than the
// one svc consumes, or none any more. Changing the one it has is refused
// for a service that is not stopped, as dinit refuses it: the process
// reads the old one's pipe.
func (dl *DirLoader) consumerOfChanged(svc service.Service, desc *ServiceDescription) (bool, error) {
	if svc.Record().ConsumerFor() == nil {
		return desc.ConsumerOf != "", nil
	}
	if desc.ConsumerOf != "" {
		if dl.set.FindService(desc.ConsumerOf, true) == svc.Record().ConsumerFor() {
			return false, nil
		}
		// Loaded under another name, or standing in for the producer as
		// a placeholder, which loading it replaces. What is wrong with
		// one that does not load, setupConsumerOf reports.
		if p, err := dl.loadServiceLocked(desc.ConsumerOf); err == nil && p == svc.Record().ConsumerFor() {
			return false, nil
		}
	}
	if svc.State() != service.StateStopped {
		return false, &ServiceLoadError{ServiceName: svc.Name(),
			Message: "cannot change consumer-of for running service"}
	}
	return true, nil
}

// dropConsumer tells producer p that nothing consumes it any more. A
// placeholder that stood in for a producer has nothing left to keep.
func (dl *DirLoader) dropConsumer(p service.Service) {
	p.Record().SetLogConsumer(nil)
	if p.Type() == service.TypePlaceholder {
		p.Record().CloseOutputPipe()
		dl.set.RemoveService(p)
	}
}

// watchChanged reports whether desc changes the watches the
// OnServiceLoaded / OnServiceUnloaded hooks wire for svc: its
// start-on-path-* and start-on-mount. Those re-arm on load and may fire
// on arm, so only a change goes through unload + load.
func watchChanged(svc service.Service, desc *ServiceDescription) bool {
	return !slices.Equal(svc.Record().StartOnPaths(), desc.StartOnPaths) ||
		svc.Record().StartOnPathMkdir() != desc.StartOnPathMkdir ||
		svc.Record().StartOnPathLimit() != desc.StartOnPathLimit ||
		svc.Record().StartOnMount() != desc.StartOnMount
}

// calendarExprs is every start-on-calendar expression, none for none.
func (d *ServiceDescription) calendarExprs() []string {
	if d.StartOnCalendar == "" {
		return nil
	}
	return append([]string{d.StartOnCalendar}, d.StartOnCalendarMore...)
}

// timersChanged reports whether desc changes svc's timers, which
// OnServiceTimersChanged re-arms alone.
func timersChanged(svc service.Service, desc *ServiceDescription) bool {
	return !slices.Equal(svc.Record().StartOnCalendarExprs(), desc.calendarExprs()) ||
		svc.Record().StartOnCalendarPersistent() != desc.StartOnCalendarPersistent ||
		svc.Record().StartOnCalendarWake() != desc.StartOnCalendarWake ||
		svc.Record().StartOnCalendarRandomizedDelay() != desc.StartOnCalendarRandomizedDelay ||
		svc.Record().StartOnCalendarFixedRandomDelay() != desc.StartOnCalendarFixedRandomDelay ||
		svc.Record().StartOnCalendarRandomizedOffset() != desc.StartOnCalendarRandomizedOffset ||
		clockTriggersChanged(svc, desc) ||
		monotonicChanged(svc, desc)
}

func clockTriggersChanged(svc service.Service, desc *ServiceDescription) bool {
	clock, zone := svc.Record().StartOnClockChange()
	return clock != desc.StartOnClockChange || zone != desc.StartOnTimezoneChange
}

func monotonicChanged(svc service.Service, desc *ServiceDescription) bool {
	boot, active := svc.Record().StartOnMonotonic()
	bootMore, activeMore := svc.Record().StartOnMore()
	return boot != desc.StartOnBootSec || active != desc.StartOnUnitActiveSec ||
		!slices.Equal(bootMore, desc.StartOnBootMore) || !slices.Equal(activeMore, desc.StartOnActiveMore) ||
		svc.Record().StartOnActiveSec() != desc.StartOnActiveSec ||
		svc.Record().StartOnUnitInactiveSec() != desc.StartOnUnitInactiveSec
}

// cronTarget is a service type that can carry a cron task.
type cronTarget interface {
	SetCronConfig(cmd []string, interval, delay time.Duration, onError string)
	SetCronCalendar(cmd []string, calendar *service.CalendarSpec,
		randomizedDelay time.Duration, persistent bool, onError string)
	SetCronModifiers(randomizedDelay time.Duration, fixedRandom, persistent bool, accuracy time.Duration)
	ClearCron()
}

// applyCron gives a service the task its description says, or none. The
// modifiers come last, and for both modes: interval mode used to be denied them.
func applyCron(t cronTarget, desc *ServiceDescription) {
	if len(desc.CronCommand) == 0 {
		t.ClearCron()
		return
	}
	if desc.CronCalendar != nil {
		t.SetCronCalendar(desc.CronCommand, desc.CronCalendar,
			desc.CronRandomizedDelay, desc.CronPersistent, desc.CronOnError)
	} else {
		t.SetCronConfig(desc.CronCommand, desc.CronInterval, desc.CronDelay, desc.CronOnError)
	}
	t.SetCronModifiers(desc.CronRandomizedDelay, desc.CronFixedRandomDelay,
		desc.CronPersistent, desc.CronAccuracy)
}

// recordSource notes where a new service record came from.
func recordSource(svc service.Service, desc *ServiceDescription, filePath string) {
	svc.Record().SetServiceDir(filepath.Dir(filePath))
	svc.Record().SetServiceFile(filePath)
	svc.Record().SetWaitsForDirs(desc.WaitsForD)
	if desc.sources != nil {
		svc.Record().SetSourceCheck(desc.sources.changed)
	}
	recordModTime(svc, filePath)
}

// recordModTime keeps the time slinitctl compares against to warn that a
// description changed since it was loaded. A reload has to update it, or the
// warning outlives the change it reports, for as long as slinit runs. A record
// replaced by a change of type started with none, which turned the warning off.
func recordModTime(svc service.Service, filePath string) {
	if fi, err := os.Stat(filePath); err == nil {
		svc.Record().SetLoadModTime(fi.ModTime())
	}
}

// updateTypeSpecificFields applies type-specific setters from the description.
func (dl *DirLoader) updateTypeSpecificFields(svc service.Service, desc *ServiceDescription) {
	dl.applyRunAs(svc, desc)
	dl.applySupplementaryGroups(svc, desc)
	svc.Record().SetPrivilegedHooks(desc.Privileged)
	switch s := svc.(type) {
	case *service.InternalService:
		applyCron(s, desc)
	case *service.ProcessService:
		s.SetCommand(desc.Command)
		s.SetArgv0(desc.Argv0)
		s.SetStopCommand(desc.StopCommand)
		s.SetReloadCommand(desc.ReloadCommand)
		s.SetReloadPostCommand(desc.ReloadPostCommand)
		s.SetFinishCommand(desc.FinishCommand)
		s.SetPreStartCommand(desc.PreStartCommand)
		s.SetPostStartCommand(desc.PostStartCommand)
		dl.setReadyCheck(s, desc)
		s.SetPreStopHook(desc.PreStopHook)
		s.SetControlCommands(desc.ControlCommands)
		s.SetWorkingDir(desc.WorkingDir)
		s.SetEnvFile(desc.EnvFiles...)
		s.SetEnvDir(desc.EnvDir)
		s.SetEnvGenerator(desc.EnvGenerator)
		s.SetChroot(desc.Chroot)
		s.Record().SetMountAPIVFS(desc.MountAPIVFS)
		s.Record().SetPrivatePIDs(desc.PrivatePIDs)
		s.SetLockFile(desc.LockFile)
		s.SetNewSession(desc.NewSession)
		s.SetCloseFDs(desc.CloseStdin, desc.CloseStdout, desc.CloseStderr)
		s.SetStartTimeout(desc.StartTimeout)
		s.SetStartDelay(desc.StartDelay)
		s.SetStartWhenIdle(desc.StartWhenIdle)
		s.SetHookTimeout(desc.HookTimeout)
		s.SetStopTimeout(desc.StopTimeout)
		s.SetTimeoutAbortSec(desc.TimeoutAbortSec)
		s.SetTimeoutStartFailureMode(desc.TimeoutStartFailureMode)
		s.SetExitType(desc.ExitType)
		applyRestartSettings(s, desc)
		applyLogSettings(s, desc)
		s.SetLogRotation(desc.LogMaxSize, desc.LogMaxFiles, desc.LogRotateTime)
		s.SetLogMinFiles(desc.LogMinFiles)
		s.SetLogProcessor(desc.LogProcessor)
		s.SetLogFilters(desc.LogInclude, desc.LogExclude)
		s.SetLogSelect(desc.LogSelect)
		s.SetLogRateLimit(desc.LogRateLimitInterval, desc.LogRateLimitBurst)
		s.SetLogLevelMax(desc.LogLevelMax)
		s.SetSyslogMeta(desc.SyslogIdentifier, desc.SyslogLevel, desc.SyslogLevelPrefix == nil || *desc.SyslogLevelPrefix,
			desc.journalLineFields())
		s.SetLogSanitize(desc.LogSanitizeChar, desc.LogSanitizeExtra)
		s.SetLogMaxLineLength(desc.LogMaxLineLength)
		s.SetLogTimestamp(desc.LogTimestamp)
		s.SetLogLinePrefix(desc.LogLinePrefix)
		s.SetLogReadBufferSize(desc.LogReadBufferSize)
		s.SetLogForward(desc.LogForwardUDP, desc.LogForwardFormat,
			SyslogFacilityCode(desc.LogForwardFacility), desc.LogForwardTag)
		s.SetAlertLog(desc.AlertFile, resolveAlertLevel(desc.AlertFile, desc.AlertLevel))
		s.SetOutputLogger(desc.OutputLogger)
		s.SetErrorLogger(desc.ErrorLogger)
		// systemd NotifyAccess=none disables the readiness pipe
		// entirely — pass fd=-1, name="" so the service ignores any
		// ready-notification directive that was set. The other three
		// modes (main|exec|all) are all satisfied by slinit's pipe-
		// only implementation, which intrinsically only accepts
		// writes from the child that inherited the write-end fd, so
		// no gating is needed for them.
		if desc.NotifyAccessSet && desc.NotifyAccess == service.NotifyAccessNone {
			s.SetReadyNotification(-1, "")
			s.SetReadyNotificationSD(false)
		} else {
			s.SetReadyNotification(desc.ReadyNotifyFD, desc.ReadyNotifyVar)
			s.SetReadyNotificationSD(desc.ReadyNotifySD)
		}
		s.SetWatchdogTimeout(desc.WatchdogTimeout)
		applyCron(s, desc)
		s.SetHealthCheck(desc.HealthCheckCommand, desc.HealthCheckInterval,
			desc.HealthCheckDelay, desc.HealthCheckMaxFail, desc.UnhealthyCommand)
		s.SetSocketOnDemand(desc.SocketActivation == "on-demand")
		s.SetVTTY(desc.VTTYEnabled, desc.VTTYScrollback, dl.vttySockDir())
	case *service.ScriptedService:
		s.SetStartCommand(desc.Command)
		s.Record().SetPrivatePIDs(desc.PrivatePIDs)
		s.SetStopCommand(desc.StopCommand)
		s.SetWorkingDir(desc.WorkingDir)
		s.SetEnvFile(desc.EnvFiles...)
		s.SetReloadCommand(desc.ReloadCommand)
		s.SetReloadPostCommand(desc.ReloadPostCommand)
		s.SetFinishCommand(desc.FinishCommand)
		s.SetHookTimeout(desc.HookTimeout)
		s.SetStartTimeout(desc.StartTimeout)
		s.SetStopTimeout(desc.StopTimeout)
		applyLogSettings(s, desc)
	case *service.BGProcessService:
		s.SetCommand(desc.Command)
		s.SetArgv0(desc.Argv0)
		s.SetStopCommand(desc.StopCommand)
		s.SetReloadCommand(desc.ReloadCommand)
		s.SetReloadPostCommand(desc.ReloadPostCommand)
		s.SetFinishCommand(desc.FinishCommand)
		s.SetHookTimeout(desc.HookTimeout)
		s.SetWorkingDir(desc.WorkingDir)
		s.SetEnvFile(desc.EnvFiles...)
		s.SetPIDFile(desc.PIDFile)
		s.SetFollowPID(desc.FollowPID)
		s.SetStartTimeout(desc.StartTimeout)
		s.SetStopTimeout(desc.StopTimeout)
		s.SetTimeoutAbortSec(desc.TimeoutAbortSec)
		s.SetTimeoutStartFailureMode(desc.TimeoutStartFailureMode)
		s.SetExitType(desc.ExitType)
		applyRestartSettings(s, desc)
		applyLogSettings(s, desc)
	}
}

// updateDependencies atomically replaces dependencies on a service.
func (dl *DirLoader) updateDependencies(svc service.Service, desc *ServiceDescription, filePath string) error {
	rec := svc.Record()

	// Nothing declared changed: no diff to compute, no directory to
	// re-read. Purely an optimisation now — correctness comes from the
	// diff below, which is why it costs nothing that this bails out for
	// directory-based deps.
	if descDepsMatchCurrent(rec, desc) {
		return nil
	}

	// Resolve what the description asks for before touching anything.
	wanted, err := dl.resolveDependencies(svc, desc, filePath)
	if err != nil {
		return err
	}
	if err := dl.checkResolvedCycle(svc, wanted); err != nil {
		return err
	}

	// Apply as a diff, adding before removing.
	//
	// The obvious implementation — drop every edge, then install the new
	// set — cannot be used. RmDep synchronously calls Release on the
	// target, and a target whose requiredBy reaches zero stops right
	// then, before AddDep gets a chance to require it again. For a
	// milestone that holds most of the system up, that is the whole
	// system: reloading one service with a waits-for.d directory took a
	// demo VM from 42 running services to 6, and on a real install it
	// takes sshd with it.
	//
	// A guard used to skip the rebuild when the dep set was unchanged,
	// but it opted out for directory-based deps — exactly the services
	// that hold the most alive, and exactly the case where the directory
	// having changed is why you are reloading. Diffing needs no such
	// exception: an edge that survives the reload is never removed, so
	// its target never transiently loses its last holder.
	type depKeyLocal struct {
		name    string
		depType service.DependencyType
	}

	wantedSet := make(map[depKeyLocal]bool, len(wanted))
	for _, d := range wanted {
		wantedSet[depKeyLocal{d.to.Name(), d.depType}] = true
	}
	currentSet := make(map[depKeyLocal]bool)
	for _, d := range ownedDeps(svc) {
		currentSet[depKeyLocal{d.to.Name(), d.depType}] = true
	}

	// validateNewRegularDeps looked at the names in the description; the
	// ones in depends-on.d and prepared-by.d are known only now.
	if svc.State() == service.StateStarted {
		for _, d := range wanted {
			if (d.depType == service.DepRegular || d.depType == service.DepPreparedBy) &&
				!currentSet[depKeyLocal{d.to.Name(), d.depType}] && d.to.State() != service.StateStarted {
				return &ServiceLoadError{
					ServiceName: svc.Name(),
					Message:     fmt.Sprintf("cannot add non-started dependency '%s' to running service", d.to.Name()),
				}
			}
		}
	}

	// Add first. AddDep is not idempotent, so only genuinely new edges.
	var added []resolvedDep
	for _, d := range wanted {
		k := depKeyLocal{d.to.Name(), d.depType}
		if currentSet[k] {
			continue
		}
		addResolvedDep(svc, d)
		currentSet[k] = true
		added = append(added, d)
	}

	// Then remove what the description no longer names: the edges it
	// owns (ownedDeps), which are not the BEFORE edges this record holds
	// — those another service's before: put here.
	//
	// Each target is held until the new graph is accepted: one let go and
	// taken back by the rollback had already been told to stop.
	var removed []resolvedDep
	var held []service.Service
	defer func() {
		for _, to := range held {
			to.Record().Unhold()
		}
	}()
	owned := ownedDeps(svc)
	for i := len(owned) - 1; i >= 0; i-- {
		d := owned[i]
		if wantedSet[depKeyLocal{d.to.Name(), d.depType}] {
			continue
		}
		if slices.ContainsFunc(rec.Dependencies(), func(e *service.ServiceDep) bool {
			return e.To == d.to && e.DepType == d.depType && e.HoldingAcq
		}) {
			d.to.Record().Hold()
			held = append(held, d.to)
		}
		rmResolvedDep(svc, d)
		removed = append(removed, d)
	}

	// Undo this diff. Used when the depth recalculation below rejects the
	// new graph.
	rollback := func() {
		for _, d := range removed {
			addResolvedDep(svc, d)
		}
		for i := len(added) - 1; i >= 0; i-- {
			rmResolvedDep(svc, added[i])
		}
	}

	// A systemd unit's new ordering edge may close a start-order loop,
	// which the depth walk below would go round until MaxDepDepth: break
	// it first, as a load does once its tree is in.
	if dl.systemdLoaded[svc.Name()] {
		dl.breakOrderingCycles([]service.Service{svc})
	}

	// Recalculate dependency depth after dep changes. A before: edge
	// lives on its target, whose depth may change too.
	var updater service.DepDepthUpdater
	updater.AddPotentialUpdate(svc)
	for _, d := range append(added, removed...) {
		if d.depType == service.DepBefore {
			updater.AddPotentialUpdate(d.to)
		}
	}
	if err := updater.ProcessUpdates(); err != nil {
		// Undo just this diff on depth overflow. The old code tore every
		// edge down and re-added the saved set, which released targets
		// the reload had never touched.
		rollback()
		updater.Rollback()
		return &ServiceLoadError{ServiceName: svc.Name(), Message: err.Error()}
	}
	updater.Commit()

	return nil
}

// transferConsumerOf transfers pipe fds and consumer-of links from old to new service.
func (dl *DirLoader) transferConsumerOf(oldSvc, newSvc service.Service) {
	oldRec := oldSvc.Record()

	// Transfer pipe file descriptors
	r, w := oldRec.TransferOutputPipe()
	if r != nil || w != nil {
		newSvc.Record().SetOutputPipeFDs(r, w)
	}

	// Transfer consumer link (we are a producer)
	if consumer := oldRec.LogConsumer(); consumer != nil {
		oldRec.SetLogConsumer(nil)
		newSvc.Record().SetLogConsumer(consumer)
		consumer.Record().SetConsumerFor(newSvc)
	}

	// Transfer producer link (we are a consumer)
	if producer := oldRec.ConsumerFor(); producer != nil {
		oldRec.SetConsumerFor(nil)
		newSvc.Record().SetConsumerFor(producer)
		producer.Record().SetLogConsumer(newSvc)
	}
}

// transferDependents moves dependents from old service to new service.
func (dl *DirLoader) transferDependents(oldSvc, newSvc service.Service) {
	oldRec := oldSvc.Record()
	for _, dept := range oldRec.Dependents() {
		dept.To = newSvc
	}
	newSvc.Record().SetDependents(oldRec.Dependents())
	oldRec.SetDependents(nil)
}

// syncOwnedBefore makes the before: edges svc owns (held by their targets)
// those of deps: after a type change they are the old record's, moved
// over with its dependents, and the new description may name others.
func syncOwnedBefore(svc service.Service, deps []resolvedDep) {
	want := map[service.Service]bool{}
	for _, d := range deps {
		if d.depType == service.DepBefore {
			want[d.to] = true
		}
	}
	have := map[service.Service]bool{}
	for _, d := range slices.Clone(svc.Record().Dependents()) {
		if d.DepType != service.DepBefore {
			continue
		}
		if want[d.From] && !have[d.From] {
			have[d.From] = true
			continue
		}
		d.From.Record().RmDep(svc, service.DepBefore)
	}
	for _, d := range deps {
		if d.depType == service.DepBefore && !have[d.to] {
			addResolvedDep(svc, d)
			have[d.to] = true
		}
	}
}

// removeDependencies clears all dependencies from a service.
func (dl *DirLoader) removeDependencies(svc service.Service) {
	rec := svc.Record()
	for len(rec.Dependencies()) > 0 {
		dep := rec.Dependencies()[0]
		rec.RmDep(dep.To, dep.DepType)
	}
}

// checkCycle detects if adding the described dependencies would create a cycle.
func (dl *DirLoader) checkCycle(svc service.Service, desc *ServiceDescription) error {
	required := slices.Concat(desc.DependsOn, desc.DependsMS, desc.WaitsFor, desc.PreparedBy)
	waits := slices.Clone(required)
	// A systemd unit's after: on a loop is dropped once the reload is in
	// (breakOrderingCycles), not refused; a slinit description's is
	// refused, as dinit refuses it.
	if !dl.systemdLoaded[svc.Name()] {
		waits = append(waits, desc.After...)
	}
	// Two kinds of loop, as in service.CheckCircularDep.
	if err := dl.checkCycleOf(svc, waits, service.DependencyType.Waits); err != nil {
		return err
	}
	return dl.checkCycleOf(svc, append(required, desc.Wants...), service.DependencyType.Holds)
}

// checkResolvedCycle is checkCycle for the dependencies once they are
// resolved: those a dependency directory gives are known only now, and
// so is the service behind another name of it, and the dependencies of
// one the reload has just loaded.
func (dl *DirLoader) checkResolvedCycle(svc service.Service, deps []resolvedDep) error {
	if dl.wantsLoop { // among the services this reload loaded
		if err := dl.refuseLoops(); err != nil {
			return err
		}
	}
	var waits, holds []string
	for _, d := range deps {
		// A before: is held by its target; checkBeforeCycles has it.
		if d.depType.Holds() {
			holds = append(holds, d.to.Name())
		}
		if d.depType.Waits() && (d.depType.Holds() || d.depType == service.DepAfter && !dl.systemdLoaded[svc.Name()]) {
			waits = append(waits, d.to.Name())
		}
	}
	if err := dl.checkCycleOf(svc, waits, service.DependencyType.Waits); err != nil {
		return err
	}
	return dl.checkCycleOf(svc, holds, service.DependencyType.Holds)
}

// checkCycleOf is checkCycle for the edges of the types follow admits,
// queue being the services the description names with one.
func (dl *DirLoader) checkCycleOf(svc service.Service, queue []string, follow func(service.DependencyType) bool) error {
	// BFS: check if any transitive dependency leads back to svc
	visited := map[string]bool{}
	named := queue
	for len(queue) > 0 {
		depName := queue[0]
		queue = queue[1:]

		if depName == svc.Name() {
			return &ServiceLoadError{
				ServiceName: svc.Name(),
				Message:     "cyclic dependency detected during reload",
			}
		}

		if visited[depName] {
			continue
		}
		visited[depName] = true
		// With no edge that is not there already, and no loop now, there
		// is none after.
		if len(visited) == smallSearch && dl.hasEdges(svc, named, follow) && dl.loopFree() {
			return nil
		}

		depSvc := dl.set.FindService(depName, false)
		if depSvc != nil {
			for _, dep := range depSvc.Record().Dependencies() {
				// For a systemd unit, a loop closed through an ordering
				// edge is broken once the reload is in, as a fresh load
				// breaks it; only a loop of dependencies is refused.
				if dl.systemdLoaded[svc.Name()] && dep.IsOnlyOrdering() || !follow(dep.DepType) {
					continue
				}
				queue = append(queue, dep.To.Name())
			}
		}
	}

	return nil
}

// validateLogTypeUnchanged checks that log type is not changed for a running service.
func (dl *DirLoader) validateLogTypeUnchanged(svc service.Service, desc *ServiceDescription) error {
	switch s := svc.(type) {
	case *service.ProcessService:
		if s.GetLogType() != desc.LogType {
			return &ServiceLoadError{ServiceName: svc.Name(), Message: "cannot change log-type for running service"}
		}
	case *service.ScriptedService:
		if s.GetLogType() != desc.LogType {
			return &ServiceLoadError{ServiceName: svc.Name(), Message: "cannot change log-type for running service"}
		}
	case *service.BGProcessService:
		if s.GetLogType() != desc.LogType {
			return &ServiceLoadError{ServiceName: svc.Name(), Message: "cannot change log-type for running service"}
		}
	}
	return nil
}

// validatePidFileUnchanged checks that pid-file is not changed for a running BGProcess.
func (dl *DirLoader) validatePidFileUnchanged(svc service.Service, desc *ServiceDescription) error {
	if bgp, ok := svc.(*service.BGProcessService); ok {
		if bgp.GetPIDFile() != desc.PIDFile {
			return &ServiceLoadError{ServiceName: svc.Name(), Message: "cannot change pid-file for running service"}
		}
	}
	return nil
}

// validateNewRegularDeps checks that new regular/prepared-by deps are
// already STARTED. PREPARED_BY is treated like REGULAR because it is a
// hard dependency from the dependent's point of view.
func (dl *DirLoader) validateNewRegularDeps(svc service.Service, desc *ServiceDescription) error {
	// Build set of current hard deps (regular + prepared-by)
	currentDeps := map[string]bool{}
	for _, dep := range svc.Record().Dependencies() {
		if dep.DepType == service.DepRegular || dep.DepType == service.DepPreparedBy {
			currentDeps[dep.To.Name()] = true
		}
	}

	check := func(depName string) error {
		if currentDeps[depName] {
			return nil
		}
		depSvc := dl.set.FindService(depName, false)
		if depSvc == nil || depSvc.State() != service.StateStarted {
			return &ServiceLoadError{
				ServiceName: svc.Name(),
				Message:     fmt.Sprintf("cannot add non-started dependency '%s' to running service", depName),
			}
		}
		return nil
	}

	for _, depName := range desc.DependsOn {
		if err := check(depName); err != nil {
			return err
		}
	}
	for _, depName := range desc.PreparedBy {
		if err := check(depName); err != nil {
			return err
		}
	}

	return nil
}

func (dl *DirLoader) loadServiceImpl(name string, depth int) (service.Service, error) {
	// Validate service name
	if err := ValidateServiceName(name); err != nil {
		return nil, &ServiceLoadError{
			ServiceName: name,
			Message:     err.Error(),
		}
	}

	// Check dependency depth limit
	if depth >= MaxDepDepth {
		return nil, &ServiceLoadError{
			ServiceName: name,
			Message:     fmt.Sprintf("dependency depth exceeds maximum (%d)", MaxDepDepth),
		}
	}

	// Check for circular dependency
	if dl.loading[name] {
		return nil, &ServiceLoadError{
			ServiceName: name,
			Message:     "circular dependency detected",
		}
	}
	dl.loading[name] = true
	defer delete(dl.loading, name)

	// Set depth for nested LoadService calls via loadDependencies
	prevDepth := dl.curDepth
	dl.curDepth = depth + 1
	defer func() { dl.curDepth = prevDepth }()

	// Find and parse the service description file
	desc, filePath, err := dl.findAndParse(name)
	if err != nil {
		return nil, err
	}

	if err := dl.validateDesc(name, desc); err != nil {
		return nil, err
	}
	// Not loaded until now (loadServiceLocked returns a loaded one), so
	// nothing installed reads a stale value; a failed load leaves the
	// name out of the set, where the flag means nothing.
	dl.noteSystemd(name, desc.fromSystemd)

	// Create the service based on type
	svc := dl.createService(name, desc)

	// A service that IS a shared-logger sink records its lossy /
	// queue-size on its own record; the loader reads them back when a
	// producer registers via setupSharedLogger. Set before the
	// dependencies load: a logger that depends on its producer, as a
	// shared logger usually does, loads that producer from
	// loadDependencies below, and the producer creates the mux from
	// these two values. Set after, the mux was always the blocking one.
	svc.Record().SetSharedLoggerLossy(desc.SharedLoggerLossy)
	svc.Record().SetSharedLoggerQueueSize(desc.SharedLoggerQueueSize)

	// An unload of this service may have left a placeholder holding its
	// log consumer and output pipe (see ServiceSet.UnloadService). The
	// new record takes both over once it has loaded; until then, and if
	// the load fails, the placeholder keeps them.
	var ph service.Service
	if p := dl.set.FindService(name, true); p != nil && p.Type() == service.TypePlaceholder {
		ph = p
		if consumer := p.Record().LogConsumer(); consumer != nil && !canFeedConsumer(svc) {
			return nil, &ServiceLoadError{
				ServiceName: name,
				Message:     cannotFeed(consumer),
			}
		}
	}
	loaded := false
	defer func() {
		if ph != nil && !loaded && dl.set.FindService(name, true) == nil {
			dl.set.AddService(ph)
		}
	}()

	// Record the directory and modification time of the service description
	recordSource(svc, desc, filePath)

	// Add to set before loading dependencies (allows circular detection)
	dl.set.AddService(svc)

	// Load and connect dependencies
	if err := dl.loadDependencies(svc, desc, filePath); err != nil {
		dl.undoLoad(svc)
		return nil, err
	}
	// The dependencies are in: this service is no longer "loading" for
	// the cycle check. consumer-of and shared-logger below load the
	// other service, which commonly depends on or waits for this one
	// (a logger depends on its producer); those links are not
	// dependencies, and keeping the mark made them a false cycle.
	delete(dl.loading, name)

	// Calculate dependency depth. A before: edge sits on its target,
	// which loaded earlier: its depth, and that of what depends on it,
	// grows with this service's.
	svc.Record().SetDepDepth(calcServiceDepth(svc))
	var beforeDepth service.DepDepthUpdater
	// A systemd unit's before: may close a start-order loop, which is
	// broken only once the tree is in (breakOrderingCycles); the depth
	// walk would go round it until MaxDepDepth. Its targets' depth is
	// updated there, after the loop is gone.
	for _, d := range ownedDeps(svc) {
		if dl.systemdLoaded[name] {
			break
		}
		if d.depType == service.DepBefore {
			beforeDepth.AddPotentialUpdate(d.to)
		}
	}
	if err := beforeDepth.ProcessUpdates(); err != nil {
		beforeDepth.Rollback()
		dl.undoLoad(svc)
		return nil, &ServiceLoadError{ServiceName: name, Message: err.Error()}
	}
	beforeDepth.Commit()

	// Apply settings to the service record
	applyToService(svc, desc, dl.scope)

	// Check for 'down' marker file (runit-inspired: service starts in stopped state).
	// Uses <service-name>.down in the same directory as the service file.
	// If the file exists, the service must be explicitly started via slinitctl.
	downPath := filepath.Join(filepath.Dir(filePath), name+".down")
	if _, err := os.Stat(downPath); err == nil {
		svc.Record().SetMarkedDown(true)
	}

	// Re-register alias now that provides is set (AddService was called
	// before applyToService, so the alias wasn't registered yet)
	if alias := svc.Record().Provides(); alias != "" {
		dl.set.RegisterAlias(alias, svc)
	}

	// Apply load-options
	dl.applyLoadOptions(svc, desc)

	// Set up consumer-of relationship
	if desc.ConsumerOf != "" {
		if err := dl.setupConsumerOf(svc, desc); err != nil {
			dl.undoLoad(svc)
			return nil, err
		}
	}

	svc.Record().SetProfiles(desc.Profiles)
	svc.Record().SetBundleMembers(desc.BundleMembers)

	// Set up shared-logger relationship
	if desc.SharedLogger != "" {
		if err := dl.setupSharedLogger(svc, desc); err != nil {
			dl.undoLoad(svc)
			return nil, err
		}
	}

	dl.set.AdoptCarriedFDs(svc) // before a hook below may start it

	// Notify any external observers (e.g., the path-activation watcher)
	// that this service has been fully loaded and configured. We fire
	// here, after applyToService + consumer-of + shared-logger setup,
	// so the record's StartOnPath() and other config-time fields are
	// readable. Recursive dependency loads each fire their own
	// notification before this caller's, which is the desired order.
	if ph != nil {
		dl.transferConsumerOf(ph, svc)
	}
	loaded = true
	dl.touched = append(dl.touched, svc)

	if dl.set.OnServiceLoaded != nil {
		dl.set.OnServiceLoaded(svc)
	}

	return svc, nil
}

// undoLoad takes back out a service whose load failed once its edges
// were in: the edges it declared, on both ends, its consumer-of link, and
// its entry in the set. Left behind, they tied what it named to a record
// no longer in the set: a dependency could not be unloaded any more, a
// producer "already had" a consumer, and each attempt added another edge.
func (dl *DirLoader) undoLoad(svc service.Service) {
	dl.set.RemoveService(svc)
	for _, d := range ownedDeps(svc) {
		rmResolvedDep(svc, d)
	}
	if p := svc.Record().ConsumerFor(); p != nil {
		svc.Record().SetConsumerFor(nil)
		dl.dropConsumer(p)
	}
	// A consumer loaded before it, or along with it: a placeholder keeps
	// the link and the pipe for the next load, as after an unload.
	if svc.Record().LogConsumer() != nil {
		ph := service.NewPlaceholderService(dl.set, svc.Name())
		dl.transferConsumerOf(svc, ph)
		dl.set.AddService(ph)
	}
}

// unlinkProducer undoes setupConsumerOf for consumer, if it did anything.
func unlinkProducer(consumer service.Service) {
	if p := consumer.Record().ConsumerFor(); p != nil {
		p.Record().SetLogConsumer(nil)
		consumer.Record().SetConsumerFor(nil)
	}
}

// validateDesc runs the checks and rewrites a description gets before
// any record is built from it: the bundle-of desugaring and every cross-
// field rule. Load and reload both call it, so a reload cannot install a
// description a fresh load would refuse.
func (dl *DirLoader) validateDesc(name string, desc *ServiceDescription) error {
	// Here, where a failure still leaves a loaded service as it is.
	if err := dl.resolveSupplementaryGroups(name, desc); err != nil {
		return err
	}

	// A dynamic-user service owns nothing in its configuration
	// directory and reads it as "other" (process.ensureServiceDirs):
	// one slinit creates with a mode that lacks o+rx it cannot read.
	// The mode is not widened for it; an existing directory is the
	// administrator's arrangement and is not looked at here.
	if desc.DynamicUser && len(desc.ConfigDirs) > 0 && desc.ConfigDirMode != nil &&
		*desc.ConfigDirMode&0o005 != 0o005 && OnServiceWarning != nil {
		OnServiceWarning(name, fmt.Sprintf("configuration-directory-mode = %04o: a dynamic user cannot read "+
			"a directory created with it; give it o+rx or prepare the directory yourself", *desc.ConfigDirMode))
	}
	// reload-command needs a running main process to reload: a new
	// setting, so refusing it elsewhere costs no config that loads today.
	if len(desc.ReloadCommand) > 0 && desc.Type != service.TypeProcess && desc.Type != service.TypeBGProcess &&
		desc.Type != service.TypeScripted {
		return &ServiceLoadError{ServiceName: name,
			Message: fmt.Sprintf("reload-command is for type = process, bgprocess and scripted (type = %s has nothing to reload)", desc.Type)}
	}
	if len(desc.ReloadPostCommand) > 0 && desc.Type != service.TypeProcess && desc.Type != service.TypeBGProcess &&
		desc.Type != service.TypeScripted {
		return &ServiceLoadError{ServiceName: name,
			Message: fmt.Sprintf("reload-post-command is for type = process, bgprocess and scripted (type = %s has nothing to reload)", desc.Type)}
	}

	// restart-steps grows the delay geometrically from restart-delay to
	// restart-delay-cap; restart-delay-step grows it linearly. One curve:
	// the two together would leave which one applies to a precedence
	// rule nobody reads.
	if desc.RestartSteps > 0 {
		if desc.RestartDelayStep > 0 {
			return &ServiceLoadError{ServiceName: name,
				Message: "restart-steps and restart-delay-step both set: choose the geometric or the linear backoff"}
		}
		if desc.RestartDelay <= 0 || desc.RestartDelayCap <= desc.RestartDelay {
			return &ServiceLoadError{ServiceName: name,
				Message: "restart-steps needs restart-delay above 0 and restart-delay-cap above restart-delay, the two ends of its curve"}
		}
	}
	// Platform keyword filtering: skip services that declare keywords
	// matching the detected platform (e.g. "keyword -docker -lxc")
	if dl.platformSys != platform.None && platform.ShouldSkip(desc.Keywords, dl.platformSys) {
		return &ServiceLoadError{
			ServiceName: name,
			Message:     fmt.Sprintf("service disabled on platform %q (keyword match)", dl.platformSys),
		}
	}

	// Bundle desugaring — must run BEFORE type/dep validation so the
	// synthesised depends-on entries are seen by every downstream
	// check. A bundle is an internal service whose only job is to
	// hold references to its members; hard depends-on means stopping
	// the bundle propagates a stop to any member no other holder is
	// keeping alive.
	// log-select is mutually exclusive with the classic include/exclude
	// pair: mixing them at parse time is almost certainly an operator
	// mistake, and the two evaluation models produce different outputs
	// for the same input (chain: last-match-wins vs. classic: AND).
	if len(desc.LogSelect) > 0 &&
		(len(desc.LogInclude) > 0 || len(desc.LogExclude) > 0) {
		return &ServiceLoadError{
			ServiceName: name,
			Message: "log-select is mutually exclusive with " +
				"log-include / log-exclude",
		}
	}

	// A pattern that does not compile failed every start of the service,
	// with nothing said when it was loaded. Where no start looks at it, it
	// is still let be.
	if desc.LogType == service.LogToJournal ||
		desc.Type == service.TypeProcess && desc.LogType == service.LogToFile && desc.LogFile != "" {
		if err := service.CheckLogFilters(desc.LogInclude, desc.LogExclude, desc.LogSelect); err != nil {
			return &ServiceLoadError{ServiceName: name, Message: err.Error()}
		}
	}

	// alert-level without alert-file is a config typo — no sink is
	// declared, so the threshold has nothing to route to. alert-file
	// alone falls back to a default of warn (see resolveAlertLevel);
	// alert-level alone must be rejected explicitly.
	if desc.AlertFile == "" && desc.AlertLevel >= 0 {
		return &ServiceLoadError{
			ServiceName: name,
			Message: "alert-level set without alert-file — " +
				"no sink for the routed lines",
		}
	}

	if len(desc.BundleMembers) > 0 {
		// Reject only an EXPLICIT non-internal type — an unspecified
		// type defaults to TypeProcess in NewServiceDescription but
		// bundle-of should treat that as "no user intent yet" and
		// overwrite it. TypeExplicit disambiguates the two.
		if desc.TypeExplicit && desc.Type != service.TypeInternal {
			return &ServiceLoadError{
				ServiceName: name,
				Message: "bundle-of requires type=internal " +
					"(or no explicit type)",
			}
		}
		desc.Type = service.TypeInternal
		for _, m := range desc.BundleMembers {
			// Guard against redundant listing that would double the
			// dep and inflate requiredBy — no-op skip on duplicates.
			seen := false
			for _, existing := range desc.DependsOn {
				if existing == m {
					seen = true
					break
				}
			}
			if !seen {
				desc.DependsOn = append(desc.DependsOn, m)
			}
		}
	}

	// Validate: ready-notification not supported for bgprocess
	if desc.Type == service.TypeBGProcess && (desc.ReadyNotifyFD >= 0 || desc.ReadyNotifyVar != "" || desc.ReadyNotifySD) {
		return &ServiceLoadError{
			ServiceName: name,
			Message:     "ready-notification is not supported for bgprocess services",
		}
	}

	if why := privateUsersConflict(desc); why != "" {
		return &ServiceLoadError{
			ServiceName: name,
			Message:     "private-users cannot be used with " + why,
		}
	}
	if why := privateUsersTmpfs(desc, dl.scope.IsUser()); why != "" {
		return &ServiceLoadError{ServiceName: name, Message: why}
	}

	// Validate: chroot is implemented for type = process only. Every
	// other type ignored it, so a scripted or bgprocess service
	// configured into a jail ran outside it — a confinement the
	// configuration claimed and did not have. That fails closed now, as
	// missing confinement does elsewhere.
	if desc.Type != service.TypeProcess {
		// The kernel kills a PID namespace when its first process
		// exits, and a bgprocess's launcher exits by design: its
		// daemon would die with it. systemd refuses Type=forking too.
		if desc.PrivatePIDs && desc.Type == service.TypeBGProcess {
			return &ServiceLoadError{
				ServiceName: name,
				Message: "private-pids is not supported for type = bgprocess: the daemon would be " +
					"killed with its PID namespace when the launcher exits",
			}
		}
		if desc.Chroot != "" {
			return &ServiceLoadError{
				ServiceName: name,
				Message: fmt.Sprintf("chroot is only supported for type = process "+
					"(type = %s would run outside the jail)", desc.Type),
			}
		}
		// log-type = journal carries the output of a command slinit
		// starts; the types that have none are refused it.
		if desc.LogType == service.LogToJournal && desc.Type != service.TypeScripted && desc.Type != service.TypeBGProcess {
			return &ServiceLoadError{
				ServiceName: name,
				Message: fmt.Sprintf("log-type = journal is only supported for type = process, scripted and bgprocess "+
					"(type = %s runs no command)", desc.Type),
			}
		}
		// The rest are ignored on other types too, but nothing is
		// confined by them, so a config that loads today keeps loading
		// and is told: lock-file's one-instance guarantee does not
		// hold there.
		if desc.LockFile != "" || desc.NewSession || desc.CloseStdin || desc.CloseStdout || desc.CloseStderr {
			fmt.Fprintf(os.Stderr, "slinit: service %q: lock-file/new-session/close-stdin/"+
				"close-stdout/close-stderr are only supported for type = process; "+
				"ignored for type = %s\n", name, desc.Type)
		}
		// The start hooks are wired into process services only; on
		// any other type they never ran, without a word. A converted
		// Type=oneshot with ExecStartPre= lost its hook that way.
		if len(desc.PreStartCommand) > 0 || len(desc.PostStartCommand) > 0 {
			fmt.Fprintf(os.Stderr, "slinit: service %q: pre-start-command/post-start-command "+
				"are only supported for type = process; ignored for type = %s\n", name, desc.Type)
		}
		// No socket is opened for another type, and the start looked the
		// same without it. A systemd unit's reading has said so.
		if len(desc.SocketPaths) > 0 && !desc.fromSystemd && OnIgnoredSetting != nil {
			OnIgnoredSetting(name, "socket-listen", strings.Join(desc.SocketPaths, " "),
				fmt.Sprintf("sockets are opened for type = process only (type = %s)", desc.Type))
		}
		warnIgnoredOnType(name, desc)
		// Nothing of these is done for the log of another type, with
		// log-type = journal either: an operator who set an alert-file
		// waited for alerts that could not come.
		if desc.AlertFile != "" || len(desc.LogProcessor) > 0 || desc.LogForwardUDP != "" {
			fmt.Fprintf(os.Stderr, "slinit: service %q: alert-file/log-processor/log-forward-udp "+
				"are only supported for type = process; ignored for type = %s\n", name, desc.Type)
		}
	}

	// chroot is entered by slinit-runner after its filesystem sandbox and
	// hardening mounts, which name host paths: combined, they would make
	// the host's /tmp private and its /etc read-only and leave the jail's
	// untouched. Refused until they resolve under the jail, as systemd's
	// RootDirectory= does.
	// A device filter is attached to the service's cgroup: on the
	// daemon's shared one it would confine every other service there.
	if msg := cgroupFilterProblem(desc); msg != "" {
		return &ServiceLoadError{ServiceName: name, Message: msg}
	}
	if msg := dl.cgroupFilterShared(name, desc); msg != "" {
		return &ServiceLoadError{ServiceName: name, Message: msg}
	}
	if msg := dl.managedOOMCgroupProblem(name, desc); msg != "" {
		return &ServiceLoadError{ServiceName: name, Message: msg}
	}
	if msg := dl.daemonCgroupProblem(desc); msg != "" {
		return &ServiceLoadError{ServiceName: name, Message: msg}
	}
	dl.warnSharedCgroupSettings(name, desc)
	dl.warnCgroupKillsOthers(name, desc)
	dropForeignSliceSettings(name, desc)
	warnCapsOutsideBounding(name, desc)
	warnInterfacesOfOtherNetns(name, desc)
	if desc.Chroot != "" {
		if opts := chrootMountConflicts(desc); len(opts) > 0 {
			return &ServiceLoadError{
				ServiceName: name,
				Message: fmt.Sprintf("chroot cannot be combined with %s: they would "+
					"apply to the host, not the jail", strings.Join(opts, ", ")),
			}
		}
		if cmds := outsideChroot(desc); len(cmds) > 0 && OnServiceWarning != nil {
			OnServiceWarning(name, fmt.Sprintf("chroot is for the main command only: outside the jail run %s",
				strings.Join(cmds, ", ")))
		}
	}

	// Validate: watchdog-timeout piggybacks on the ready-notification pipe.
	// Without one configured the service has no channel through which to
	// send keepalives, so the watchdog would fire as soon as it armed.
	if desc.WatchdogTimeout > 0 && desc.ReadyNotifyFD < 0 && desc.ReadyNotifyVar == "" && !desc.ReadyNotifySD {
		return &ServiceLoadError{
			ServiceName: name,
			Message: "watchdog-timeout requires ready-notification to be set " +
				"(the service uses the same pipe to send keepalives)",
		}
	}
	if desc.ReloadNotify && !desc.ReadyNotifySD {
		return &ServiceLoadError{
			ServiceName: name,
			Message: "reload-notify requires ready-notification = sd-notify " +
				"(the reload is reported with RELOADING=1 and READY=1 on $NOTIFY_SOCKET)",
		}
	}
	if desc.WatchdogTimeout > 0 && desc.Type != service.TypeProcess {
		return &ServiceLoadError{
			ServiceName: name,
			Message:     "watchdog-timeout is only supported for type=process services",
		}
	}

	// Validate: scheduling-policy cross-fields
	if desc.SchedPolicySet {
		switch desc.SchedPolicy {
		case unix.SCHED_FIFO, unix.SCHED_RR:
			if desc.SchedPriority == 0 {
				return &ServiceLoadError{
					ServiceName: name,
					Message:     "sched-priority is required for SCHED_FIFO / SCHED_RR (1..99)",
				}
			}
		case unix.SCHED_DEADLINE:
			if desc.SchedRuntime == 0 || desc.SchedDeadline == 0 || desc.SchedPeriod == 0 {
				return &ServiceLoadError{
					ServiceName: name,
					Message:     "SCHED_DEADLINE requires sched-runtime, sched-deadline AND sched-period",
				}
			}
			if desc.SchedRuntime > desc.SchedDeadline || desc.SchedDeadline > desc.SchedPeriod {
				return &ServiceLoadError{
					ServiceName: name,
					Message:     "SCHED_DEADLINE invariant: runtime ≤ deadline ≤ period",
				}
			}
			if desc.SchedPriority != 0 {
				return &ServiceLoadError{
					ServiceName: name,
					Message:     "sched-priority has no meaning under SCHED_DEADLINE — drop it or switch to sched-policy=fifo|rr",
				}
			}
		default:
			if desc.SchedPriority != 0 {
				return &ServiceLoadError{
					ServiceName: name,
					Message:     "sched-priority is only meaningful with sched-policy=fifo or rr",
				}
			}
			if desc.SchedRuntime != 0 || desc.SchedDeadline != 0 || desc.SchedPeriod != 0 {
				return &ServiceLoadError{
					ServiceName: name,
					Message:     "sched-runtime / sched-deadline / sched-period are only meaningful with sched-policy=deadline",
				}
			}
		}
	} else if desc.SchedPriority != 0 || desc.SchedRuntime != 0 ||
		desc.SchedDeadline != 0 || desc.SchedPeriod != 0 {
		return &ServiceLoadError{
			ServiceName: name,
			Message:     "sched-priority / sched-runtime / sched-deadline / sched-period set without sched-policy",
		}
	}

	// Validate: three ways to fill fd 0, one descriptor. Refused rather
	// than resolved by precedence, because a silent winner among them is
	// how an operator ends up debugging the input they did not get.
	if desc.StandardInputFile != "" {
		if desc.StandardInputSet {
			return &ServiceLoadError{
				ServiceName: name,
				Message: "standard-input-file and standard-input-text/-data both fill " +
					"stdin — pick one",
			}
		}
		if desc.ConsumerOf != "" {
			return &ServiceLoadError{
				ServiceName: name,
				Message: "standard-input-file and consumer-of both fill stdin: " +
					"consumer-of wires another service's output to it, so the file " +
					"would be ignored",
			}
		}
	}

	// Validate: the stderr rotation overrides need a stderr file to
	// rotate. Without one they would be parsed, stored and never read —
	// the shape of defect this suite has spent a release finding, so it
	// is refused rather than ignored.
	if desc.StderrLogFile == "" &&
		(desc.StderrMaxSize != 0 || desc.StderrMaxFiles != 0 || desc.StderrRotateTime != 0) {
		return &ServiceLoadError{
			ServiceName: name,
			Message: "stderr-logfile-max-size / -max-files / -rotate-time have no effect " +
				"without stderr-logfile",
		}
	}

	// Validate: the Unix forms of socket-listen (unix:@name, unixgram:,
	// unixpacket:, fifo:) are well formed.
	for _, p := range desc.SocketPaths {
		if err := service.CheckSocketListen(p); err != nil {
			return &ServiceLoadError{ServiceName: name, Message: fmt.Sprintf("socket-listen %q: %v", p, err)}
		}
	}

	// An abstract socket has no mode or owner, so socket-permissions,
	// socket-uid and socket-gid do nothing for it, as under systemd,
	// which says nothing. Said here when they would have kept other
	// users out (a mode without write for others: connecting takes
	// write), so that such a description hears that they do not. A
	// mode that lets everyone in, such as the 0666 the converter writes
	// for systemd's default SocketMode=, loses nothing and is not named.
	if OnIgnoredSetting != nil {
		o := &desc.SocketOpts
		var abstract, modes, uids, gids []string
		add := func(list *[]string, v string) {
			if !slices.Contains(*list, v) {
				*list = append(*list, v)
			}
		}
		for i, p := range desc.SocketPaths {
			mode := listenerValue(o.Modes, i, defaultSocketMode)
			if !service.SocketListenAbstract(p) || mode&0o002 != 0 {
				continue
			}
			abstract = append(abstract, p)
			if len(o.Modes) > 0 {
				add(&modes, fmt.Sprintf("%#o", mode))
			}
			if id := listenerValue(o.UIDs, i, -1); id >= 0 {
				add(&uids, strconv.Itoa(id))
			}
			if id := listenerValue(o.GIDs, i, -1); id >= 0 {
				add(&gids, strconv.Itoa(id))
			}
		}
		why := "an abstract socket has no mode or owner: any local user in the network namespace can connect to it, or bind the name first"
		if len(abstract) == len(desc.SocketPaths) {
			why = "every socket-listen is abstract (" + strings.Join(abstract, ", ") + "), and " + why
		} else {
			why = "for " + strings.Join(abstract, ", ") + ", not the other socket-listen values: " + why
		}
		for _, l := range []struct {
			setting string
			vals    []string
		}{{"socket-permissions", modes}, {"socket-uid", uids}, {"socket-gid", gids}} {
			if len(l.vals) > 0 {
				OnIgnoredSetting(name, l.setting, strings.Join(l.vals, " "), why)
			}
		}
	}

	// Validate: a multicast membership can only be added to a datagram
	// socket, so the directive needs a udp listener to act on. launchd
	// leaves the mismatched cases "undefined"; refusing is better here
	// because an unjoined socket is indistinguishable from a working one
	// — it binds, the service starts, and traffic simply never arrives.
	if desc.SocketMulticastGroup != "" {
		hasUDP := false
		for _, p := range desc.SocketPaths {
			if strings.HasPrefix(p, "udp:") || strings.HasPrefix(p, "udp4:") ||
				strings.HasPrefix(p, "udp6:") {
				hasUDP = true
				break
			}
		}
		if !hasUDP {
			return &ServiceLoadError{
				ServiceName: name,
				Message: "socket-multicast-group requires a udp: socket-listen " +
					"(a multicast group can only be joined on a datagram socket)",
			}
		}
	}

	// Validate: socket-accept needs a socket that can accept. Every
	// socket-listen form except udp: is a stream socket; a datagram one
	// has no accept call at all, so the directive could never fire and
	// the service would run as if it had never been set.
	if desc.SocketAccept {
		if len(desc.SocketPaths) == 0 {
			return &ServiceLoadError{
				ServiceName: name,
				Message:     "socket-accept requires a socket-listen",
			}
		}
		for _, p := range desc.SocketPaths {
			if strings.HasPrefix(p, "udp:") || strings.HasPrefix(p, "udp4:") ||
				strings.HasPrefix(p, "udp6:") {
				return &ServiceLoadError{
					ServiceName: name,
					Message: "socket-accept cannot be used with a udp: socket-listen " +
						"(a datagram socket has no accept; drop socket-accept and let " +
						"the service read the socket it is passed)",
				}
			}
			if service.SocketListenNoAccept(p) {
				return &ServiceLoadError{
					ServiceName: name,
					Message: fmt.Sprintf("socket-accept cannot be used with the socket-listen %q "+
						"(a datagram socket or a FIFO has no accept; drop socket-accept and let "+
						"the service read what it is passed)", p),
				}
			}
		}
	}

	if err := validateSocketOptions(desc); err != nil {
		return &ServiceLoadError{ServiceName: name, Message: err.Error()}
	}

	// Validate: follow-pid adopts a process slinit did not start, so the
	// directives that describe starting one have nothing to act on.
	if desc.FollowPID != "" {
		if desc.Type != service.TypeBGProcess {
			return &ServiceLoadError{
				ServiceName: name,
				Message:     "follow-pid is only meaningful for type = bgprocess",
			}
		}
		if len(desc.Command) > 0 {
			return &ServiceLoadError{
				ServiceName: name,
				Message: "follow-pid and command are mutually exclusive — follow-pid adopts a " +
					"process started elsewhere; use pid-file if slinit should launch it",
			}
		}
		if desc.PIDFile != "" {
			return &ServiceLoadError{
				ServiceName: name,
				Message: "follow-pid and pid-file are mutually exclusive — both name the file the " +
					"daemon's pid is read from, and only follow-pid means slinit must not start it",
			}
		}
	}

	// Validate: NUMA policy + nodes cross-fields
	if desc.NumaMempolicySet {
		switch desc.NumaMempolicy {
		case unix.MPOL_PREFERRED:
			// Without nodes the kernel prefers the node the thread runs
			// on, as with local.
		case unix.MPOL_BIND, unix.MPOL_INTERLEAVE,
			mpolPreferredMany, mpolWeightedInterleave:
			// systemd's numa_policy_is_valid() exempts only DEFAULT,
			// LOCAL and PREFERRED from needing a nodemask, so the two
			// newer modes belong here with bind and interleave rather
			// than with default and local.
			if len(desc.NumaNodes) == 0 {
				return &ServiceLoadError{
					ServiceName: name,
					Message: "numa-mempolicy=bind|interleave|preferred-many|" +
						"weighted-interleave requires numa-nodes",
				}
			}
		case unix.MPOL_DEFAULT, unix.MPOL_LOCAL:
			if len(desc.NumaNodes) > 0 {
				return &ServiceLoadError{
					ServiceName: name,
					Message:     "numa-mempolicy=default|local does not accept numa-nodes",
				}
			}
		}
	} else if len(desc.NumaNodes) > 0 {
		return &ServiceLoadError{
			ServiceName: name,
			Message:     "numa-nodes set without numa-mempolicy",
		}
	}

	return nil
}

// canFeedConsumer reports whether svc can be a log consumer's producer:
// process, bgprocess or scripted, with log-type = pipe (setupConsumerOf's
// rule).
func canFeedConsumer(svc service.Service) bool {
	return feedsConsumer(svc.Type(), svc.GetLogType())
}

func feedsConsumer(t service.ServiceType, log service.LogType) bool {
	switch t {
	case service.TypeProcess, service.TypeBGProcess, service.TypeScripted:
		return log == service.LogToPipe
	}
	return false
}

// cannotFeed is the refusal for a service that consumer is consumer-of.
func cannotFeed(consumer service.Service) string {
	return fmt.Sprintf("'%s' is consumer-of this service, so it must be process, bgprocess "+
		"or scripted with log-type = pipe", consumer.Name())
}

func (dl *DirLoader) findAndParse(name string) (*ServiceDescription, string, error) {
	// The name, argument included, is joined onto each service, init.d,
	// unit and overlay directory below, and Join resolves ".." — so
	// "a/../../tmp/x" or "x@/../../tmp/x" loaded a file from outside
	// every one of them. ValidateServiceName permits '/' (and anything
	// after '@'), so the check is here, where the paths are made.
	for _, elem := range strings.Split(name, "/") {
		if elem == ".." {
			return nil, "", &ServiceLoadError{
				ServiceName: name,
				Message:     "service name must not contain a '..' path element",
			}
		}
	}
	// Extract service argument from name@argument pattern
	baseName := name
	var serviceArg *string
	if idx := strings.IndexByte(name, '@'); idx >= 0 {
		baseName = name[:idx]
		arg := name[idx+1:]
		serviceArg = &arg
	}

	// "foo.service" is what an operator coming from systemctl types, and
	// to systemd it is the unit foo, whichever name is used: it is
	// another name of the service foo, loaded once. Read as a service of
	// its own, `slinitctl start sshd.service` and a later `slinitctl
	// start sshd` ran the daemon twice, and neither name showed the
	// other's state. Decided before anything is searched for; an
	// instance of a native template is not one (serviceSuffixTarget).
	if target, ok := dl.serviceSuffixTarget(name); ok {
		return nil, "", &systemdAliasError{name: name, target: target}
	}

	// Try full name first, then base name (for templates)
	searchNames := []string{name}
	if baseName != name {
		searchNames = append(searchNames, baseName)
	}

	src := &sourceList{}
	for _, dir := range dl.dirs {
		for _, sn := range searchNames {
			path := filepath.Join(dir, sn)
			src.file(path)
			// A mask made under the other name (`slinitctl mask
			// foo.service`, as systemctl users type it, wrote the link
			// foo.service) masks foo all the same.
			alt := ""
			if !strings.HasSuffix(sn, ".service") && src.file(path+".service") {
				alt = dl.suffixMask(dir, sn)
			}
			if alt != "" {
				return nil, "", &ServiceLoadError{
					ServiceName: name,
					Message:     fmt.Sprintf("service is masked (%s links to /dev/null)", alt),
					Err:         ErrServiceMasked,
				}
			}
			f, err := openConfigFile(path)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return nil, "", &ServiceLoadError{
					ServiceName: name,
					Message:     fmt.Sprintf("error reading %s: %v", path, err),
				}
			}
			// A description that is a link to /dev/null is masked, as a
			// systemd unit is (slinitctl mask): refused for every start,
			// and it shadows the same name further down the search path
			// and as a systemd unit.
			if IsMaskFile(path) {
				f.Close()
				return nil, "", &ServiceLoadError{
					ServiceName: name,
					Message:     fmt.Sprintf("service is masked (%s links to /dev/null)", path),
					Err:         ErrServiceMasked,
				}
			}

			// Parse and ParseWithArg, with every bad line collected
			// when the loader reports them all.
			desc := NewServiceDescription(name)
			desc.mainFile = path
			desc.sources = src
			var lineErrs []error
			if dl.allErrs {
				desc.lineErrs = &lineErrs
			}
			_, err = parseImpl(f, name, path, desc, 0, serviceArg)
			f.Close()
			if err == nil {
				// Apply conf.d overlays (if any) on top of the primary description.
				err = dl.applyOverlays(desc, name, baseName, serviceArg)
			}
			if err == nil {
				// Apply a sibling <service>.override file last, so the
				// upstart-style same-directory override has the final say.
				err = dl.applySiblingOverride(desc, name, path, serviceArg)
			}
			desc.lineErrs = nil
			if len(lineErrs) > 0 {
				return nil, "", errors.Join(append(lineErrs, err)...)
			}
			if err != nil {
				return nil, "", err
			}
			return desc, path, nil
		}
	}

	// Fallback: search init.d directories for SysV init scripts
	if len(dl.initDirs) > 0 {
		for _, dir := range dl.initDirs {
			path := filepath.Join(dir, name)
			src.file(path)
			is, err := isInitDScript(path)
			if err != nil {
				return nil, "", &ServiceLoadError{
					ServiceName: name,
					Message:     fmt.Sprintf("error reading %s: %v", path, err),
				}
			}
			if is {
				desc, err := initDToServiceDescription(dl.scripts, path)
				if err == nil {
					desc.sources = src
					if dl.settleInitDRefs(desc, name, dl.scan, true); dl.scan.stopped {
						err = errScriptsStopped
					}
				}
				if err != nil {
					return nil, "", &ServiceLoadError{
						ServiceName: name,
						Message:     fmt.Sprintf("init.d script '%s': %v", path, err),
					}
				}
				return desc, path, nil
			}
		}
	}

	// Fallback: search systemd unit directories for a .service unit.
	// Last, so a native description or an init.d script always wins —
	// a distro that ships both must not have slinit prefer the one the
	// admin did not write.
	if len(dl.systemdDirs) > 0 {
		// A slinit service name carries no extension, so "foo" looks for
		// foo.service; "foo.service" is accepted too, since that is what
		// an operator migrating from systemctl will type. An instance
		// with no unit of its own is read from its template.
		var paths []string
		for _, unitName := range SystemdUnitFileNames(name) {
			for _, dir := range dl.systemdDirs {
				paths = append(paths, filepath.Join(dir, unitName))
			}
		}
		for _, path := range paths {
			src.file(path)
			if systemdUnitMasked(path) {
				return nil, "", &ServiceLoadError{
					ServiceName: name,
					Message:     fmt.Sprintf("systemd unit %s is masked", path),
					Err:         ErrServiceMasked,
				}
			}
			if target := danglingInstanceAlias(path, name, dl.systemdDirs); target != "" {
				return nil, "", &systemdAliasError{name: name, target: target}
			}
			if IsSystemdUnit(path) {
				if target := systemdAliasTarget(path, name, dl.systemdDirs); target != "" {
					return nil, "", &systemdAliasError{name: name, target: target}
				}
				desc, err := systemdUnitDescription(dl.scope, path, name, dl.systemdDirs, src, dl.readsUnit)
				if err == nil {
					desc.fromSystemd = true
				}
				if err != nil {
					return nil, "", &ServiceLoadError{
						ServiceName: name,
						Message:     err.Error(),
					}
				}
				dl.dropMissingSystemdRefs(desc, name, path)
				dl.orderMountUnit(desc, name)
				return desc, path, nil
			}
		}
		// No foo.service: foo.socket with Accept=yes and foo@.service
		// are systemd's per-connection service, slinit's socket-accept.
		if base := strings.TrimSuffix(name, ".service"); !strings.Contains(base, "@") {
			src.search(base+".socket", dl.systemdDirs)
			src.search(base+"@.service", dl.systemdDirs)
			tmpl, ok, err := SystemdAcceptTemplate(dl.scope, dl.systemdDirs, base)
			if err != nil {
				return nil, "", &ServiceLoadError{ServiceName: name, Message: err.Error()}
			}
			if ok && !systemdUnitMasked(tmpl) {
				// The service name, as in base: "lpd.service" is lpd,
				// whose socket is lpd.socket.
				desc, err := systemdAcceptDescription(dl.scope, tmpl, base, dl.systemdDirs, src, dl.readsUnit)
				if err != nil {
					return nil, "", &ServiceLoadError{ServiceName: name, Message: err.Error()}
				}
				if !desc.SocketAccept {
					// The socket had no listener slinit can open
					// (systemd-coredump.socket's is a SEQPACKET one):
					// without it the template is no service at all.
					return nil, "", &ServiceLoadError{ServiceName: name,
						Message: fmt.Sprintf("%s.socket has no listener slinit can open, so %s is not loaded from it", strings.TrimSuffix(name, ".service"), tmpl)}
				}
				desc.fromSystemd = true
				dl.dropMissingSystemdRefs(desc, name, tmpl)
				return desc, tmpl, nil
			}
		}
	}

	return nil, "", &ServiceLoadError{
		ServiceName: name,
		Message:     "service description not found",
		Err:         ErrServiceNotFound,
	}
}

// applyOverlays merges every matching overlay file from overlayDirs into desc.
// For each configured overlay directory, it tries <dir>/<name> first, then
// <dir>/<baseName> (template fallback). Missing files are silently ignored.
// A parse error in any overlay is fatal (returned wrapped in ServiceLoadError).
func (dl *DirLoader) applyOverlays(desc *ServiceDescription, name, baseName string, serviceArg *string) error {
	if len(dl.overlayDirs) == 0 {
		return nil
	}

	// Search order: full name first, then base name for templates.
	candidates := []string{name}
	if baseName != "" && baseName != name {
		candidates = append(candidates, baseName)
	}

	// Deduplicate overlay files across (dir, candidate) pairs so a file is
	// applied at most once even if the same dir matches multiple candidates.
	applied := make(map[string]bool)

	for _, dir := range dl.overlayDirs {
		if dir == "" {
			continue
		}
		for _, cand := range candidates {
			path := filepath.Join(dir, cand)
			if applied[path] {
				continue
			}
			desc.sources.file(path)
			f, err := openConfigFile(path)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return &ServiceLoadError{
					ServiceName: name,
					Message:     fmt.Sprintf("error reading overlay %s: %v", path, err),
				}
			}
			parseErr := ParseOverlay(f, name, path, desc, serviceArg)
			f.Close()
			if parseErr != nil {
				return parseErr
			}
			applied[path] = true
		}
	}
	return nil
}

// openConfigFile opens a service description, overlay, override,
// include or init.d script for reading, refusing anything
// but a regular file. Loading runs with the loader's lock held (and a
// start or reload waits for it), so a FIFO at one of these paths would
// block the open until something opened its other end. O_NONBLOCK makes
// that open return at once; it has no effect on a regular file's reads.
// A missing file still reports an error os.IsNotExist recognises, and
// a symlink to /dev/null still reads as an empty file.
func openConfigFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		if null, nerr := os.Stat(os.DevNull); nerr == nil && os.SameFile(fi, null) {
			return f, nil
		}
		f.Close()
		return nil, fmt.Errorf("%s: not a regular file (%s)", path, fi.Mode().Type())
	}
	return f, nil
}

// applySiblingOverride applies an optional "<basePath>.override" file that
// sits in the same directory as the service file. This is upstart's
// `.override` mechanism: a drop-in that modifies stanzas of an existing
// service without editing the shipped file (so a distribution's packaged
// service survives operator tweaks without conffile conflicts). It reuses
// the overlay parser, so scalar settings replace and `+=` settings append.
// For templates the override sits next to the resolved base file and so
// applies to every instance. A missing override file is not an error; a
// parse error inside one is fatal.
func (dl *DirLoader) applySiblingOverride(desc *ServiceDescription, name, basePath string, serviceArg *string) error {
	overridePath := basePath + ".override"
	desc.sources.file(overridePath)
	f, err := openConfigFile(overridePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return &ServiceLoadError{
			ServiceName: name,
			Message:     fmt.Sprintf("error reading override %s: %v", overridePath, err),
		}
	}
	defer f.Close()
	return ParseOverlay(f, name, overridePath, desc, serviceArg)
}

func (dl *DirLoader) createService(name string, desc *ServiceDescription) service.Service {
	var svc service.Service
	switch desc.Type {
	case service.TypeProcess:
		svc = service.NewProcessService(dl.set, name)
	case service.TypeScripted:
		svc = service.NewScriptedService(dl.set, name)
	case service.TypeBGProcess:
		svc = service.NewBGProcessService(dl.set, name)
	case service.TypeTriggered:
		svc = service.NewTriggeredService(dl.set, name)
	default:
		svc = service.NewInternalService(dl.set, name)
	}
	// The settings go through the same function a reload uses. This
	// used to be a second copy of it, which had drifted: timeout-abort-
	// sec, timeout-start-failure-mode, exit-type, restart-randomized-
	// delay, restart-max-delay and notify-access = none were applied
	// only by a reload, so on a first load they did nothing.
	dl.updateTypeSpecificFields(svc, desc)
	return svc
}

// depKey names one dep by target-name + type; used to diff current
// against desc for the updateDependencies fast-path.
type depKey struct {
	name    string
	depType service.DependencyType
}

// descDepsMatchCurrent reports whether the on-disk description's
// declared deps exactly match svc's currently installed deps (by
// target name and type). Directory-based deps (waits-for.d etc.)
// disable the fast-path because their membership can drift on disk
// without a description-file rewrite — safest to fall through and
// let the full path re-resolve them.
//
// This is an optimisation, not a safety mechanism. It was introduced as
// one: a reload used to drop every edge and rebuild, which released each
// target whose requiredBy hit zero and stopped it before AddDep could
// require it again, so reloading `boot` took sshd and the rest down with
// it. Skipping unchanged descriptions hid that for most services but not
// for the ones with dependency directories — which are the milestones
// holding everything up, and the case where a changed directory is the
// reason you are reloading. updateDependencies now applies a diff,
// adding before removing, so a surviving edge is never taken away and no
// target loses its last holder in passing.
//
// Both sides compare what the description owns (ownedRecordDeps): the
// before: edges it declared, held by their targets, and not the ones
// other services' before: put on this record.
func descDepsMatchCurrent(rec *service.ServiceRecord, desc *ServiceDescription) bool {
	// Directory-based deps: any presence disables the fast-path.
	if len(desc.DependsOnD)+len(desc.DependsMSD)+
		len(desc.WaitsForD)+len(desc.PreparedByD) > 0 {
		return false
	}

	current := make(map[depKey]bool)
	for _, d := range ownedRecordDeps(rec) {
		current[depKey{name: d.to.Name(), depType: d.depType}] = true
	}

	wanted := make(map[depKey]bool)
	add := func(names []string, dt service.DependencyType) {
		for _, n := range names {
			wanted[depKey{name: n, depType: dt}] = true
		}
	}
	add(desc.DependsOn, service.DepRegular)
	add(desc.DependsMS, service.DepMilestone)
	add(desc.WaitsFor, service.DepWaitsFor)
	add(desc.Wants, service.DepSoft)
	add(desc.PreparedBy, service.DepPreparedBy)
	add(desc.After, service.DepAfter)
	add(desc.AfterOptional, service.DepAfter)
	add(desc.Before, service.DepBefore)
	add(desc.BeforeOptional, service.DepBefore)

	if len(current) != len(wanted) {
		return false
	}
	for k := range current {
		if !wanted[k] {
			return false
		}
	}
	return true
}

// resolvedDep is one dependency edge, with its target already loaded.
type resolvedDep struct {
	to      service.Service
	depType service.DependencyType
}

// resolveDependencies loads every dependency target a description asks
// for — including the ones behind depends-on.d / waits-for.d and friends —
// and returns the edges without touching the graph.
//
// Resolution is separated from application so reload can diff the wanted
// set against the installed one. It also means a failure to load a target
// happens before any edge is added or removed, instead of halfway through
// a tear-down that then needs unwinding.
func (dl *DirLoader) resolveDependencies(svc service.Service, desc *ServiceDescription, filePath string) ([]resolvedDep, error) {
	depSpecs := []struct {
		names    []string
		depType  service.DependencyType
		optional bool // when true, missing targets are silently skipped
	}{
		{desc.DependsOn, service.DepRegular, false},
		{desc.DependsMS, service.DepMilestone, false},
		{desc.WaitsFor, service.DepWaitsFor, desc.initd != nil},
		{desc.Wants, service.DepSoft, false},
		{desc.PreparedBy, service.DepPreparedBy, false},
		{desc.Before, service.DepBefore, false},
		{desc.After, service.DepAfter, false},
		// Advisory ordering hints from init.d/OpenRC — dropped when
		// the target isn't loadable rather than failing the parent. So
		// is a waits-for of an init.d script (use, want, Should-Start).
		{desc.BeforeOptional, service.DepBefore, true},
		{desc.AfterOptional, service.DepAfter, true},
	}

	var out []resolvedDep
	for _, spec := range depSpecs {
		for _, depName := range spec.names {
			// A before: makes its target wait for this service, not this
			// service wait for it: while the target loads, this one is
			// not a service it would be waiting on, and a waits-for back
			// to it is the same order said from the other end
			// (dracut-cmdline: Before=dracut-pre-udev; dracut-pre-udev:
			// Wants=, After=dracut-cmdline), not a cycle. Kept marked, the
			// target's edge back was refused as a cyclic dependency.
			// A real loop through a before: is found by checkBeforeCycles
			// or breakOrderingCycles. The same for a systemd unit's after:,
			// whose loop is real but broken once the tree is in, as systemd
			// breaks it, rather than refused depending on which of the two
			// units happened to load first (multipathd: Wants=
			// multipathd-queueing; multipathd-queueing: After=multipathd).
			// And for its Wants= with no After= on the same service, which
			// orders nothing in systemd: rpc-statd has Wants=rpc-statd-notify,
			// which is After=nfs-server, which has Wants= and After=rpc-statd.
			// unorderedWants opens that loop, once the tree is in; one of
			// dependencies alone is refused there (refuseLoops). A wants:
			// of any description waits for nothing to begin with.
			soft := spec.depType == service.DepWaitsFor || spec.depType == service.DepSoft ||
				spec.depType == service.DepBefore || spec.depType == service.DepAfter
			// Masked on disk is masked even when the target is still
			// loaded from before the mask: it gains no new edge (a
			// reload in any order cannot tie it back in). An edge it
			// already has stays: dropping it would release the target,
			// and a mask must not stop a running service — systemd's
			// daemon-reload does not; it refuses the next start.
			if soft && dl.maskedOnDisk(depName) {
				kept := false
				for _, d := range ownedRecordDeps(svc.Record()) {
					if d.to.Name() == depName && d.depType == spec.depType {
						out = append(out, resolvedDep{d.to, d.depType})
						kept = true
						break
					}
				}
				if !kept {
					fmt.Fprintf(os.Stderr, "slinit: service '%s': %s '%s' is masked; left out\n", svc.Name(), spec.depType, depName)
				}
				continue
			}
			var depSvc service.Service
			var err error
			systemd := dl.systemdLoaded[svc.Name()]
			unordered := spec.depType == service.DepSoft || systemd &&
				spec.depType == service.DepWaitsFor && !slices.Contains(desc.After, depName)
			// A slinit description's after: may lead back here without a
			// loop, too (a: after: c; c: before: b; b: waits-for: a).
			fileAfter := spec.depType == service.DepAfter && !systemd
			unmark := unordered || spec.depType == service.DepBefore || spec.depType == service.DepAfter
			if unmark && dl.loading[svc.Name()] {
				delete(dl.loading, svc.Name())
				dl.openWants[svc.Name()] = unordered || fileAfter
				depSvc, err = dl.loadServiceLocked(depName)
				delete(dl.openWants, svc.Name())
				dl.loading[svc.Name()] = true
			} else {
				depSvc, err = dl.loadServiceLocked(depName)
			}
			if err != nil {
				// A mount unit that does not load (it has a Requires= of a
				// service that is not installed) is left out of a systemd
				// unit, be it required. systemd fails that one start and
				// boots; refused here, the unit has all that waits for it
				// refused too, and boot with them.
				if systemd && mountUnitSuffix(depName) != "" {
					fmt.Fprintf(os.Stderr, "slinit: service '%s': %s '%s' left out: %v\n", svc.Name(), spec.depType, depName, err)
					continue
				}
				if spec.optional && errors.Is(err, ErrServiceNotFound) {
					if dl.descriptionExists(depName) { // what it needs is missing
						fmt.Fprintf(os.Stderr, "slinit: service '%s': %s '%s' left out: %v\n", svc.Name(), spec.depType, depName, err)
					}
					continue
				}
				// A masked target of a soft or ordering edge is dropped,
				// as systemd drops Wants=/After=/Before= of a masked unit:
				// masking one service must not make every service that
				// names it unloadable (boot's waits-for among them).
				if errors.Is(err, ErrServiceMasked) && soft {
					fmt.Fprintf(os.Stderr, "slinit: service '%s': %s '%s' is masked; left out\n", svc.Name(), spec.depType, depName)
					continue
				}
				return nil, fmt.Errorf("loading dependency '%s' for service '%s': %w",
					depName, svc.Name(), err)
			}
			if err := dl.checkLoadingCycle(svc, depSvc, spec.depType); err != nil {
				if !unordered {
					return nil, err
				}
				dl.wantsLoop = true
			}
			out = append(out, resolvedDep{depSvc, spec.depType})
		}
	}

	// Dependencies named by directory (e.g. waits-for.d)
	dirDepSpecs := []struct {
		dirs    []string
		depType service.DependencyType
	}{
		{desc.DependsOnD, service.DepRegular},
		{desc.DependsMSD, service.DepMilestone},
		{desc.WaitsForD, service.DepWaitsFor},
		{desc.PreparedByD, service.DepPreparedBy},
	}

	for _, spec := range dirDepSpecs {
		for _, dir := range spec.dirs {
			depDir := dir
			if !filepath.IsAbs(depDir) {
				depDir = filepath.Join(filepath.Dir(filePath), dir)
			}
			dirDeps, err := dl.resolveDepsFromDir(svc, depDir, spec.depType)
			if err != nil {
				return nil, err
			}
			out = append(out, dirDeps...)
		}
	}

	// A systemd unit's before: on a loop is dropped once the tree is
	// installed (breakOrderingCycles), as systemd drops the job; a slinit
	// description's is refused here, as dinit refuses it.
	if !dl.systemdLoaded[svc.Name()] {
		if err := checkBeforeCycles(svc, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// checkBeforeCycles refuses a before: this service could never keep:
// one naming itself, or one whose target it already waits for, directly
// or through the edges in the graph, as dinit refuses it
// (load-service.cc, check_cycle(settings.depends, before_svc)). Stored on
// its target, `a: before: x` makes x wait for a; if a waits for x, both
// sit in STARTING for good. The load-time cycle checks pass ordering
// edges over, which is right for after:, held by the service that waits;
// a before: is held by the other end and so needs this.
func checkBeforeCycles(svc service.Service, deps []resolvedDep) error {
	var starts []service.Service
	for _, d := range deps {
		if d.depType != service.DepBefore && d.depType.Waits() {
			starts = append(starts, d.to)
		}
	}
	// The before: edges other services put on svc: svc waits for those.
	for _, e := range svc.Record().Dependencies() {
		if e.DepType == service.DepBefore {
			starts = append(starts, e.To)
		}
	}
	for _, d := range deps {
		if d.depType != service.DepBefore {
			continue
		}
		if d.to == svc {
			return &ServiceLoadError{ServiceName: svc.Name(), Message: "before: names the service itself"}
		}
		seen := map[service.Service]bool{svc: true}
		queue := slices.Clone(starts)
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			if cur == d.to {
				return &ServiceLoadError{ServiceName: svc.Name(), Message: fmt.Sprintf(
					"cyclic dependency: before: %s, but this service already waits for %s", d.to.Name(), d.to.Name())}
			}
			if seen[cur] {
				continue
			}
			seen[cur] = true
			for _, e := range cur.Record().Dependencies() {
				if e.Waits() {
					queue = append(queue, e.To)
				}
			}
		}
	}
	return nil
}

// checkLoadingCycle refuses a dependency on a service that is still being
// loaded further up this load: the edge would close a cycle. A service is
// in the set before its dependencies load, so loadServiceLocked hands the
// half-loaded one back instead of reaching loadServiceImpl's check; a
// cycle used to load, and once started, every service on it sat in
// STARTING waiting for the next. As in dinit, every type that waits for
// its target counts. before and after only order, and a pair of them
// naming each other is how one ordering is written from both ends. A
// wants: waits for nothing, and may name the service further up that is
// ordered after it; a loop it does close is refused in settleLoad, with
// the whole tree in. So may the edge back to a service that is loading
// what it only wants: (or a systemd unit a Wants= with no After=).
func (dl *DirLoader) checkLoadingCycle(svc, dep service.Service, depType service.DependencyType) error {
	if !depType.Holds() || !depType.Waits() {
		return nil
	}
	if !dl.loading[dep.Name()] {
		dl.wantsLoop = dl.wantsLoop || dl.openWants[dep.Name()]
		return nil
	}
	return &ServiceLoadError{
		ServiceName: svc.Name(),
		Message:     fmt.Sprintf("cyclic dependency on '%s'", dep.Name()),
	}
}

func (dl *DirLoader) loadDependencies(svc service.Service, desc *ServiceDescription, filePath string) error {
	deps, err := dl.resolveDependencies(svc, desc, filePath)
	if err != nil {
		return err
	}
	for _, d := range deps {
		addResolvedDep(svc, d)
	}
	return nil
}

// addResolvedDep installs one edge svc's description declares. A before:
// is held by its target, as in dinit (see service.DepBefore): `a: before:
// x` is x waiting for a. It used to be installed on a, and since the
// holder of an ordering edge waits for its target, a started after x —
// the opposite of what it declared.
func addResolvedDep(svc service.Service, d resolvedDep) {
	if d.depType == service.DepBefore {
		d.to.Record().AddDep(svc, service.DepBefore)
		return
	}
	svc.Record().AddDep(d.to, d.depType)
}

// rmResolvedDep removes an edge addResolvedDep installed.
func rmResolvedDep(svc service.Service, d resolvedDep) {
	if d.depType == service.DepBefore {
		d.to.Record().RmDep(svc, service.DepBefore)
		return
	}
	svc.Record().RmDep(d.to, d.depType)
}

// ownedDeps returns the edges svc's description declared, in the form
// resolveDependencies gives them: its own dependencies except the BEFORE
// edges other services' before: put on it, and the BEFORE edges its own
// before: put on other services.
func ownedDeps(svc service.Service) []resolvedDep { return ownedRecordDeps(svc.Record()) }

func ownedRecordDeps(rec *service.ServiceRecord) []resolvedDep {
	var out []resolvedDep
	for _, d := range rec.Dependencies() {
		if d.DepType != service.DepBefore {
			out = append(out, resolvedDep{d.To, d.DepType})
		}
	}
	for _, d := range rec.Dependents() {
		if d.DepType == service.DepBefore {
			out = append(out, resolvedDep{d.From, service.DepBefore})
		}
	}
	return out
}

func (dl *DirLoader) resolveDepsFromDir(svc service.Service, dir string, depType service.DependencyType) ([]resolvedDep, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil // directory doesn't exist, that's OK
		}
		return nil, fmt.Errorf("reading dependency directory %s: %w", dir, err)
	}

	var out []resolvedDep
	for _, entry := range entries {
		if entry.IsDir() || entry.Name()[0] == '.' {
			continue
		}

		depName := entry.Name()
		depSvc, err := dl.loadServiceLocked(depName)
		if err != nil {
			// An entry whose service is gone is ignored, as in dinit. It used
			// to fail the service holding the directory, and with boot that
			// means no boot, for having removed one service's file. Only this
			// entry being missing counts: anything else, such as a syntax error
			// or a missing dependency further down, is still an error.
			var loadErr *ServiceLoadError
			if errors.As(err, &loadErr) && loadErr.ServiceName == depName &&
				errors.Is(loadErr.Err, ErrServiceNotFound) {
				fmt.Fprintf(os.Stderr, "slinit: ignoring unresolved dependency '%s' in dependency directory '%s'\n",
					depName, dir)
				continue
			}
			return nil, fmt.Errorf("loading dependency '%s' from directory '%s': %w",
				depName, dir, err)
		}
		if err := dl.checkLoadingCycle(svc, depSvc, depType); err != nil {
			return nil, err
		}
		out = append(out, resolvedDep{depSvc, depType})
	}

	return out, nil
}

// logSettable is implemented by process-based services that support log configuration.
type logSettable interface {
	SetLogType(service.LogType)
	SetLogBufMax(int)
	SetLogFileDetails(path string, perms, uid, gid int)
}

// resolveAlertLevel picks the effective severity threshold for the
// s6-log-style alert channel. When alert-file is declared but the
// operator did not spell out alert-level, we fall back to "warn" (4)
// — the same default operators expect from most severity-routed sinks
// and the one s6-log itself recommends. Returns -1 (disabled) when no
// alert-file is set.
func resolveAlertLevel(alertFile string, parsed int) int {
	if alertFile == "" {
		return -1
	}
	if parsed < 0 {
		return 4 // syslog "warn"
	}
	return parsed
}

// applyLogSettings applies log type configuration to a process-based service.
func applyLogSettings(svc logSettable, desc *ServiceDescription) {
	switch desc.LogType {
	case service.LogNone:
		// Set too: a reload of a stopped service updates the record in
		// place, and a log type the file no longer names must go.
		svc.SetLogType(desc.LogType)
	case service.LogToBuffer:
		svc.SetLogType(desc.LogType)
		svc.SetLogBufMax(desc.LogBufMax)
	case service.LogToPipe:
		svc.SetLogType(desc.LogType)
	case service.LogToFile, service.LogToJournal:
		svc.SetLogType(desc.LogType)
		svc.SetLogFileDetails(desc.LogFile, desc.LogFilePerms, desc.LogFileUID, desc.LogFileGID)
		if js, ok := svc.(interface {
			SetJournalOutput(service.LogRotatorConfig)
		}); ok {
			js.SetJournalOutput(service.LogRotatorConfig{
				MaxSize: desc.LogMaxSize, MaxFiles: desc.LogMaxFiles, MinFiles: desc.LogMinFiles, RotateTime: desc.LogRotateTime,
				Includes: desc.LogInclude, Excludes: desc.LogExclude, Select: desc.LogSelect,
				RateInterval: desc.LogRateLimitInterval, RateBurst: desc.LogRateLimitBurst, LogLevelMax: desc.LogLevelMax,
				SyslogIdent: desc.SyslogIdentifier, DefaultLevel: desc.SyslogLevel,
				NoLevelPrefix: desc.SyslogLevelPrefix != nil && !*desc.SyslogLevelPrefix, ExtraFields: desc.journalLineFields(),
				SanitizeChar: desc.LogSanitizeChar, SanitizeExtra: desc.LogSanitizeExtra, MaxLineLength: desc.LogMaxLineLength,
				TimestampMode: desc.LogTimestamp, LinePrefix: desc.LogLinePrefix, ReadBufferSize: desc.LogReadBufferSize,
			})
		}
		// stderr-logfile is a process-service knob: scripted and
		// bgprocess services do not run the stdio plumbing it hooks
		// into. Asserted rather than added to logSettable so the
		// interface keeps describing what every type can do.
		// Set even when empty, so a reload that drops it takes it away.
		if ps, ok := svc.(interface{ SetStderrLogFile(string) }); ok {
			ps.SetStderrLogFile(desc.StderrLogFile)
		}
		if desc.StderrLogFile != "" {
			if ps, ok := svc.(interface {
				SetStderrLogRotation(int64, int, time.Duration)
			}); ok {
				ps.SetStderrLogRotation(desc.StderrMaxSize, desc.StderrMaxFiles,
					desc.StderrRotateTime)
			}
		}
	case service.LogToCommand:
		svc.SetLogType(desc.LogType)
	}
}

// resolveServiceDirs turns the parsed *-directory name lists into
// absolute process.ServiceDir specs. Bases follow systemd.exec(5): for
// the system instance runtime-directory→/run, state-directory→/var/lib,
// cache-directory→/var/cache, logs-directory→/var/log,
// configuration-directory→/etc; for a user instance $XDG_RUNTIME_DIR,
// $XDG_STATE_HOME, $XDG_CACHE_HOME, $XDG_STATE_HOME/log and
// $XDG_CONFIG_HOME (ManagerScope). A base the user scope does not know
// is refused at load (validateDesc), so it is never "" here. Only
// runtime-directory entries are volatile (removed on stop). Modes
// default to 0755.
func resolveServiceDirs(desc *ServiceDescription, scope *ManagerScope) []process.ServiceDir {
	var out []process.ServiceDir
	add := func(names []string, mode *uint32, volatile bool, kind string) {
		m := os.FileMode(0o755)
		if mode != nil {
			m = process.DirMode(*mode)
		}
		base := scope.serviceDirRoot(kind)
		for _, n := range names {
			out = append(out, process.ServiceDir{
				Path:     filepath.Join(base, n),
				Base:     base,
				Mode:     m,
				Volatile: volatile,
				Kind:     kind,
			})
		}
	}
	add(desc.RuntimeDirs, desc.RuntimeDirMode, true, "runtime")
	add(desc.StateDirs, desc.StateDirMode, false, "state")
	add(desc.CacheDirs, desc.CacheDirMode, false, "cache")
	add(desc.LogsDirs, desc.LogsDirMode, false, "logs")
	add(desc.ConfigDirs, desc.ConfigDirMode, false, "configuration")
	return out
}

// ConfigurationDirectories are the absolute paths of desc's
// configuration-directory entries in scope (nil: the system instance),
// as a start would make them. For slinit-check.
func ConfigurationDirectories(desc *ServiceDescription, scope *ManagerScope) []string {
	var out []string
	for _, d := range resolveServiceDirs(desc, scope) {
		if d.Kind == "configuration" && d.Base != "" {
			out = append(out, d.Path)
		}
	}
	return out
}

// ServiceDirectories are the absolute paths of all the *-directory
// entries of desc in scope, which a start makes. For slinit-check.
func ServiceDirectories(desc *ServiceDescription, scope *ManagerScope) []string {
	var out []string
	for _, d := range resolveServiceDirs(desc, scope) {
		if d.Base != "" {
			out = append(out, d.Path)
		}
	}
	return out
}

// scopeAction is a system action as the instance can take it: a user
// instance cannot soft-reboot or kexec the machine, so those (new in
// 4.15.0) are left out there with a warning, as systemd's user manager
// ignores every action but exit (emergency-action.c). reboot, poweroff
// and halt are kept as they always were: a user instance ends on them.
func scopeAction(scope *ManagerScope, name, setting string, a service.SystemAction) service.SystemAction {
	if !scope.IsUser() || (a != service.ActionSoftReboot && a != service.ActionKexec) {
		return a
	}
	if OnIgnoredSetting != nil {
		OnIgnoredSetting(name, setting, a.String(), "a user instance cannot soft-reboot or kexec the machine; "+
			"of the system actions only exit is for it, as in systemd's user manager")
	}
	return service.ActionNone
}

// applyToService applies parsed configuration to the service record.
func applyToService(svc service.Service, desc *ServiceDescription, scope *ManagerScope) {
	rec := svc.Record()
	rec.SetDescription(desc.Description)
	rec.SetAuthor(desc.Author)
	rec.SetVersion(desc.Version)
	rec.SetUsage(desc.Usage)
	rec.SetRequiredPaths(desc.RequiredFiles, desc.RequiredDirs)
	rec.SetPredicates(desc.Predicates)
	rec.SetFailureAction(scopeAction(scope, desc.Name, "failure-action", desc.FailureAction))
	rec.SetSuccessAction(scopeAction(scope, desc.Name, "success-action", desc.SuccessAction))
	rec.SetActionExitStatus(true, desc.FailureActionExitStatus)
	rec.SetActionExitStatus(false, desc.SuccessActionExitStatus)
	rec.SetStartLimitAction(scopeAction(scope, desc.Name, "start-limit-action", desc.StartLimitAction))
	rec.SetRebootArgument(desc.RebootArgument)
	rec.SetRuntimeMax(desc.RuntimeMaxSec)
	rec.SetRuntimeMaxExtra(desc.RuntimeRandomizedExtra)
	rec.SetJobTimeout(desc.JobTimeoutSec)
	rec.SetJobRunningTimeout(desc.JobRunningTimeoutSec)
	rec.SetJobTimeoutAction(scopeAction(scope, desc.Name, "job-timeout-action", desc.JobTimeoutAction), desc.JobTimeoutRebootArgument)
	rec.SetOOMPolicy(desc.OOMPolicy)
	rec.SetPSIMemoryWatch(desc.MemoryPressureWatch, desc.MemoryPressureThreshold)
	rec.SetPSICPUWatch(desc.CPUPressureWatch, desc.CPUPressureThreshold)
	rec.SetPSIIOWatch(desc.IOPressureWatch, desc.IOPressureThreshold)
	rec.SetPressureExport(desc.MemoryPressureExport, desc.CPUPressureExport, desc.IOPressureExport)
	rec.SetManagedOOM(desc.ManagedOOM)
	rec.SetCredentials(importCredentials(desc.Credentials, desc.ImportCredentials, func(store string, err error) {
		if OnServiceWarning != nil {
			OnServiceWarning(desc.Name, fmt.Sprintf("import-credential: nothing is imported from %s, which cannot be read: %v", store, err))
		}
	}))
	rec.SetDynamicUser(desc.DynamicUser)
	rec.SetFDStoreMax(desc.FileDescriptorStoreMax)
	rec.SetFDStorePreserve(desc.FileDescriptorStorePreserve)
	// Every setting below is applied whether or not the description
	// names it, so a reload that drops one drops it from the service
	// too; the zero value is what a fresh load leaves.
	// TestReloadEqualsFreshLoad holds this.
	rec.SetExtraCommands(desc.ExtraCommands)
	rec.SetExtraStartedCommands(desc.ExtraStartedCommands)
	rec.SetAutoRestart(desc.AutoRestart)
	rec.SetSmoothRecovery(desc.SmoothRecovery)
	rec.SetFailureConditions(desc.FailureConditions)
	rec.SetManualStart(desc.ManualStart)
	rec.SetRefuseManualStart(desc.RefuseManualStart)
	rec.SetRefuseManualStop(desc.RefuseManualStop)
	rec.SetStopWhenUnneeded(desc.StopWhenUnneeded)
	rec.SetNeverUnneeded(desc.NeverUnneeded)
	rec.SetNormalExitCodes(desc.NormalExitCodes)
	rec.SetRestartForceExitCodes(desc.RestartForceExitCodes)
	rec.SetRestartForceExitSignals(desc.RestartForceExitSignals)
	rec.SetRestartMode(desc.RestartMode)
	applyStabilitySettings(rec, desc)
	rec.SetNormalExitSignals(desc.NormalExitSignals)
	rec.SetSuccessExitStatus(desc.SuccessExitCodes, desc.SuccessExitSignals)
	rec.SetFlags(desc.Flags)
	rec.SetTermSignal(desc.TermSignal)
	rec.SetSendSIGHUP(desc.SendSIGHUP)
	rec.SetReloadSignal(desc.ReloadSignal)
	rec.SetChainTo(desc.ChainTo)
	rec.SetPartOf(desc.PartOf)
	rec.SetConflicts(desc.Conflicts)
	rec.SetOnFailure(desc.OnFailure)
	rec.SetOnSuccess(desc.OnSuccess)
	rec.SetUpholds(desc.Upholds)
	rec.SetReloadPropagation(desc.PropagatesReloadTo, desc.ReloadPropagatedFrom)
	rec.SetStopPropagation(desc.PropagatesStopTo, desc.StopPropagatedFrom)
	if desc.SocketPath != "" {
		rec.SetSocketDetails(desc.SocketPath, defaultSocketMode, -1, -1)
		rec.SetSocketPaths(desc.SocketPaths)
	} else {
		rec.SetSocketDetails("", 0, 0, 0)
		rec.SetSocketPaths(nil)
	}
	rec.SetProvides(desc.Provides)
	rec.SetEnableVia(desc.EnableVia)
	rec.SetUtmpDetails(desc.InittabID, desc.InittabLine)

	// Process attributes
	rec.SetNice(desc.Nice)
	rec.SetOOMScoreAdj(desc.OOMScoreAdj)
	rec.SetUmask(desc.Umask)
	rec.SetStartOnPaths(desc.StartOnPaths)
	rec.SetStartOnPathMkdir(desc.StartOnPathMkdir)
	rec.SetStartOnPathLimit(desc.StartOnPathLimit)
	rec.SetStartOnPathRerun(desc.StartOnPathRerun)
	rec.SetAppArmor(desc.AppArmorLoad, desc.AppArmorSwitch)
	rec.SetDebug(desc.Debug)
	if dirs := resolveServiceDirs(desc, scope); len(dirs) > 0 {
		rec.SetServiceDirs(dirs, desc.RuntimeDirPreserve)
	} else {
		rec.SetServiceDirs(nil, 0)
	}
	rec.SetNoNewPrivs(desc.NoNewPrivs)
	rec.SetCgroupPath(desc.CgroupPath)
	// Outside the branch above on purpose: `slice` stands on its own.
	// It used to be applied only alongside an explicit `cgroup`, so a
	// service that set slice by itself was silently placed in the
	// daemon's default cgroup instead of its slice — no grouping, and
	// no diagnostic. EffectiveCgroupPath still prefers cgroupPath when
	// both are set, so the precedence is unchanged.
	rec.SetSlice(desc.Slice)
	rec.SetSliceSettings(desc.SliceSettings)
	rec.SetCgroupImplied(desc.sliceImplied)
	rec.SetDeviceFilter(desc.DevicePolicy, desc.DeviceAllow)
	rec.SetIPFilter(desc.IPAddressAllow, desc.IPAddressDeny)
	rec.SetBindFilter(desc.SocketBindAllow, desc.SocketBindDeny)
	rec.SetIfaceFilter(desc.RestrictNetworkInterfaces, desc.BindNetworkInterface)
	rec.SetDelegate(desc.Delegate, desc.DelegateControllers)
	rec.SetDelegateSubgroup(desc.DelegateSubgroup)
	if desc.Delegate && desc.CgroupPath == "" && desc.Slice == "" {
		// Only a cgroup of the service's own can be handed over; the
		// daemon's default one is shared with other services.
		fmt.Fprintf(os.Stderr, "slinit: service %q: delegate = yes needs cgroup = or "+
			"slice =; without one nothing is delegated\n", svc.Name())
	}
	// Cgroup settings: user-declared cgroup-setting entries + Bucket C
	// cpuset-partition. The startup-* values (startup-allowed-cpus
	// among them) go on their own, below.
	var cgSettings []process.CgroupSetting
	for _, cs := range desc.CgroupSettings {
		cgSettings = append(cgSettings, process.CgroupSetting{File: cs.File, Value: cs.Value, Device: cs.Device})
	}
	if desc.CpusetPartition != "" {
		cgSettings = append(cgSettings, process.CgroupSetting{
			File: "cpuset.cpus.partition", Value: desc.CpusetPartition,
		})
	}
	rec.SetCgroupSettings(cgSettings)
	var startupCg []process.CgroupSetting
	for _, cs := range desc.StartupCgroups {
		startupCg = append(startupCg, process.CgroupSetting{File: cs.File, Value: cs.Value})
	}
	rec.SetStartupCgroupSettings(startupCg)
	ioClass, ioLevel := 0, 0
	if desc.IOPrio != "" {
		if class, level := parseIOPrio(desc.IOPrio); class >= 0 {
			ioClass, ioLevel = class, level
		}
	}
	rec.SetIOPrio(ioClass, ioLevel)

	// Resource limits
	applyRlimits(rec, desc)

	// Capabilities
	// The capability lists were validated when the file was parsed, so
	// a parse error cannot happen here; an empty list clears them.
	var ambient, bounding []uintptr
	if desc.Capabilities != "" {
		ambient, _ = process.ParseCapabilities(desc.Capabilities)
	}
	if desc.CapabilityBoundingSet != "" {
		bounding, _ = process.ParseCapabilities(desc.CapabilityBoundingSet)
	}
	rec.SetAmbientCaps(ambient)
	rec.SetBoundingCaps(bounding)
	rec.SetBoundingCapsNone(desc.CapabilityBoundingNone)
	var bits uint32
	if desc.Securebits != "" {
		bits, _ = process.ParseSecurebits(desc.Securebits)
	}
	rec.SetSecurebits(bits)
	rec.SetCPUAffinity(desc.CPUAffinity)

	// Real-time scheduling. policySet=false keeps the inherited policy
	// and makes the runner ignore the rest.
	if desc.SchedPolicySet {
		rec.SetSchedPolicy(desc.SchedPolicy, true)
		rec.SetSchedPriority(desc.SchedPriority)
		rec.SetSchedDeadlineParams(desc.SchedRuntime, desc.SchedDeadline, desc.SchedPeriod)
		rec.SetSchedResetOnFork(desc.SchedResetOnFork)
	} else {
		rec.SetSchedPolicy(0, false)
		rec.SetSchedPriority(0)
		rec.SetSchedDeadlineParams(0, 0, 0)
		rec.SetSchedResetOnFork(false)
	}

	// Memory locking + NUMA (applied via slinit-runner)
	rec.SetMemoryTHP(desc.MemoryTHP)
	rec.SetKeyringMode(desc.KeyringMode)
	rec.SetMlockallFlags(desc.MlockallFlags)
	if desc.NumaMempolicySet {
		rec.SetNumaMempolicy(desc.NumaMempolicy, true)
		rec.SetNumaNodes(desc.NumaNodes)
	} else {
		rec.SetNumaMempolicy(0, false)
		rec.SetNumaNodes(nil)
	}

	// Namespace isolation (Linux clone flags)
	var cloneflags uintptr
	// private-pids adds CLONE_NEWPID at exec, for the main process
	// only (process.StartProcess).
	if desc.NamespacePID {
		cloneflags |= syscall.CLONE_NEWPID
	}
	if desc.NamespaceMount {
		cloneflags |= syscall.CLONE_NEWNS
	}
	if desc.NamespaceNet {
		cloneflags |= syscall.CLONE_NEWNET
	}
	if desc.NamespaceUTS {
		cloneflags |= syscall.CLONE_NEWUTS
	}
	if desc.NamespaceIPC {
		cloneflags |= syscall.CLONE_NEWIPC
	}
	if desc.NamespaceUser {
		cloneflags |= syscall.CLONE_NEWUSER
	}
	if desc.NamespaceCgroup {
		cloneflags |= syscall.CLONE_NEWCGROUP
	}
	// systemd-style filesystem sandbox: any non-default value implies a
	// private mount namespace. Recorded on the service record so the
	// runner sets up the requested isolation inside that ns.
	sandbox := service.SandboxConfig{
		PrivateTmp:           desc.PrivateTmp,
		PrivateDevices:       desc.PrivateDevices,
		ProtectSystem:        desc.ProtectSystem,
		ReadOnlyPaths:        desc.ReadOnlyPaths,
		ReadWritePaths:       desc.ReadWritePaths,
		ProtectHome:          desc.ProtectHome,
		InaccessiblePaths:    desc.InaccessiblePaths,
		NoExecPaths:          desc.NoExecPaths,
		ExecPaths:            desc.ExecPaths,
		NetworkNamespacePath: desc.NetworkNamespacePath,
		IPCNamespacePath:     desc.IPCNamespacePath,
		ProtectProc:          desc.ProtectProc,
		ProcSubset:           desc.ProcSubset,
		BindPaths:            desc.BindPaths,
		BindReadOnlyPaths:    desc.BindReadOnlyPaths,
		TemporaryFileSystem:  desc.TemporaryFileSystem,
	}
	if sandbox.Active() {
		cloneflags |= syscall.CLONE_NEWNS
		rec.SetSandbox(sandbox)
	} else {
		rec.SetSandbox(service.SandboxConfig{})
	}

	// systemd-style seccomp-bpf filter. Recorded on the service
	// record; the runner compiles+installs it pre-exec.
	seccompCfg := service.SeccompConfig{
		Filter:        desc.SystemCallFilter,
		Architectures: desc.SystemCallArchitectures,
		ErrorAction:   desc.SystemCallErrorNumber,
		LogFilter:     desc.SystemCallLog,
		IOUringFilter: desc.IOUringFilter,
	}
	if seccompCfg.Active() {
		rec.SetSeccomp(seccompCfg)
	} else {
		rec.SetSeccomp(service.SeccompConfig{})
	}

	// systemd-style Restrict*/Protect* hardening cluster.
	hardeningCfg := service.HardeningConfig{
		ProtectKernelTunables:   desc.ProtectKernelTunables,
		ProtectKernelModules:    desc.ProtectKernelModules,
		ProtectKernelLogs:       desc.ProtectKernelLogs,
		ProtectClock:            desc.ProtectClock,
		ProtectControlGroups:    desc.ProtectControlGroups,
		ProtectHostname:         desc.ProtectHostname,
		LockPersonality:         desc.LockPersonality,
		RestrictRealtime:        desc.RestrictRealtime,
		RestrictNamespaces:      desc.RestrictNamespaces,
		RestrictNamespacesAllow: desc.RestrictNamespacesAllow,
		RestrictSUIDSGID:        desc.RestrictSUIDSGID,
		RestrictFileSystems:     desc.RestrictFileSystems,
		RestrictAddressFamilies: desc.RestrictAddressFamilies,
		RestrictAFEnabled:       desc.RestrictAFEnabled,
		MemoryDenyWriteExecute:  desc.MemoryDenyWriteExecute,
	}
	// Bucket B — legacy-safe niches. Threaded as individual fields on
	// the record because they don't share a cluster gate.
	rec.SetCoredumpFilter(desc.CoredumpFilter)
	rec.SetTimerSlackNsec(desc.TimerSlackNsec)
	rec.SetMemoryKSM(desc.MemoryKSM)
	rec.SetPersonality(desc.Personality)
	rec.SetIgnoreSIGPIPE(desc.IgnoreSIGPIPE)
	rec.SetRemoveIPC(desc.RemoveIPC)
	rec.SetUtmpMode(desc.UtmpMode)

	// Bucket C — v261/262 catch-up. cpuset-partition + startup-*
	// piggyback on CgroupSettings below via cgroupBucketCSettings; the
	// remaining fields (timeout-stop-failure-mode, watchdog-signal,
	// final-kill-signal, restart-kill-signal, kill-mode, quotas,
	// accounting) are recorded here for the state machine to consume.
	rec.SetCpusetPartition(desc.CpusetPartition)
	rec.SetCacheDirectoryQuota(desc.CacheDirectoryQuota)
	rec.SetLogsDirectoryQuota(desc.LogsDirectoryQuota)
	rec.SetStateDirectoryQuota(desc.StateDirectoryQuota)
	rec.SetCacheDirectoryAccounting(desc.CacheDirectoryAccounting)
	rec.SetLogsDirectoryAccounting(desc.LogsDirectoryAccounting)
	rec.SetStateDirectoryAccounting(desc.StateDirectoryAccounting)
	rec.SetTimeoutStopFailureMode(desc.TimeoutStopFailureMode)
	rec.SetWatchdogSignal(desc.WatchdogSignal)
	rec.SetFinalKillSignal(desc.FinalKillSignal)
	rec.SetSurviveFinalKillSignal(desc.SurviveFinalKillSignal)
	rec.SetRestartKillSignal(desc.RestartKillSignal)
	rec.SetKillMode(desc.KillMode)

	// Bucket D — env + credential pipeline.
	rec.SetPassEnvironment(desc.PassEnvironment, desc.PassEnvSet)
	rec.SetInheritEnvironment(desc.InheritEnvironment, desc.InheritEnvSet)
	rec.SetUnsetEnvironment(desc.UnsetEnvironment)
	rec.SetExecSearchPath(desc.ExecSearchPath)
	rec.SetStandardInput(desc.StandardInput, desc.StandardInputSet)
	rec.SetStandardInputFile(desc.StandardInputFile)
	var ofs []service.OpenFileRecord
	if len(desc.OpenFiles) > 0 {
		ofs = make([]service.OpenFileRecord, len(desc.OpenFiles))
		for i, f := range desc.OpenFiles {
			ofs[i] = service.OpenFileRecord{Path: f.Path, FDName: f.FDName, Options: f.Options}
		}
	}
	rec.SetOpenFiles(ofs)
	rec.SetImportCredentials(desc.ImportCredentials)
	rec.SetNotifyAccess(desc.NotifyAccess, desc.NotifyAccessSet)
	rec.SetSocketReusePort(desc.SocketReusePort)
	rec.SetReloadNotify(desc.ReloadNotify)
	rec.SetSocketProtocol(desc.SocketProtocol)
	rec.SetSocketMulticastGroup(desc.SocketMulticastGroup)
	rec.SetSocketAccept(desc.SocketAccept)
	rec.SetSocketOptions(desc.SocketOpts)
	rec.SetStartOnMount(desc.StartOnMount)
	rec.SetWantsMountsFor(desc.WantsMountsFor)
	rec.SetInlineEnv(desc.Environment)
	rec.SetEnvFileSystemd(desc.EnvFileSystemd)
	_ = rec.SetStartOnCalendar(desc.StartOnCalendar, desc.StartOnCalendarMore...) // checked by the parser
	rec.SetStartOnCalendarPersistent(desc.StartOnCalendarPersistent)
	rec.SetStartOnCalendarWake(desc.StartOnCalendarWake)
	rec.SetStartOnCalendarRandomizedDelay(desc.StartOnCalendarRandomizedDelay)
	rec.SetStartOnCalendarFixedRandomDelay(desc.StartOnCalendarFixedRandomDelay)
	rec.SetStartOnCalendarRandomizedOffset(desc.StartOnCalendarRandomizedOffset)
	rec.SetStartOnClockChange(desc.StartOnClockChange, desc.StartOnTimezoneChange)
	rec.SetStartOnMonotonic(desc.StartOnBootSec, desc.StartOnUnitActiveSec)
	rec.SetStartOnActiveSec(desc.StartOnActiveSec)
	rec.SetStartOnMore(desc.StartOnBootMore, desc.StartOnActiveMore)
	rec.SetStartOnUnitInactiveSec(desc.StartOnUnitInactiveSec)
	rec.SetGuessMainPID(desc.GuessMainPID)
	rec.SetRemainAfterExit(desc.RemainAfterExit)
	rec.SetSandboxHooks(desc.SandboxHooks)
	rec.SetSELinuxContext(desc.SELinuxContext)
	rec.SetSMACKProcessLabel(desc.SMACKProcessLabel)
	rec.SetTTYPath(desc.TTYPath)
	rec.SetTTYColumns(desc.TTYColumns)
	rec.SetTTYRows(desc.TTYRows)
	rec.SetTTYVHangup(desc.TTYVHangup)
	rec.SetTTYVTDisallocate(desc.TTYVTDisallocate)
	rec.SetTTYReset(desc.TTYReset)
	if !hardeningCfg.Active() {
		rec.SetHardening(service.HardeningConfig{})
	} else {
		rec.SetHardening(hardeningCfg)
		// Five of the knobs need mount operations
		// (protect-kernel-tunables → /proc/sys, /sys and other /proc
		// knobs, protect-control-groups → /sys/fs/cgroup,
		// protect-kernel-logs → /dev/kmsg and /proc/kmsg,
		// protect-kernel-modules → /usr/lib/modules,
		// protect-hostname → /proc/sys/kernel/{host,domain}name).
		// Auto-imply CLONE_NEWNS so the runner has a private mount
		// namespace to apply them in without touching the host fs.
		if hardeningCfg.ProtectKernelTunables ||
			hardeningCfg.ProtectControlGroups ||
			hardeningCfg.ProtectKernelLogs ||
			hardeningCfg.ProtectKernelModules ||
			hardeningCfg.ProtectHostname {
			cloneflags |= syscall.CLONE_NEWNS
		}
	}
	rec.SetCloneflags(cloneflags)
	rec.SetHostMounts(desc.NamespaceMountOff)
	rec.SetPrivateUsers(desc.PrivateUsers)

	// User namespace UID/GID mappings
	rec.SetUidMappings(nil)
	rec.SetGidMappings(nil)
	if len(desc.NamespaceUidMap) > 0 {
		maps := make([]syscall.SysProcIDMap, len(desc.NamespaceUidMap))
		for i, m := range desc.NamespaceUidMap {
			maps[i] = syscall.SysProcIDMap{
				ContainerID: m.ContainerID,
				HostID:      m.HostID,
				Size:        m.Size,
			}
		}
		rec.SetUidMappings(maps)
	}
	if len(desc.NamespaceGidMap) > 0 {
		maps := make([]syscall.SysProcIDMap, len(desc.NamespaceGidMap))
		for i, m := range desc.NamespaceGidMap {
			maps[i] = syscall.SysProcIDMap{
				ContainerID: m.ContainerID,
				HostID:      m.HostID,
				Size:        m.Size,
			}
		}
		rec.SetGidMappings(maps)
	}
}

// setupConsumerOf establishes the consumer-of relationship between services.
// The consumer's stdin is connected to the producer's stdout/stderr via a pipe.
func (dl *DirLoader) setupConsumerOf(consumer service.Service, desc *ServiceDescription) error {
	producerName := desc.ConsumerOf

	// Load the producer service
	producer, err := dl.loadServiceLocked(producerName)
	if err != nil {
		return &ServiceLoadError{
			ServiceName: consumer.Name(),
			Message:     fmt.Sprintf("consumer-of: failed to load producer '%s': %v", producerName, err),
		}
	}

	// Validate: producer must be process, bgprocess, or scripted
	switch producer.Type() {
	case service.TypeProcess, service.TypeBGProcess, service.TypeScripted:
		// OK
	default:
		return &ServiceLoadError{
			ServiceName: consumer.Name(),
			Message:     fmt.Sprintf("consumer-of: producer '%s' must be process, bgprocess, or scripted", producerName),
		}
	}

	// Validate: producer must have log-type = pipe
	if producer.GetLogType() != service.LogToPipe {
		return &ServiceLoadError{
			ServiceName: consumer.Name(),
			Message:     fmt.Sprintf("consumer-of: producer '%s' must have log-type = pipe", producerName),
		}
	}

	// Validate: producer must not already have a consumer
	if existing := producer.Record().LogConsumer(); existing != nil {
		return &ServiceLoadError{
			ServiceName: consumer.Name(),
			Message:     fmt.Sprintf("consumer-of: producer '%s' already has consumer '%s'", producerName, existing.Name()),
		}
	}

	// Validate: consumer must be process, bgprocess, or scripted
	switch consumer.Type() {
	case service.TypeProcess, service.TypeBGProcess, service.TypeScripted:
		// OK
	default:
		return &ServiceLoadError{
			ServiceName: consumer.Name(),
			Message:     "consumer-of: consumer must be process, bgprocess, or scripted",
		}
	}

	// Establish bidirectional links
	producer.Record().SetLogConsumer(consumer)
	consumer.Record().SetConsumerFor(producer)

	return nil
}

// setupSharedLogger establishes the shared-logger relationship.
// The producer's output is multiplexed through a SharedLogMux into the logger's stdin.
func (dl *DirLoader) setupSharedLogger(producer service.Service, desc *ServiceDescription) error {
	loggerName := desc.SharedLogger

	// Load the logger service (ensures it exists)
	logger, err := dl.loadServiceLocked(loggerName)
	if err != nil {
		return &ServiceLoadError{
			ServiceName: producer.Name(),
			Message:     fmt.Sprintf("shared-logger: failed to load logger '%s': %v", loggerName, err),
		}
	}

	// Logger must be a process-type service
	switch logger.Type() {
	case service.TypeProcess, service.TypeBGProcess:
		// OK
	default:
		return &ServiceLoadError{
			ServiceName: producer.Name(),
			Message:     fmt.Sprintf("shared-logger: logger '%s' must be process or bgprocess", loggerName),
		}
	}

	// Producer must be process, bgprocess, or scripted
	switch producer.Type() {
	case service.TypeProcess, service.TypeBGProcess, service.TypeScripted:
		// OK
	default:
		return &ServiceLoadError{
			ServiceName: producer.Name(),
			Message:     "shared-logger: producer must be process, bgprocess, or scripted",
		}
	}

	// Get or create the mux for this logger. Lossy/queue tuning is
	// read from the *logger* service — the sink owns the drop policy.
	muxOpts := service.SharedLogMuxOptions{
		Lossy:     logger.Record().SharedLoggerLossy(),
		QueueSize: logger.Record().SharedLoggerQueueSize(),
	}
	// The logger looks its mux up under its own name, which an alias in
	// the description (logger.service, a provides name) is not.
	loggerName = logger.Name()
	if _, err := dl.set.GetOrCreateSharedLogMux(loggerName, muxOpts); err != nil {
		return &ServiceLoadError{
			ServiceName: producer.Name(),
			Message:     fmt.Sprintf("shared-logger: failed to create mux for '%s': %v", loggerName, err),
		}
	}

	// Store the logger name on the producer
	producer.Record().SetSharedLoggerName(loggerName)

	return nil
}

// applyLoadOptions processes load-options flags (export-passwd-vars,
// export-service-name). The variables replace the ones an earlier call
// set, which is what keeps a reload from leaving stale ones behind.
func (dl *DirLoader) applyLoadOptions(svc service.Service, desc *ServiceDescription) {
	rec := svc.Record()
	vars := make(map[string]string)

	if desc.ExportServiceName {
		vars["DINIT_SERVICENAME"] = svc.Name()
		// DINIT_SERVICE is the canonical variable documented in
		// dinit-service.5 (dinit/src/load-service.cc:566). Set it
		// alongside DINIT_SERVICENAME so a service script ported from
		// dinit with `case "$DINIT_SERVICE" in …` finds the value it
		// expects. Both names carry the same string.
		vars["DINIT_SERVICE"] = svc.Name()
		if rec.ServiceDir() != "" {
			vars["DINIT_SERVICEDSCDIR"] = rec.ServiceDir()
		}
	}

	rec.SetLoadEnvLookup(nil, nil)
	if desc.ExportPasswdVars {
		var found map[string]string
		lookup := passwdVarsLookup(desc.RunAs)
		err := dl.lookUp(func(ctx context.Context) (err error) {
			found, err = lookup(ctx)
			return err
		})
		// A user that is not there yet can be at the start
		// (slinit-sysusers), as for run-as.
		if err != nil || rec.IDsPending() {
			rec.SetLoadEnvLookup(passwdVars, lookup)
		}
		if err != nil && !nss.NotFound(err) {
			if desc.runAsUnchanged && svc.State() != service.StateStopped {
				found = rec.LoadEnv(passwdVars...) // running: it keeps those it has
			}
		}
		maps.Copy(vars, found)
	}

	rec.SetLoadEnv(vars)
}

// passwdVars are the variables of load-options = export-passwd-vars.
var passwdVars = []string{"USER", "LOGNAME", "HOME", "UID", "GID", "SHELL"}

// passwdVarsLookup returns the function that looks them up for the user of
// runAs, slinit's own without one.
func passwdVarsLookup(runAs string) func(ctx context.Context) (map[string]string, error) {
	name, _, _ := strings.Cut(runAs, ":")
	name = strings.TrimSpace(name)
	lookup := nss.User
	if name == "" {
		name = strconv.Itoa(os.Getuid())
	}
	if _, numeric, _ := util.ParseID(name); numeric {
		lookup = nss.UserID
	}
	return func(ctx context.Context) (map[string]string, error) {
		u, err := lookup(ctx, name)
		if err != nil {
			return nil, err
		}
		vars := map[string]string{"USER": u.Username, "LOGNAME": u.Username, "HOME": u.HomeDir, "UID": u.Uid, "GID": u.Gid}
		// Shell: os/user doesn't expose shell, read from /etc/passwd
		if shell := lookupShell(u.Uid); shell != "" {
			vars["SHELL"] = shell
		}
		return vars, nil
	}
}

// loadLookupTimeout bounds the look-ups of users and groups while a service
// is loaded. A test changes it.
var loadLookupTimeout = 2 * time.Second

// lookUp runs f, which looks users or groups up, under a limit. A load holds
// the scheduling lock, and with users on a server that is gone a look-up takes
// libc minutes: it is given up early, as a start makes it again without the
// lock. Having given up once, the loads of the next half minute wait for no
// longer than a local database takes.
func (dl *DirLoader) lookUp(f func(ctx context.Context) error) error {
	limit := loadLookupTimeout
	if !dl.lookupGaveUp.IsZero() && time.Since(dl.lookupGaveUp) < 30*time.Second {
		limit = min(limit, 50*time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	err := f(ctx)
	if errors.Is(err, context.DeadlineExceeded) && limit == loadLookupTimeout {
		dl.lookupGaveUp = time.Now()
	}
	return err
}

// applyRunAs resolves desc.RunAs and calls the type-specific
// SetRunAs setter. A value that does not resolve yet is not dropped —
// that used to leave the service running as slinit itself, root under
// PID 1. It is kept on the record and resolved again when the service
// starts (a user slinit-sysusers creates during boot exists by then),
// and the start is refused if it still does not resolve.
//
// A running service whose run-as is as it was keeps its ids when there is no
// telling, for as long as the run lasts (SetRunAsSpec). That the user is gone
// is an answer: its number can be another's soon.
func (dl *DirLoader) applyRunAs(svc service.Service, desc *ServiceDescription) {
	// No run-as: back to slinit's own credentials. Returning early here
	// left the previous user in place when a reload removed run-as.
	var uid, gid uint32
	var found *user.User
	var err error
	if desc.RunAs != "" {
		err = dl.lookUp(func(ctx context.Context) (err error) {
			uid, gid, found, err = process.ResolveRunAsUser(ctx, desc.RunAs)
			return err
		})
	}
	rec := svc.Record()
	desc.runAsUnchanged = rec.RunAsText() == desc.RunAs
	keep := desc.runAsUnchanged && svc.State() != service.StateStopped &&
		rec.RunAsInForce() && !nss.NotFound(err)
	rec.SetRunAsText(desc.RunAs)
	if err != nil {
		why := "does not resolve yet"
		if errors.Is(err, context.DeadlineExceeded) {
			why = "got no answer in time"
		}
		fmt.Fprintf(os.Stderr, "slinit: service %q: run-as=%q %s; "+
			"it is looked up again at start, which fails if it still does not resolve\n",
			svc.Name(), desc.RunAs, why)
		rec.SetRunAsSpec(desc.RunAs, keep)
		return
	}
	rec.SetRunAsSpec("", false)
	if s, ok := svc.(interface{ SetRunAs(uid, gid uint32) }); ok {
		s.SetRunAs(uid, gid)
		rec.SetRunAsUser(found)
	}
}

// resolveSupplementaryGroups looks desc's supplementary-groups up. One that
// does not exist is logged and skipped rather than failing the whole service.
// When the group database could not be read there is no telling, and that is
// an error: the service ran without the groups until it was loaded again. One
// that does not answer in time leaves them to the start, which fails without
// an answer.
func (dl *DirLoader) resolveSupplementaryGroups(name string, desc *ServiceDescription) error {
	var unknown []string
	err := dl.lookUp(func(ctx context.Context) (err error) {
		desc.supplementaryGIDs, unknown, err = process.ResolveGroups(ctx, desc.SupplementaryGroups)
		return err
	})
	desc.groupsPending = errors.Is(err, context.DeadlineExceeded)
	if err != nil && !desc.groupsPending {
		return &ServiceLoadError{ServiceName: name, Message: err.Error()}
	}
	for _, g := range unknown {
		fmt.Fprintf(os.Stderr, "slinit: service %q: supplementary-groups: group %q unresolved, skipped\n", name, g)
	}
	return nil
}

// applySupplementaryGroups installs the GID list validateDesc resolved on
// the type-specific setter. Only meaningful when run-as is also set; without a
// UID drop the kernel keeps whatever groups the parent had (root's,
// typically empty).
func (dl *DirLoader) applySupplementaryGroups(svc service.Service, desc *ServiceDescription) {
	s, ok := svc.(interface{ SetSupplementaryGroups(gids []uint32) })
	if !ok {
		return
	}
	rec := svc.Record()
	// Running, with the groups as they were: it keeps those it has.
	keep := slices.Equal(rec.GroupsText(), desc.SupplementaryGroups) &&
		svc.State() != service.StateStopped && rec.GroupsInForce()
	rec.SetGroupsText(desc.SupplementaryGroups)
	if desc.groupsPending {
		fmt.Fprintf(os.Stderr, "slinit: service %q: supplementary-groups got no answer in time; "+
			"they are looked up again at start, which fails without\n", svc.Name())
		rec.SetGroupSpecs(desc.SupplementaryGroups, keep)
		return
	}
	// Applied even when empty: a reload that drops a group must drop it
	// from the service too (finit had the same bug, bf42811a: a group
	// removed from the configuration lingered until reboot).
	rec.SetGroupSpecs(nil, false)
	s.SetSupplementaryGroups(desc.supplementaryGIDs)
}

// passwdShellCache caches UID→shell mappings from /etc/passwd, filled by
// the first lookupShell that could read it.
var (
	passwdShellMu    sync.Mutex
	passwdShellCache map[string]string // uid string → shell path
	passwdShellPath  = "/etc/passwd"
)

// lookupShell finds the shell for a given UID string, "" for none. A read
// that fails (no descriptor left) is made again by the next call: kept, it
// left every service loaded later without its SHELL until a reboot.
func lookupShell(uid string) string {
	passwdShellMu.Lock()
	defer passwdShellMu.Unlock()
	if passwdShellCache == nil {
		data, err := os.ReadFile(passwdShellPath)
		if err != nil {
			return ""
		}
		passwdShellCache = make(map[string]string)
		for _, line := range strings.Split(string(data), "\n") {
			if strings.IndexAny(line, "#+-") == 0 {
				continue // a comment, or an entry of the old NIS compat syntax
			}
			fields := strings.Split(line, ":")
			if len(fields) < 7 {
				continue
			}
			if _, ok := passwdShellCache[fields[2]]; !ok {
				passwdShellCache[fields[2]] = fields[6]
			}
		}
	}
	return passwdShellCache[uid]
}

// ServiceLoadError represents a service loading failure.
type ServiceLoadError struct {
	ServiceName string
	Message     string
	Err         error // wrapped for errors.Is, e.g. ErrServiceNotFound
}

func (e *ServiceLoadError) Error() string {
	return fmt.Sprintf("service '%s': %s", e.ServiceName, e.Message)
}

func (e *ServiceLoadError) Unwrap() error { return e.Err }

// parseIOPrio parses an ioprio string "class:level" or just "class".
// Returns (class, level). class is -1 on error.
// Classes: "realtime"/"rt"=1, "best-effort"/"be"=2, "idle"=3.
func parseIOPrio(s string) (int, int) {
	parts := strings.SplitN(s, ":", 2)
	className := strings.TrimSpace(parts[0])

	var class int
	switch strings.ToLower(className) {
	case "realtime", "rt":
		class = 1
	case "best-effort", "be":
		class = 2
	case "idle":
		class = 3
	default:
		// Try numeric
		n, err := strconv.Atoi(className)
		if err != nil || n < 0 || n > 3 {
			return -1, 0
		}
		class = n
	}

	level := 0
	if len(parts) == 2 {
		n, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err == nil && n >= 0 && n <= 7 {
			level = n
		}
	}

	return class, level
}

// rlimit resource constants from syscall.
const (
	rlimitNofile = syscall.RLIMIT_NOFILE // 7
	rlimitCore   = syscall.RLIMIT_CORE   // 4
	rlimitData   = syscall.RLIMIT_DATA   // 2
	rlimitAs     = syscall.RLIMIT_AS     // 9

	rlimitMemlock = unix.RLIMIT_MEMLOCK // 8; syscall has no name for it
)

// applyRlimits adds parsed resource limits to the service record.
//
// It starts from an empty list: AddRlimit appends, so on a reload the old
// limits used to stay (a dropped rlimit kept applying) and a kept one was
// added once more with every reload.
func applyRlimits(rec *service.ServiceRecord, desc *ServiceDescription) {
	rec.SetRlimits(nil)
	if desc.RlimitNofile != nil {
		rec.AddRlimit(process.Rlimit{Resource: rlimitNofile, Soft: desc.RlimitNofile[0], Hard: desc.RlimitNofile[1]})
	}
	if desc.RlimitCore != nil {
		rec.AddRlimit(process.Rlimit{Resource: rlimitCore, Soft: desc.RlimitCore[0], Hard: desc.RlimitCore[1]})
	}
	if desc.RlimitData != nil {
		rec.AddRlimit(process.Rlimit{Resource: rlimitData, Soft: desc.RlimitData[0], Hard: desc.RlimitData[1]})
	}
	if desc.RlimitAs != nil {
		rec.AddRlimit(process.Rlimit{Resource: rlimitAs, Soft: desc.RlimitAs[0], Hard: desc.RlimitAs[1]})
	}
	if desc.RlimitMemlock != nil {
		rec.AddRlimit(process.Rlimit{Resource: rlimitMemlock, Soft: desc.RlimitMemlock[0], Hard: desc.RlimitMemlock[1]})
	}
	// In resource order, so the list (and `slinitctl show`) is the same
	// on every load.
	res := make([]int, 0, len(desc.Rlimits))
	for r := range desc.Rlimits {
		res = append(res, r)
	}
	slices.Sort(res)
	for _, r := range res {
		lim := desc.Rlimits[r]
		rec.AddRlimit(process.Rlimit{Resource: r, Soft: lim[0], Hard: lim[1]})
	}
}

// calcServiceDepth computes a service's depth as max(dep.depth + 1) over
// the deps it waits for, as service.calcDepth does.
func calcServiceDepth(svc service.Service) int {
	depth := 0
	for _, dep := range svc.Record().Dependencies() {
		if !dep.Waits() {
			continue
		}
		d := dep.To.Record().DepDepth() + 1
		if d > depth {
			depth = d
		}
	}
	return depth
}

// setReadyCheck sets how the service is known to be ready: its
// ready-check-command or, for a bus-name without one, the name having an
// owner. slinitctl waits for that, in one process that listens to the bus.
// Where it is not installed the name is looked up with dbus-send every
// 100 ms, as before 4.24.0, and with neither nothing is waited for. Nor is
// anything where there is no D-Bus at all (busMayCome).
func (dl *DirLoader) setReadyCheck(s *service.ProcessService, desc *ServiceDescription) {
	ctl := dl.set.CtlPath()
	switch {
	case desc.BusName == "" || len(desc.ReadyCheckCommand) > 0:
		s.SetReadyCheckCommand(desc.ReadyCheckCommand, desc.ReadyCheckInterval)
	case ctl != "":
		cmd, what := busWaitCommand(ctl, desc.BusName, desc.BusNameScope)
		scope := desc.BusNameScope
		s.SetReadyWaitCommand(cmd, what, func(env []string) bool { return busMayCome(dl.set, scope, env) })
		if dbusSendAvailable() {
			// A slinitctl older than 4.24.0 does not know the command.
			s.SetReadyWaitFallback(dbusReadyCheckCommand(desc.BusName, desc.BusNameScope))
		}
	case dbusSendAvailable():
		interval := desc.ReadyCheckInterval
		if interval == 0 {
			interval = 100 * time.Millisecond
		}
		s.SetReadyCheckCommand(dbusReadyCheckCommand(desc.BusName, desc.BusNameScope), interval)
	default:
		s.SetReadyCheckCommand(nil, desc.ReadyCheckInterval)
	}
}

// busWaitCommand is the command that waits for a bus-name, and what it
// waits for in words.
func busWaitCommand(ctl, name, scope string) (cmd []string, what string) {
	flag, bus := "--system", "system"
	if scope == "session" {
		flag, bus = "--user", "session"
	}
	return []string{ctl, flag, "wait-bus-name", name}, "the D-Bus name " + name + " on the " + bus + " bus"
}

// dbusSendPath is the resolved path to the dbus-send binary or the
// empty string when not on PATH. Populated lazily by dbusSendAvailable
// so a config change (installing dbus at runtime) is picked up on the
// next slinitctl reload without a restart.
var dbusSendPath = ""

// dbusSendAvailable probes PATH for `dbus-send` — the standard D-Bus
// reference-client CLI shipped with every dbus installation (Void's
// `dbus`, Debian/Ubuntu's `dbus`, Fedora's `dbus-tools`). Empty
// dbusSendPath sentinel is refreshed on each call so a fresh install
// takes effect without a slinit restart. Caching the successful hit
// keeps the hot path (dozens of services loading at boot) cheap.
func dbusSendAvailable() bool {
	if dbusSendPath != "" {
		if _, err := os.Stat(dbusSendPath); err == nil {
			return true
		}
		dbusSendPath = ""
	}
	for _, dir := range []string{"/usr/bin", "/bin", "/usr/local/bin"} {
		full := dir + "/dbus-send"
		if _, err := os.Stat(full); err == nil {
			dbusSendPath = full
			return true
		}
	}
	return false
}

// dbusReadyCheckCommand builds the shell one-liner that gates
// STARTED on the well-known name being owned. The `dbus-send` reply
// prints `boolean true` when NameHasOwner returns true, `boolean
// false` otherwise; grep -q flips the exit code so slinit's
// ready-check-command polling sees ok/not-ok naturally.
//
// scope defaults to system — the daemon that GNOME / KDE / dbus-
// broker exposes on /run/dbus/system_bus_socket. `session` picks
// $DBUS_SESSION_BUS_ADDRESS (per-user helper daemons).
func dbusReadyCheckCommand(name, scope string) []string {
	scopeFlag := "--system"
	if scope == "session" {
		scopeFlag = "--session"
	}
	// Redirect stderr so a transient "connection refused" during
	// daemon startup doesn't spam the service log; the exit code
	// carries the whole signal.
	cmd := fmt.Sprintf(
		"%s %s --dest=org.freedesktop.DBus --print-reply /org/freedesktop/DBus org.freedesktop.DBus.NameHasOwner string:%s 2>/dev/null | grep -q 'boolean true'",
		dbusSendPath, scopeFlag, name)
	return []string{"/bin/sh", "-c", cmd}
}

// importCredentials adds the import-credential matches to a service's
// explicit credentials, as systemd's ImportCredential= does. Each glob
// is matched in slinit's own $CREDENTIALS_DIRECTORY, then in every
// plain credential store (process.CredentialStoreDirs); a match becomes
// a credential named by its file name. A name already taken is skipped,
// so the first store that has it wins and an import never replaces a
// load-credential or set-credential of the same name. It used to append
// every match: an import named like an explicit credential was written
// over it (as root), or failed the start (non-root, the 0400 file). The
// .encrypted stores are not searched, since slinit cannot decrypt.
// Best-effort, as in systemd: a glob matching nothing, or a bad one,
// adds nothing. A pattern GLOB:NEW names its matches NEW with the
// part of the name the glob matched up to a trailing * replaced, as
// systemd's rename does (exec-credential.c, load_credential_glob); a
// renamed name that is not a credential name is skipped.
//
// A store that is there and cannot be read is given to unread, once: the
// service may start without a credential it needs. Not to a user's slinit
// that has no permission: the system's stores are root's alone.
func importCredentials(explicit []process.CredentialSource, globs []string, unread func(store string, err error)) []process.CredentialSource {
	if len(globs) == 0 {
		return explicit
	}
	creds := append([]process.CredentialSource(nil), explicit...)
	taken := make(map[string]bool, len(creds))
	for _, c := range creds {
		taken[c.Name] = true
	}
	dirs := process.InheritedCredentialDirs()
	told := map[string]bool{}
	for _, pat := range globs {
		pat, rename, renamed := strings.Cut(pat, ":")
		for _, dir := range dirs {
			matches, err := credentialMatches(dir, pat)
			if errors.Is(err, filepath.ErrBadPattern) {
				break // the pattern is bad in every directory
			}
			if err != nil {
				if !told[dir] && (os.Geteuid() == 0 || !errors.Is(err, fs.ErrPermission)) {
					unread(dir, err)
				}
				told[dir] = true
				continue
			}
			for _, m := range matches {
				name := filepath.Base(m)
				if renamed {
					// What the glob matched past its fixed part, which
					// is all of it but a trailing *.
					fixed := len(strings.TrimSuffix(pat, "*"))
					if len(name) < fixed {
						continue
					}
					name = rename + name[fixed:]
					if !exCredNameValid(name) {
						continue
					}
				}
				if taken[name] {
					continue
				}
				taken[name] = true
				creds = append(creds, process.CredentialSource{Name: name, Path: m})
			}
		}
	}
	return creds
}

// readCredDir is os.ReadDir. A test replaces it.
var readCredDir = os.ReadDir

// credentialMatches lists the files of dir that pat names. A pattern as
// systemd's ImportCredential= takes it, a name or one with a single * at
// its end, is matched character by character: a backslash is part of the
// name there (GLOB_NOESCAPE), and a path.Match escape here, so
// a\b.* imported nothing. Any other pattern is a glob as before. A dir
// that is not there has no files; one that cannot be read is an error.
func credentialMatches(dir, pat string) ([]string, error) {
	absent := func(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) }
	if !exCredGlobValid(pat) {
		matches := posixglob.Glob(filepath.Join(dir, pat))
		if len(matches) == 0 { // Glob does not say
			if _, derr := readCredDir(dir); derr != nil && !absent(derr) {
				return nil, derr
			}
		}
		return matches, nil
	}
	prefix, wild := strings.CutSuffix(pat, "*")
	if !wild {
		p := filepath.Join(dir, pat)
		if _, err := os.Lstat(p); absent(err) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
		return []string{p}, nil
	}
	entries, err := readCredDir(dir)
	if err != nil && !absent(err) {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, nil
}

// cgroupFilterProblem says why the device or IP filter of desc cannot
// go on its cgroup, or "". A filter applies to the cgroup and every one
// below it: on the daemon's shared cgroup, the root or a slice it would
// confine other services too, so it needs the service's own, which a
// slice-derived path is (slice/<service>); an explicit cgroup = must
// not be the root or a slice. Two services naming the same explicit
// cgroup would replace each other's filter: the cgroup must be the
// service's alone (documented).
func cgroupFilterProblem(desc *ServiceDescription) string {
	if !hasCgroupFilter(desc) {
		return ""
	}
	dev := (desc.DevicePolicy != "" && desc.DevicePolicy != "auto") || len(desc.DeviceAllow) > 0
	what := "device-policy / device-allow"
	if !dev {
		what = "ip-address-allow / ip-address-deny"
	}
	if len(desc.RestrictNetworkInterfaces) > 0 || desc.BindNetworkInterface != "" {
		if desc.NetworkNamespacePath != "" {
			return "restrict-network-interfaces and bind-network-interface do not go with network-namespace-path: " +
				"the interfaces are looked up in slinit's own network namespace, and have other numbers there"
		}
		if !dev && len(desc.IPAddressAllow)+len(desc.IPAddressDeny) == 0 {
			what = "restrict-network-interfaces / bind-network-interface"
		}
	}
	if desc.CgroupPath == "" && desc.Slice == "" {
		return what + " need a cgroup of the service's own (slice or cgroup): the filter is attached to it"
	}
	if desc.CgroupPath != "" {
		p := filepath.Clean(desc.CgroupPath)
		if p == "/sys/fs/cgroup" || strings.HasSuffix(filepath.Base(p), ".slice") {
			return fmt.Sprintf("%s on cgroup = %s would confine every service below it; give the service a cgroup of "+
				"its own (slice = %s puts it in %s/<service>)", what, desc.CgroupPath, filepath.Base(p), p)
		}
	}
	return ""
}

// hasCgroupFilter reports whether desc attaches a device, IP or bind filter
// (device-policy = auto with nothing allowed attaches none).
func hasCgroupFilter(desc *ServiceDescription) bool {
	return (desc.DevicePolicy != "" && desc.DevicePolicy != "auto") || len(desc.DeviceAllow) > 0 ||
		len(desc.IPAddressAllow) > 0 || len(desc.IPAddressDeny) > 0 ||
		len(desc.SocketBindAllow) > 0 || len(desc.SocketBindDeny) > 0 ||
		len(desc.RestrictNetworkInterfaces) > 0 || desc.BindNetworkInterface != ""
}

// cgroupFilterShared refuses a filter on an explicit cgroup that holds
// other services: the daemon's shared default cgroup, or one a loaded
// service's cgroup is (or is under), as a slice named freely (slice =
// apps) is. A service loaded later under it is not seen here; the man
// page says the cgroup must be the service's alone.
func (dl *DirLoader) cgroupFilterShared(name string, desc *ServiceDescription) string {
	if desc.CgroupPath == "" || !hasCgroupFilter(desc) {
		return ""
	}
	p := filepath.Clean(desc.CgroupPath)
	if d := filepath.Clean(dl.set.DefaultCgroupPath()); d != "." && (d == p || strings.HasPrefix(d, p+"/")) {
		return fmt.Sprintf("a device or IP filter on cgroup = %s, which is or holds the daemon's shared default cgroup, would confine "+
			"every service without a cgroup of its own", desc.CgroupPath)
	}
	if s, ep := dl.set.CgroupClaimedBy(p, name); s != nil {
		return fmt.Sprintf("a device or IP filter on cgroup = %s would confine service '%s', whose cgroup is %s; "+
			"give this service a cgroup of its own", desc.CgroupPath, s.Name(), ep)
	}
	return ""
}

// warnSharedCgroupSettings reports the cgroup values of a service with
// no cgroup of its own (neither slice nor cgroup). Its values go to the
// daemon's shared default cgroup (--cgroup-path), where a memory.max
// meant for this service caps every service without a cgroup of its own
// together, or, with none, nowhere. That stays as it was, as a cgroup of
// its own would change more than the limit (what a control-group kill,
// freeze or delegation reaches); this says so. A systemd unit with
// resource settings is given slice = system.slice when it is read.
func (dl *DirLoader) warnSharedCgroupSettings(name string, desc *ServiceDescription) {
	if OnIgnoredSetting == nil || desc.CgroupPath != "" {
		return
	}
	var where string
	if shared := dl.set.DefaultCgroupPath(); shared != "" {
		where = "it is written to the daemon's shared default cgroup " + shared + ", where it limits every " +
			"service without a cgroup of its own together"
	} else {
		where = "without --cgroup-path there is no cgroup to write it to (with one, it goes on that shared " +
			"cgroup and limits every service without a cgroup of its own together)"
	}
	if _, ok := dl.set.SliceRoot(); !ok {
		// A user instance with no delegated cgroup: no slice can be made,
		// whether the file names one or the systemd mapping added it, so
		// no slice is the fix. Said once for the service, not per value.
		if len(desc.CgroupSettings) == 0 && len(desc.StartupCgroups) == 0 {
			return
		}
		setting, value := "slice", desc.Slice
		if value == "" {
			if len(desc.CgroupSettings) > 0 {
				setting, value = desc.CgroupSettings[0].File, desc.CgroupSettings[0].Value
			} else {
				setting, value = "startup "+desc.StartupCgroups[0].File, desc.StartupCgroups[0].Value
			}
		}
		if !dl.scope.IsUser() {
			OnIgnoredSetting(name, setting, value, "with its other cgroup values, as this service's own: no slice "+
				"can be made in the cgroup of this container (slinit's log says why at its start), so the service "+
				"has no cgroup of its own; "+where+" (startup values go nowhere)")
			return
		}
		OnIgnoredSetting(name, setting, value, "with its other cgroup values, as this service's own: this user "+
			"instance has no delegated cgroup to make slices in, so the service has no cgroup of its own; "+
			where+" (startup values go nowhere). Start the instance in a cgroup delegated to it (delegate = yes "+
			"on the service that runs it) to give it one")
		return
	}
	if desc.Slice != "" {
		return
	}
	fix := "system.slice"
	if dl.scope.IsUser() {
		fix = "app.slice"
	}
	for _, s := range desc.CgroupSettings {
		OnIgnoredSetting(name, s.File, s.Value, "as this service's own limit: the service has no cgroup of its own "+
			"(slice or cgroup); "+where+". Set slice = "+fix+" to give it one")
	}
	for _, s := range desc.StartupCgroups {
		OnIgnoredSetting(name, "startup "+s.File, s.Value, "startup values go only on a cgroup of the service's own "+
			"(slice or cgroup), which this service has none of. Set slice = "+fix+" to give it one")
	}
}

// IsMaskFile reports a service description masked: a symlink to
// /dev/null, which is what slinitctl mask makes (an empty regular file
// is not a mask, unlike for a systemd unit: it would hide a mistake).
func IsMaskFile(path string) bool {
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false
	}
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err == nil && os.SameFile(fi, null)
}

// MaskedOnDisk is maskedOnDisk, for the control server's start check.
func (dl *DirLoader) MaskedOnDisk(name string) bool { return dl.maskedOnDisk(name) }

// maskedOnDisk reports name masked in the search path: a mask found
// before any real description of the name or of its template.
func (dl *DirLoader) maskedOnDisk(name string) bool {
	for _, elem := range strings.Split(name, "/") {
		if elem == ".." {
			return false // findAndParse refuses it; the load says so
		}
	}
	// Another name of a service is masked as the service is.
	if target, ok := dl.serviceSuffixTarget(name); ok {
		name = target
	}
	names := []string{name}
	if i := strings.IndexByte(name, '@'); i >= 0 {
		names = append(names, name[:i])
	}
	for _, dir := range dl.dirs {
		for _, n := range names {
			p := filepath.Join(dir, n)
			fi, err := os.Lstat(p)
			link := err == nil && fi.Mode()&os.ModeSymlink != 0
			// The mask under the other name, as in findAndParse.
			if link && IsMaskFile(p) || dl.suffixMask(dir, n) != "" {
				return true
			}
			// What findAndParse would open (a dangling link it skips).
			if link {
				_, err = os.Stat(p)
			}
			if err == nil {
				return false
			}
		}
	}
	// No native description: an init.d script comes next, as in
	// findAndParse, and cannot be masked; then a systemd unit may be.
	for _, dir := range dl.initDirs {
		if IsInitDScript(filepath.Join(dir, name)) {
			return false
		}
	}
	_, masked := systemdUnitState(name, dl.systemdDirs)
	return masked
}

// readsUnit reports whether name is a service this loader reads from its
// systemd unit file, by the order of findAndParse: no slinit description,
// init.d script or mask comes before it, and none is loaded by that name.
// Where the unit is an alias, it is the service that one stands for that
// is asked about.
func (dl *DirLoader) readsUnit(name string) bool {
	for range maxAliasHops {
		if s := dl.set.FindService(name, false); s != nil {
			return dl.systemdLoaded[s.Name()]
		}
		if dl.hasOwnDescription(name) {
			return false
		}
		found, masked := systemdUnitState(name, dl.systemdDirs)
		if !found || masked {
			return false
		}
		target := unitAliasTarget(name, dl.systemdDirs)
		if target == "" {
			return true
		}
		name = target
	}
	return false
}

// hasOwnDescription reports whether a slinit description, a mask among them,
// or an init.d script has the name.
func (dl *DirLoader) hasOwnDescription(name string) bool {
	names := []string{name}
	if i := strings.IndexByte(name, '@'); i >= 0 {
		names = append(names, name[:i])
	}
	for _, dir := range dl.dirs {
		for _, n := range names {
			if _, err := os.Stat(filepath.Join(dir, n)); err == nil || dl.suffixMask(dir, n) != "" {
				return true
			}
		}
	}
	for _, dir := range dl.initDirs {
		if IsInitDScript(filepath.Join(dir, name)) {
			return true
		}
	}
	return false
}

// unitAliasTarget is the service the first unit file of name is an alias
// of, or "".
func unitAliasTarget(name string, dirs []string) string {
	for _, unit := range SystemdUnitFileNames(name) {
		for _, dir := range dirs {
			path := filepath.Join(dir, unit)
			if target := danglingInstanceAlias(path, name, dirs); target != "" {
				return target
			}
			if IsSystemdUnit(path) {
				return systemdAliasTarget(path, name, dirs)
			}
		}
	}
	return ""
}
