// systemd .service unit support.
//
// This holds the single systemd->slinit mapping in the tree. Two
// consumers share it: slinit-systemd-convert, which writes a slinit
// file for the operator to review and edit, and the loader, which
// reads a unit directly at service-resolution time (see
// SystemdUnitToServiceDescription and DirLoader.SetSystemdDirs).
//
// The direct path deliberately goes through EmitSlinitFile and then
// the real Parse rather than building a ServiceDescription of its
// own. A second mapping would drift from the converter's the first
// time either changed, and the two would disagree about what a unit
// means — the worst possible outcome for a compatibility layer. It
// also means the live path inherits every default Parse applies.
//
// Only .service is handled here, and .mount, .automount and .swap in
// systemd_mount.go. Timer, path and target units are
// systemd abstractions that land on different slinit facilities
// (cron=, path activation directives, the boot graph), and mechanical
// translation would produce something that looks right and behaves
// wrong. A service's own socket and timer units are the exception: they
// are read with the service and become its socket-listen
// (systemd_socket.go) and start-on-calendar (systemd_timer.go).
package config

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode"

	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/seccomp"
	"github.com/sunlightlinux/slinit/pkg/service"
	"golang.org/x/sys/unix"
)

// --- Data structures ---

// SystemdWarning is one conversion note. Level is NOTE for a mapping
// the operator should be aware of, WARN for a directive with no slinit
// equivalent that was dropped.
type SystemdWarning struct {
	Level string // NOTE / WARN
	Msg   string
}

type SystemdConfig struct {
	svcName string
	// pullsTargets are the targets Wants=, Requires= and BindsTo= name
	// (noteTargetsStart).
	pullsTargets []string

	unitPath string

	// scope is the manager the unit is translated for; nil is the
	// system instance (ManagerScope).
	scope *ManagerScope

	// live: the unit is being loaded, not written to a file, so the
	// specifiers that depend on this host and boot have a value.
	live bool

	// isUnit, when set, says whether the loader reads a service from its
	// unit file, not from a slinit description or an init.d script.
	isUnit func(name string) bool

	// noLoops: read for openLoops, by the conversion of another unit.
	noLoops bool

	// probe: converted only to see whether it loads (mountUnitLoads). It
	// looks at no other mount unit in turn, of which two may name each other.
	probe bool

	// sources, when set, notes the unit files and drop-ins read.
	sources *sourceList

	startWhenIdle bool // Type=idle

	// specUnit is the unit %n, %i and the others of the unit's name are
	// about while another unit of the service (its .socket) is read; ""
	// is the service's own NAME.service.
	specUnit string

	// PermissionsStartOnly=yes: every command but ExecStart= runs with
	// full privileges, as with "+". Read before the keys are applied
	// (permissionsStartOnly), since it covers Exec*= lines above it.
	permStartOnly bool

	// remainAfterExit: RemainAfterExit=yes, the last one winning; a
	// timer unit's reading warns about it.
	remainAfterExit bool

	svcType      string // process | bgprocess | scripted
	unitType     string // Type= as systemd names it, once it is one systemd knows
	command      string
	argv0        string // ExecStart=@path argv0 …
	stopCommand  string
	preStart     string // slinit takes one; multiples get warned
	postStart    string
	runAs        string
	supGroups    []string // SupplementaryGroups=
	envFiles     []string
	stopSignal   string // from ExecStop=kill -s SIG $MAINPID, if terminating
	stopLine     string // that ExecStop= value, for the note
	stopNoted    bool   // a command after it has been noted
	workingDir   string
	chroot       string
	pidFile      string
	termSignal   string
	umask        string
	noNewPrivs   bool
	unmaskIntr   bool // options = unmask-intr: the tty is the controlling terminal
	restart      string
	restartDelay string
	stopTimeout  string
	closeStdin   bool

	// The ExecStart= command with "-": ignoring its failure needs the
	// type, which may come later in the unit (finishExecStart).
	commandIgnoreFailure bool
	commandArgv          []string // in slinit's $ syntax

	// The hook had "+" (or "!" on a start hook): it is written with
	// slinit's "+", which runs it as root rather than as run-as.
	preStartPriv, postStartPriv, stopPriv bool
	// Every ExecStartPre= / ExecStartPost= line, for foldStartHooks, and
	// every ExecStart=, for a oneshot's (finishOneshotExecStart).
	preStartAll, postStartAll, commandAll []foldCmd
	// hooksHandled: the start hooks of a oneshot or forking unit run
	// from its command or were dropped (foldHooksIntoCommand).
	hooksHandled bool
	// Every ExecStopPost= line, folded into the one finish-command
	// (exFinishStopPost).
	stopPostAll []foldCmd
	// Every ExecStop= line but a kill of $MAINPID (the term-signal),
	// folded into the one stop-command.
	stopAll []foldCmd

	// TimeoutStartSec= / TimeoutSec=; startTimeoutSet records that the
	// unit gave one, which a oneshot's default depends on.
	startTimeout    string
	startTimeoutSet bool

	// rlimit-*
	rlimitNofile string
	rlimitCore   string
	rlimitData   string
	rlimitAS     string

	rlimitMemlock string

	// CapabilityBoundingSet= and AmbientCapabilities=, folded across
	// their assignments; emitted once the whole unit is read.
	capBounding capFold
	capAmbient  capFold

	// RestrictNamespaces=, folded across its assignments.
	namespaces nsFold

	// RestrictAddressFamilies=, folded across its assignments.
	addrFamilies afFold

	// SystemCallFilter= lines since the last empty one, merged once the
	// whole unit is read.
	syscallLines []syscallLine
	ioUringNone  string // the IOUringFilter= that allows no operation, if one is left

	// errs are confinement directives slinit cannot apply: the unit
	// fails to convert rather than run less confined than it says.
	errs []string

	// properties is set for the lines of SystemdProperties, whose unit has
	// no name: a specifier for the name (nameSpecifiers) is literal text.
	properties bool

	description string            // [Unit] Description=
	mapped      []kvPair          // directives translated 1:1, emitted in order
	depends     []string          // depends-on: X
	bindsTo     []string          // those of them BindsTo= names
	waitsFor    []string          // waits-for: X
	wants       []string          // wants: X, see finishPulledInBefore
	after       []string          // after: X (ordering only)
	partOf      []string          // part-of: X
	restartRaw  string            // Restart= as written, for lcFinishOneshotRestart
	conflicts   []string          // conflicts: X
	onFailure   []string          // on-failure: X
	onSuccess   []string          // on-success: X
	upholds     []string          // upholds: X
	reloadTo    []string          // propagates-reload-to: X
	reloadFrom  []string          // reload-propagated-from: X
	stopTo      []string          // propagates-stop-to: X
	stopFrom    []string          // stop-propagated-from: X
	socketUnits []string          // Sockets=: the socket units to read (systemd_socket.go)
	unitDirs    []string          // where the units it names are looked up (noteSocketOwners)
	socketOwner map[string]string // noteSocketOwners
	socketPulls []string          // .socket units Requires=, BindsTo= or Wants= name: read when they are for this service
	installAlso []string          // [Install] Also=: the units enabled with this one
	socketsRead []string          // the socket units applySystemdSockets read
	socketRefs  []string          // .socket units After=, Before= or Wants= name (dropSocketOnlyRefs)
	serviceRefs []string          // "After=x" for each x.service those three name themselves
	before      []string          // before: X (ordering only)
	aliases     []string          // [Install] Alias= .service names, bare
	installed   bool              // [Install] WantedBy=/RequiredBy=: started at boot in systemd
	installedBy map[string]bool   // which of its three lists is not empty
	conditions  []condDir
	comments    []string

	// packagedMounts are the mount units of packages that Requires=,
	// BindsTo= and Wants= name: not started, only waited for (mountRefs).
	packagedMounts []string

	// acceptTmpl: this is foo@.service read as service foo for
	// foo.socket's Accept=yes (ConvertSystemdAcceptUnitIn).
	acceptTmpl bool
	// acceptFDs is the socket-accept-fds its stdio asks for, written
	// with socket-accept once the socket unit is read.
	acceptFDs string

	// instanceOf is the service name a template is read for, foo@bar of
	// foo@.service; "" for a unit read under its own name.
	instanceOf string

	// res holds the systemd state of the resource-control directives that
	// share slinit settings (systemd_map_resources.go).
	res *sdResState
	// delegateSlice is the slice a delegating unit with no cgroup of
	// its own gets when it is loaded directly, "" otherwise; it is not
	// written to a converted file (delegateSlice, the function).
	delegateSlice string
	// filterSlice is the slice finishDeviceFilter added for a device,
	// IP or bind filter, "" when it added none. It is not marked as the
	// slice for resource settings is (res.sliceImplied, a delegation
	// that may be skipped), and never was.
	filterSlice string

	// state is the per-unit state of the other mapping files, read by
	// their finishers (sdState, registerFinisher).
	state map[string]any

	// mount is the unit's own section when it is a .mount, .automount or
	// .swap unit, and mountOrder what it is ordered after by default
	// (systemd_mount.go); nil for a service.
	mount      *sdMount
	mountOrder *mountOrder
}

// kvPair is one emitted "key = value" line, kept ordered so the output
// is stable across runs.
type kvPair struct{ key, value string }

// systemdDirNames maps systemd's per-service directory directives to
// slinit's, which take the same space-separated list of names.
var systemdDirNames = map[string]string{
	"RuntimeDirectory":       "runtime-directory",
	"StateDirectory":         "state-directory",
	"CacheDirectory":         "cache-directory",
	"LogsDirectory":          "logs-directory",
	"ConfigurationDirectory": "configuration-directory",
}

// systemdHardeningNames maps the systemd spelling to slinit's for the
// plain yes/no hardening switches.
var systemdHardeningNames = map[string]string{
	"PrivateTmp":             "private-tmp",
	"ProtectKernelTunables":  "protect-kernel-tunables",
	"ProtectKernelModules":   "protect-kernel-modules",
	"ProtectControlGroups":   "protect-control-groups",
	"ProtectClock":           "protect-clock",
	"RestrictRealtime":       "restrict-realtime",
	"LockPersonality":        "lock-personality",
	"MemoryDenyWriteExecute": "memory-deny-write-execute",
	"RestrictSUIDSGID":       "restrict-suidsgid",
	"ProtectKernelLogs":      "protect-kernel-logs",
}

// specifierKeys are the mapped directives and paths whose %-specifiers
// are expanded. systemd expands them there when it loads the unit;
// slinit has none. The Exec lines expand theirs word by word, once a
// word is unquoted, as systemd does (parseExecLine).
var specifierKeys = map[string]bool{
	// The Condition*/Assert* rules expand their own specifiers
	// (systemd_map_unit.go), so that one slinit cannot expand leaves the
	// check out with a warning instead of passing "%x" on.
	"WorkingDirectory": true, "RootDirectory": true, "EnvironmentFile": true, "PIDFile": true,
	"ReadOnlyPaths": true, "ReadWritePaths": true, "InaccessiblePaths": true,
	"NoExecPaths": true, "ExecPaths": true, "NetworkNamespacePath": true, "IPCNamespacePath": true,
	"BindReadOnlyPaths": true, "TemporaryFileSystem": true,
	"RuntimeDirectory": true, "StateDirectory": true, "CacheDirectory": true,
	"LogsDirectory": true, "ConfigurationDirectory": true,
	"Description": true, "SupplementaryGroups": true,
	"RequiresMountsFor": true, "WantsMountsFor": true, "Slice": true,
}

// expandSpecifiers expands the systemd specifiers in val that have one
// fixed meaning for a service that is not a template (the converter
// refuses templates): %% %n %N %p %P %i %I %j %J %f %v, the %t %S %C %L %E %T %V %d
// %D directories and the manager's own %h %s %u %U %g %G. They used to pass through literally, so a service ran
// with "%t/%N.sock" for an argument and nothing said so. For a user
// instance (cfg.scope) the directories are the user's XDG ones, and the
// user's own %h %s %u %U %g %G and %D have one fixed meaning too, as in
// systemd's user manager (src/core/unit-printf.c). Those that depend on
// the host or the boot (%H %l %q %m %b %a and the os-release ones) are
// expanded in a unit that is loaded; in one converted to a file they, and
// any other, are left as written with a
// WARN, and so is a user one this instance does not know (%t without
// $XDG_RUNTIME_DIR). As in systemd's specifier_printf, a % before
// anything but a letter, a digit or % is literal.
//
// A value with a control character in it, a line break in os-release or a
// %I of "a\x0ab", is not used: the settings are lines of text, and the
// rest of the value would be a setting of its own. The specifier stays as
// written, with a WARN, and a line that confines the service then refuses
// the unit.
func expandSpecifiers(cfg *SystemdConfig, key, val string) (string, []SystemdWarning) {
	out, warns, control := expandSpecifierText(cfg, key, val)
	if len(control) == 0 {
		return out, warns
	}
	why := fmt.Sprintf("the value of %s has a control character (a line break, for one)", strings.Join(control, " "))
	if specifierConfines[key] {
		secRefuse(cfg, key, val, errors.New(why))
	}
	return out, append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s=%s: %s; it is not used, and the specifier is left as written", key, val, why)})
}

// specifierConfines are the directives that confine the service and take
// specifiers, but for those that refuse an unexpanded one themselves.
var specifierConfines = map[string]bool{
	"User": true, "Group": true, "RootDirectory": true,
	"ReadOnlyPaths": true, "InaccessiblePaths": true, "NoExecPaths": true,
	"ReadOnlyDirectories": true, "InaccessibleDirectories": true,
	"BindPaths": true, "BindReadOnlyPaths": true, "TemporaryFileSystem": true,
	"NetworkNamespacePath": true, "IPCNamespacePath": true,
}

// nameSpecifiers are the specifiers whose value is the unit's name, or a
// path made of it.
const nameSpecifiers = "nNpPiIjJfdyY"

// systemdSpecifierLetters are the specifiers a unit may use in systemd
// (src/shared/specifier.h, src/core/unit-printf.c), including the
// deprecated %c %r %R. Any other letter or digit after a % makes
// specifier_printf fail.
const systemdSpecifierLetters = "aAbBCcdDEfgGhHiIjJlLmMnNopPqrRsStTuUvVwWyY"

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

func expandSpecifierText(cfg *SystemdConfig, key, val string) (_ string, _ []SystemdWarning, control []string) {
	if strings.IndexByte(val, '%') < 0 {
		return val, nil, nil
	}
	var b strings.Builder
	var unknown, notSystemd []string
	unit := cfg.svcName // without its suffix
	if cfg.specUnit != "" {
		unit = strings.TrimSuffix(cfg.specUnit, filepath.Ext(cfg.specUnit))
	}
	// write adds the value v of specifier c.
	write := func(c byte, v string) {
		if hasControl(v) {
			control = append(control, "%"+string(c))
			v = "%" + string(c)
		}
		b.WriteString(v)
	}
	for i := 0; i < len(val); i++ {
		if val[i] != '%' || i+1 == len(val) {
			b.WriteByte(val[i])
			continue
		}
		i++
		c := val[i]
		if cfg.properties && strings.IndexByte(nameSpecifiers, c) >= 0 {
			b.WriteByte('%')
			b.WriteByte(c)
			continue
		}
		if v, ok := userSpecifier(cfg.scope, c); ok {
			if v != "" {
				write(c, v)
				continue
			}
			b.WriteByte('%')
			b.WriteByte(c)
			unknown = append(unknown, "%"+string(c))
			continue
		}
		switch c {
		case '%':
			b.WriteByte('%')
		case 'n':
			if cfg.specUnit != "" {
				write(c, cfg.specUnit)
			} else {
				write(c, cfg.svcName+".service")
			}
		case 'N':
			write(c, unit)
		case 'p':
			prefix, _, _ := cutInstance(unit)
			write(c, prefix)
		case 'i':
			// Empty outside an instance of a template.
			_, instance, _ := cutInstance(unit)
			write(c, instance)
		case 't':
			b.WriteString("/run")
		case 'S':
			b.WriteString("/var/lib")
		case 'C':
			b.WriteString("/var/cache")
		case 'L':
			b.WriteString("/var/log")
		case 'E':
			b.WriteString("/etc")
		case 'v':
			// The kernel release, as uname -r prints it: the running
			// kernel's, as systemd expands it when it loads the unit.
			b.WriteString(kernelRelease())
		default:
			var v string
			var ok bool
			// In a template for Accept=yes these two are the connection's;
			// in the socket unit they are its own.
			if !cfg.acceptTmpl || cfg.specUnit != "" || c != 'I' && c != 'f' {
				v, ok = nameSpecifier(unit, c)
			}
			if !ok {
				v, ok = tmpSpecifier(cfg.live, c)
			}
			if !ok && !cfg.scope.IsUser() {
				v, ok = fixedSpecifier(cfg, c)
			}
			if !ok && cfg.live {
				v, ok = hostSpecifier(cfg, c)
			}
			if ok {
				write(c, v)
				continue
			}
			b.WriteByte('%')
			b.WriteByte(c)
			if strings.IndexByte(systemdSpecifierLetters, c) >= 0 {
				unknown = append(unknown, "%"+string(c))
			} else if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
				notSystemd = append(notSystemd, "%"+string(c))
			}
		}
	}
	var warns []SystemdWarning
	if len(unknown) > 0 {
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
			"%s=%s: specifier %s not expanded — slinit has no equivalent; it is passed on literally, so replace it by hand",
			key, val, strings.Join(unknown, " "))})
	}
	if len(notSystemd) > 0 {
		// specifier_printf fails on an alphanumeric it has no entry for
		// (EBADSLT), and the setting is ignored.
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
			"%s=%s: %s is no specifier of systemd, which ignores the whole line; it is passed on literally here, so write %%%% for a percent sign",
			key, val, strings.Join(notSystemd, " "))})
	}
	return b.String(), warns, control
}

// userSpecifier is the value of specifier c in a user instance's scope,
// and whether c is one the user manager gives its own value; "" with
// ok is a value this instance does not know. Nothing for the system
// instance, whose values expandSpecifiers keeps as they always were.
func userSpecifier(scope *ManagerScope, c byte) (string, bool) {
	if !scope.IsUser() {
		return "", false
	}
	switch c {
	case 't':
		return scope.RuntimeDir, true
	case 'S':
		return scope.StateDir, true
	case 'C':
		return scope.CacheDir, true
	case 'L':
		return scope.LogsDir, true
	case 'E':
		return scope.ConfigDir, true
	case 'D':
		return scope.DataDir, true
	case 'h':
		return scope.Home, true
	case 's':
		return scope.Shell, true
	case 'u':
		return scope.UserName, true
	case 'U':
		return strconv.Itoa(scope.UID), true
	case 'g':
		return scope.GroupName, true
	case 'G':
		return strconv.Itoa(scope.GID), true
	}
	return "", false
}

// boolWord normalises systemd's true/false/1/0/on/off to slinit's yes/no.
func boolWord(v string) string {
	if truthy(v) {
		return "yes"
	}
	return "no"
}

type condDir struct {
	name  string // e.g. "condition-path-exists"
	value string
}

// --- Convert entry point ---

func ConvertSystemdUnit(path string) (*SystemdConfig, []SystemdWarning, error) {
	return ConvertSystemdUnitIn(path, nil)
}

// ConvertSystemdUnitIn converts the unit at path together with its
// drop-ins found in unitDirs (systemdDropins), the unit directories in
// priority order. With no unitDirs the unit is read alone.
func ConvertSystemdUnitIn(path string, unitDirs []string) (*SystemdConfig, []SystemdWarning, error) {
	return ConvertSystemdUnitFor(nil, path, unitDirs)
}

// ConvertSystemdUnitFor is ConvertSystemdUnitIn for the manager scope
// names: a user instance's (ManagerScope) translates specifiers, User=
// and Group= as systemd's user manager does. nil is the system instance.
func ConvertSystemdUnitFor(scope *ManagerScope, path string, unitDirs []string) (*SystemdConfig, []SystemdWarning, error) {
	return convertServiceUnit(&SystemdConfig{scope: scope}, path, unitDirs)
}

// ConvertSystemdInstanceFor is ConvertSystemdUnitFor for the service name,
// which a template at path, foo@.service, is an instance of when name is
// foo@bar.
func ConvertSystemdInstanceFor(scope *ManagerScope, path, name string, unitDirs []string) (*SystemdConfig, []SystemdWarning, error) {
	return convertServiceUnit(&SystemdConfig{scope: scope, instanceOf: strings.TrimSuffix(name, ".service")}, path, unitDirs)
}

func convertServiceUnit(cfg *SystemdConfig, path string, unitDirs []string) (*SystemdConfig, []SystemdWarning, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	base := filepath.Base(abs)
	if unit := strings.TrimSuffix(base, ".in"); mountUnitSuffix(unit) != "" {
		return convertMountUnit(cfg, abs, unit, unitDirs)
	}
	// Guard: only .service and the three above. Also accept the .service.in template
	// form (systemd source ships units with a trailing .in that
	// meson expands at install time — real-world convert targets
	// might live in either form).
	if !strings.Contains(base, ".service") {
		suffix := filepath.Ext(base)
		return nil, nil, fmt.Errorf("unsupported unit type %q — only .service, .mount, .automount and .swap are handled", suffix)
	}
	// Strip .service or .service.in — leave a bare svc name for slinit.
	name := strings.TrimSuffix(base, ".in")
	name = strings.TrimSuffix(name, ".service")
	if strings.Contains(base, "@") {
		if cfg.instanceOf != "" && systemdTemplate(cfg.instanceOf) == base {
			name = cfg.instanceOf
		}
		if systemdTemplate(name) == "" {
			return nil, nil, fmt.Errorf("template unit (contains '@') — instantiate first, then convert")
		}
	}
	return convertSystemdUnit(cfg, abs, name, unitDirs)
}

// ConvertSystemdAcceptUnitIn converts the template foo@.service at path
// as the service foo, for foo.socket with Accept=yes: systemd starts an
// instance of the template per connection, which is slinit's
// socket-accept, one run of the command per connection with the
// connection on stdin, stdout and stderr. The instance (%i) is empty.
func ConvertSystemdAcceptUnitIn(path, name string, unitDirs []string) (*SystemdConfig, []SystemdWarning, error) {
	return ConvertSystemdAcceptUnitFor(nil, path, name, unitDirs)
}

// ConvertSystemdAcceptUnitFor is ConvertSystemdAcceptUnitIn for the
// manager scope names (ConvertSystemdUnitFor).
func ConvertSystemdAcceptUnitFor(scope *ManagerScope, path, name string, unitDirs []string) (*SystemdConfig, []SystemdWarning, error) {
	return convertAcceptUnit(&SystemdConfig{scope: scope}, path, name, unitDirs)
}

func convertAcceptUnit(cfg *SystemdConfig, path, name string, unitDirs []string) (*SystemdConfig, []SystemdWarning, error) {
	cfg.acceptTmpl = true
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	return convertSystemdUnit(cfg, abs, name, unitDirs)
}

// convertSystemdUnit converts the unit at abs into cfg, which has the
// scope, acceptTmpl and live set.
func convertSystemdUnit(cfg *SystemdConfig, abs, name string, unitDirs []string) (*SystemdConfig, []SystemdWarning, error) {
	unit := strings.TrimSuffix(filepath.Base(abs), ".in")
	if !cfg.acceptTmpl && systemdTemplate(name) != "" {
		unit = name + ".service" // whose drop-ins are the template's too
	}
	texts, read, readWarns, err := readUnitAndDropins(cfg.sources, cfg.scope, abs, unitDirs, unit)
	if err != nil {
		return nil, nil, fmt.Errorf("read: %w", err)
	}
	applied := read[1:]
	cfg.svcName, cfg.unitPath, cfg.unitDirs = name, abs, unitDirs
	cfg.svcType = "process" // default; overridden by Type=
	cfg.restart = "no"      // systemd default is Restart=no

	warns := append(readWarns, parseSystemdUnit(cfg, texts[0], texts[1:]...)...)
	warns = append(warns, applySystemdSockets(cfg, unitDirs)...)
	if !cfg.live { // the loader knows more services than the units
		dirs := append(slices.Clone(unitDirs), filepath.Dir(abs))
		exists := func(name string) bool {
			prefix, _, inst := cutInstance(name)
			if findUnitFile(name+".service", dirs) != "" || inst && findUnitFile(prefix+"@.service", dirs) != "" {
				return true
			}
			// foo.socket with Accept=yes and foo@.service are the service foo.
			_, accept, err := SystemdAcceptTemplate(cfg.scope, dirs, name)
			return err == nil && accept
		}
		cfg.depends = requireSocketOwners(cfg.depends, cfg.socketOwner, exists)
		warns = append(warns, dropSocketOnlyRefs(cfg, dirs, exists)...)
	}
	if !cfg.acceptTmpl {
		warns = append(warns, applySystemdTimer(cfg, unitDirs)...)
		warns = append(warns, applySystemdPath(cfg, unitDirs)...)
		warns = append(warns, warnForeignTriggers(cfg, unitDirs)...)
		warns = append(warns, warnDependencyDirs(cfg, unitDirs, unit)...)
	}
	warns = append(warns, applySystemdSlices(cfg, unitDirs)...)
	if !cfg.live {
		warns = append(warns, openLoops(cfg)...)
	}
	if len(applied) > 0 {
		warns = append(warns, SystemdWarning{"NOTE", "drop-ins applied: " + strings.Join(applied, " ")})
		cfg.comments = append(cfg.comments, "With drop-ins: "+strings.Join(applied, " "))
	}
	return finishConversion(cfg, abs, warns)
}

// finishConversion is the end of every conversion of the unit at abs: what
// refuses it, and the text it reads as.
func finishConversion(cfg *SystemdConfig, abs string, warns []SystemdWarning) (*SystemdConfig, []SystemdWarning, error) {
	if len(cfg.errs) > 0 {
		return nil, nil, fmt.Errorf("%s", strings.Join(cfg.errs, "; "))
	}
	cfg.comments = append([]string{
		fmt.Sprintf("Converted from systemd unit: %s", abs),
		"Review the notes above before enabling.",
	}, cfg.comments...)
	// Whatever a value came from (a name, a path, the environment), the
	// text has one setting a line.
	var g lineGuard
	EmitSlinitFile(&g, cfg)
	if g.bad != "" {
		return nil, nil, fmt.Errorf("a line break in the value of %q: the rest of it would be a setting of its own", g.bad)
	}
	return cfg, warns, nil
}

// lineGuard notes the first line with a line break inside it:
// EmitSlinitFile writes each line with one call.
type lineGuard struct{ bad string }

func (g *lineGuard) Write(p []byte) (int, error) {
	if i := bytes.IndexByte(p, '\n'); i >= 0 && i < len(p)-1 && g.bad == "" {
		g.bad = strings.TrimRight(string(p[:bytes.IndexAny(append(p[:i:i], '='), "=:")]), " +")
	}
	return len(p), nil
}

// --- Parser ---

// sdKeepQuotes are the directives whose value is a list of quoted words,
// read by extractSystemdWord: their quotes group words, as an Exec*=
// line's do, and trimming the quotes around the whole value would split
// LogExtraFields="NOTE=two words" into two fields.
var sdKeepQuotes = map[string]bool{
	"LogExtraFields":   true,
	"Environment":      true,
	"PassEnvironment":  true,
	"UnsetEnvironment": true,

	"StandardInputText": true, // data: the quotes are part of it

	"RuntimeDirectory": true, "StateDirectory": true, "CacheDirectory": true,
	"LogsDirectory": true, "ConfigurationDirectory": true,

	// Lists of paths, split by systemdPathWords.
	"ReadOnlyPaths": true, "ReadWritePaths": true, "InaccessiblePaths": true,
	"ExecPaths": true, "NoExecPaths": true,
	"ReadOnlyDirectories": true, "ReadWriteDirectories": true, "InaccessibleDirectories": true,
	"BindPaths": true, "BindReadOnlyPaths": true, "TemporaryFileSystem": true,
	"RequiresMountsFor": true, "WantsMountsFor": true,

	// ">=5.4" "<7": sdCondVersion.
	"ConditionKernelVersion": true, "AssertKernelVersion": true, "ConditionVersion": true, "AssertVersion": true,
}

// sdWordLists are the directives whose value systemd splits into words
// that hold no blank, with what it splits and unquotes them by.
var sdWordLists = map[string]sdWords{
	"CapabilityBoundingSet":     {unquote: true, relax: true, invert: true},
	"AmbientCapabilities":       {unquote: true, relax: true, invert: true},
	"RestrictAddressFamilies":   {unquote: true, comma: true, invert: true},
	"IOUringFilter":             {unquote: true, comma: true, invert: true},
	"RestrictNetworkInterfaces": {unquote: true, comma: true, invert: true, mark: true},
	"SystemCallFilter":          {comma: true, invert: true},
	"RestrictNamespaces":        {relax: true}, // a line it cannot read allows no type
	"SystemCallArchitectures":   {unquote: true},
	"SecureBits":                {unquote: true, ends: true},
	"Delegate":                  {unquote: true, drop: true},
}

// sdWords is how systemd's extract_first_word reads a list.
type sdWords struct {
	unquote bool // EXTRACT_UNQUOTE; without it a quote is part of the word
	relax   bool // EXTRACT_RELAX: a quote or an escape may be left open
	comma   bool // a comma separates too
	invert  bool // a "~" makes a deny-list; one that is not at the very start is refused
	mark    bool // the reader refuses a name it does not know in a deny-list

	// What a line whose quotes do not balance does, in systemd and here. With
	// neither the unit is refused, as the line may be a confinement.
	drop bool // the line is left out
	ends bool // the words before them count
}

// sdListValue is a list with its words written plainly: "AF_UNIX" "AF_INET"
// is AF_UNIX AF_INET. Trimming the outer quotes alone left
// AF_UNIX" "AF_INET, two names nobody knows. One plain pair of quotes round
// the whole value is taken off, as from any other value (trimQuotes),
// although systemd reads one name there.
//
// An error is a value not to be applied: one systemd drops for its quotes,
// or a "~" that is not at the very start of the text, where systemd looks
// for it, and would be at the start of what is applied here. Taken for a
// deny-list, that allowed what systemd does not.
func sdListValue(val string, w sdWords) (string, error) {
	v := val
	if strings.ContainsAny(val, `"'\`) {
		v = trimQuotes(val)
		if v == val || strings.ContainsAny(v, `"'\`) || w.mark && strings.Contains(v, ",") {
			var err error
			if v, err = sdPlainWords(val, w); err != nil {
				return v, err
			}
			if !strings.HasPrefix(val, "~") && strings.HasPrefix(v, "~") {
				if w.invert {
					return "", errSDLateInvert
				}
				v = "/" + v
			}
		}
	}
	if t := strings.TrimLeft(v, " \t"); w.invert && w.comma && strings.HasPrefix(t, ",") && strings.HasPrefix(strings.TrimLeft(t, " \t,"), "~") {
		return "", errSDLateInvert
	}
	return v, nil
}

var errSDLateInvert = errors.New(`the "~" is not the first character, where alone systemd takes it for a deny-list; write it before any quotes`)

// sdPlainWords splits val as systemd does and joins the words with blanks.
// A word that is empty, or has a separator or a quote in it, is a name
// nobody knows, which systemd leaves out. It stays one, with "/" for that
// character. In a deny-list it is split instead, unless w.mark, and denies
// what it may have meant.
func sdPlainWords(val string, w sdWords) (string, error) {
	val, deny := strings.CutPrefix(val, "~")
	mark := !deny || w.mark
	seps := " \t"
	if w.comma {
		seps += ","
	}
	var words []string
	var word []byte
	in, quote, escaped := false, byte(0), false
	end := func() {
		if len(word) == 0 && !deny {
			word = append(word, '/')
		}
		words = append(words, string(word))
		word, in = word[:0], false
	}
	for i := 0; i < len(val); i++ {
		c := val[i]
		sep := strings.IndexByte(seps, c) >= 0
		switch {
		case !escaped && quote == 0 && sep:
			if in {
				end()
			}
			continue
		case !escaped && c == '\\':
			escaped = true
		case !escaped && quote != 0 && c == quote:
			quote = 0
		case !escaped && quote == 0 && w.unquote && (c == '"' || c == '\''):
			quote = c
		default:
			escaped = false
			if mark && (sep || strings.IndexByte(`,"'`, c) >= 0) {
				c = '/'
			}
			word = append(word, c)
		}
		in = true
	}
	if (quote != 0 || escaped) && !w.relax {
		return strings.Join(words, " "), errSDUnbalancedQuote
	}
	if in {
		end()
	}
	v := strings.Join(words, " ")
	if deny {
		v = "~" + v
	}
	return v, nil
}

// sdUnquoteFirst are the directives whose first word, a device, systemd
// unquotes, before its rights or limit.
var sdUnquoteFirst = map[string]bool{
	"DeviceAllow": true, "IODeviceWeight": true, "IODeviceLatencyTargetSec": true,
	"IOReadBandwidthMax": true, "IOWriteBandwidthMax": true, "IOReadIOPSMax": true, "IOWriteIOPSMax": true,
}

// unquoteFirst takes the quotes off the first word of val. Quotes that do
// not balance are left as they are.
func unquoteFirst(val string) string {
	w, r, _, err := extractSystemdWord(val, true)
	if err != nil {
		return val
	}
	return strings.TrimSpace(w + " " + r)
}

var lineEnds = strings.NewReplacer("\r\n", "\n", "\n\r", "\n", "\r", "\n", "\x00", "\n")

var (
	sectionRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^\[([^\[\]]+)\]\s*$`) })
	kvRe      = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^([A-Za-z][A-Za-z0-9]*)\s*=\s*(.*)$`) })
)

// joinSystemdLines splits a unit into logical lines the way systemd's
// config_parse (src/shared/conf-parser.c) does. A comment line, one
// whose first non-blank character is '#' or ';', is skipped outright,
// also while a continuation is open: systemd lets a unit comment out
// one line of a continued value, and joining it in used to turn
//
//	ExecStart=/usr/bin/foo \
//	#  --debug --insecure \
//	  --bar
//
// into a command with "#", "--debug" and "--insecure" for arguments. A
// comment ending in a backslash neither opens nor extends a
// continuation. A line continues when it ends in an odd run of
// backslashes, counted over the value joined so far, with nothing
// after them, not even blanks; the last backslash becomes a space and
// the next line is appended as it is. A continuation still open at the
// end of the file is a line of its own.
//
// A byte order mark before the first line is skipped, as there: with it
// the first section header was no header, and what followed it, [Unit] as
// a rule, was dropped without a word.
func joinSystemdLines(content string) []string {
	content = strings.TrimPrefix(content, "\ufeff")
	// read_line ends a line at \n, \r or \0, and takes \r\n and \n\r for one
	// end; a file with only \r between its lines was one line here.
	if strings.ContainsAny(content, "\r\x00") {
		content = lineEnds.Replace(content)
	}
	scanner := bufio.NewScanner(strings.NewReader(content))
	// No line is too long: one over a fixed limit ended the scan there,
	// and what the rest of the unit asks for was dropped in silence.
	scanner.Buffer(nil, len(content)+1)
	var joined []string
	var cont string
	inCont := false
	for scanner.Scan() {
		line := scanner.Text()
		if l := strings.TrimLeft(line, " \t\n\r"); l != "" && (l[0] == '#' || l[0] == ';') {
			continue
		}
		p := line
		if inCont {
			p = cont + line
		}
		escaped := false
		for i := 0; i < len(p); i++ {
			if escaped {
				escaped = false
			} else if p[i] == '\\' {
				escaped = true
			}
		}
		if escaped {
			cont, inCont = p[:len(p)-1]+" ", true
			continue
		}
		joined = append(joined, p)
		cont, inCont = "", false
	}
	if inCont {
		joined = append(joined, cont)
	}
	return joined
}

// parseSystemdUnit is a section-aware INI parser that also joins
// backslash-continued values (systemd allows `Foo=bar \` newline
// `continuation` as one logical assignment). Only [Unit] and
// [Service] sections influence the output; [Install] is read for
// the WantedBy note but doesn't drive any directive.
//
// dropins are the contents of the unit's drop-in files, in the order
// systemd applies them (systemdDropins): read after the unit, as more
// assignments to the same keys, so an empty ExecStart= followed by a new
// one replaces the command and a list directive adds to the unit's list.
// The whole-unit folds below run once, over everything.
func parseSystemdUnit(cfg *SystemdConfig, content string, dropins ...string) []SystemdWarning {
	var warns []SystemdWarning

	// State for the multiple-ExecStartPre check.
	preStartCount := 0
	postStartCount := 0

	files := append([]string{content}, dropins...)
	cfg.permStartOnly = permissionsStartOnly(files)
	for _, file := range files {
		warns = append(warns, parseSystemdFile(cfg, file, &preStartCount, &postStartCount)...)
	}
	fin := finishSystemdUnit(cfg)
	if cfg.hooksHandled {
		// Said of the pre-start-command and post-start-command the
		// lines no longer are: a "-" slinit only logs, a "+" written as
		// slinit's, and variables expanded when the file is loaded (a
		// step that names such a variable is dropped, with its own
		// warning).
		warns = slices.DeleteFunc(warns, func(w SystemdWarning) bool {
			if !strings.HasPrefix(w.Msg, "ExecStartPre=") && !strings.HasPrefix(w.Msg, "ExecStartPost=") {
				return false
			}
			return strings.Contains(w.Msg, "only logs a failing post-start-command") ||
				strings.Contains(w.Msg, "expands them when the file is loaded") ||
				strings.Contains(w.Msg, `slinit's "+"`)
		})
	}
	return append(warns, fin...)
}

// permissionsStartOnly reads PermissionsStartOnly= ahead of the other
// keys: it applies to every Exec*= line of the unit, wherever it stands
// among them. The last assignment wins, an empty one resets it, and a
// value that is not a boolean leaves it as it was (the rule warns about
// it when the keys are applied).
func permissionsStartOnly(files []string) bool {
	on := false
	for _, file := range files {
		section := ""
		for _, raw := range joinSystemdLines(file) {
			line := strings.TrimSpace(raw)
			if m := sectionRe().FindStringSubmatch(line); m != nil {
				section = m[1]
				continue
			}
			m := kvRe().FindStringSubmatch(line)
			if m == nil || section != "Service" || m[1] != "PermissionsStartOnly" {
				continue
			}
			v := trimQuotes(strings.TrimSpace(m[2]))
			if v == "" && !quotedEmpty(strings.TrimSpace(m[2])) {
				on = false
			} else if b, err := systemdBool(v); err == nil {
				on = b
			}
		}
	}
	return on
}

// parseSystemdFile applies the assignments of one unit file or drop-in.
// Each file starts outside any section, as in systemd: a drop-in's keys
// before its first [Section] header are ignored.
func parseSystemdFile(cfg *SystemdConfig, content string, preStartCount, postStartCount *int) []SystemdWarning {
	var warns []SystemdWarning
	section := ""
	for _, raw := range joinSystemdLines(content) {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if m := sectionRe().FindStringSubmatch(line); m != nil {
			section = m[1]
			continue
		}
		m := kvRe().FindStringSubmatch(line)
		if m == nil {
			continue
		}
		key := m[1]
		val := strings.TrimSpace(m[2])
		if cfg.mount != nil && section != "Unit" && section != "Install" {
			warns = append(warns, cfg.mount.apply(cfg, section, key, val)...)
			continue
		}
		written := ""
		if (section == "Unit" || section == "Service") && quotedEmpty(val) {
			if w, done := cfg.applyQuotedEmpty(section, key, val); done {
				warns = append(warns, w...)
				continue
			}
		}
		// Strip surrounding double quotes if present (single-quote
		// isn't standard here but be tolerant). Not on an Exec*= line:
		// there quotes group words (parseExecLine), and
		// "/opt/my app/run" --name "a b" would lose the first and last.
		if l, ok := sdWordLists[key]; ok && section == "Service" {
			v, err := sdListValue(val, l)
			switch {
			case err == nil:
			case l.drop:
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s=%s ignored, as systemd ignores it: %v", key, val, err)})
				continue
			case l.ends:
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s=%s: %v; only what is before that counts, as in systemd", key, val, err)})
			default:
				secRefuse(cfg, key, val, err)
				continue
			}
			if v != trimQuotes(val) {
				written = val
			}
			val = v
		} else if sdUnquoteFirst[key] && strings.ContainsAny(val, `"'`) {
			val = trimQuotes(unquoteFirst(val))
		} else if !strings.HasPrefix(key, "Exec") && !sdKeepQuotes[key] {
			val = trimQuotes(val)
		}
		if section != "Install" && specifierKeys[key] {
			var w []SystemdWarning
			val, w = expandSpecifiers(cfg, key, val)
			warns = append(warns, w...)
		} else if section != "Install" && systemdUnitRefs[key] {
			var w []SystemdWarning
			val, w = expandUnitRefs(cfg, key, val)
			warns = append(warns, w...)
		}

		switch section {
		case "Unit":
			if cfg.mount != nil && key == "DefaultDependencies" {
				warns = append(warns, setBool(&cfg.mount.defaultDeps, cfg.svcName, key, val)...)
			}
			rest, w := cfg.mountRefs(key, val)
			warns = append(warns, w...)
			if rest == "" && val != "" {
				continue
			}
			val = rest
			noteSocketPulls(cfg, key, val)
			warns = append(warns, applyUnitKey(cfg, key, val)...)
		case "Service":
			w := applyServiceKey(cfg, key, val, preStartCount, postStartCount)
			if written != "" {
				for i := range w {
					w[i].Msg += fmt.Sprintf(" (the unit has %s=%s)", key, written)
				}
			}
			warns = append(warns, w...)
		case "Install":
			if key == "Also" {
				if cfg.installAlso = append(cfg.installAlso, strings.Fields(val)...); val == "" {
					cfg.installAlso = nil
				}
			}
			warns = append(warns, applyInstallKey(cfg, key, val)...)
		}
	}
	return warns
}

// finishSystemdUnit runs the folds that need the whole unit, drop-ins
// included: capability and address-family sets, the syscall filter, and
// the settings that depend on Type=.
func finishSystemdUnit(cfg *SystemdConfig) []SystemdWarning {
	ensureSdRegistry()
	cfg.defaultType()
	// First: the finishers that need a cgroup of the service's own
	// (device filters, managed-oom) see the one it gives.
	warns := cgroupSlice(cfg)
	warns = append(warns, noCommandActions(cfg)...)
	if cfg.ioUringNone != "" {
		secRefuse(cfg, "IOUringFilter", cfg.ioUringNone, errors.New("no operation is allowed, which io-uring-filter cannot say"))
	}
	for _, f := range sdFinishers {
		warns = append(warns, f(cfg)...)
	}
	warns = append(warns, lifetimeSlice(cfg)...)
	warns = append(warns, delegateSlice(cfg)...)
	warns = append(warns, finishUserScope(cfg)...)
	warns = append(warns, finishPrivateUsers(cfg)...)
	if d, ok := strings.CutPrefix(cfg.workingDir, "-"); ok && filepath.IsAbs(d) {
		// "-": a missing directory is no error in systemd; slinit's
		// working-dir has no such prefix, so it is left out when it is
		// not there, and written bare when it is.
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			cfg.workingDir = d
		} else {
			cfg.workingDir = ""
			warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("WorkingDirectory=-%s does not exist — left out, as systemd would ignore it", d)})
		}
	}
	hookWarns, hooksInCommand, hooksDropped := cfg.foldHooksIntoCommand()
	cfg.hooksHandled = hooksInCommand || hooksDropped
	warns = append(warns, hookWarns...)
	if !hooksInCommand && !hooksDropped {
		warns = append(warns, foldStartHooks("ExecStartPre", "pre-start-command", cfg.preStartAll, &cfg.preStart, &cfg.preStartPriv)...)
		warns = append(warns, foldStartHooks("ExecStartPost", "post-start-command", cfg.postStartAll, &cfg.postStart, &cfg.postStartPriv)...)
	}
	// A refused fold keeps the last ExecStop=, as one stop-command
	// always has; the start hooks keep the first.
	stopWarns, folded := foldHooks("ExecStop", "stop-command", cfg.stopAll, &cfg.stopCommand, &cfg.stopPriv, true)
	warns = append(warns, stopWarns...)
	if folded {
		warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("the %d ExecStop= lines share one stop-timeout, "+
			"where systemd gives each its own TimeoutStopSec=", len(cfg.stopAll))})
	}
	if cfg.capBounding.set {
		switch cfg.capBounding.mask {
		case allCaps:
			// No limit, as systemd leaves the set alone.
		case 0:
			cfg.mapped = append(cfg.mapped, kvPair{"capability-bounding-set", "none"})
		default:
			cfg.mapped = append(cfg.mapped, kvPair{"capability-bounding-set", capNames(cfg.capBounding.mask)})
		}
	}
	if n := cfg.namespaces; n.set {
		cfg.mapped = append(cfg.mapped, kvPair{"restrict-namespaces", n.value()})
	}
	if f := cfg.addrFamilies; f.set {
		if f.allow {
			cfg.mapped = append(cfg.mapped, kvPair{"restrict-address-families", strings.Join(f.fams, " ")})
		} else if allowed, err := f.complement(); err != nil {
			cfg.errs = append(cfg.errs, err.Error())
		} else {
			cfg.mapped = append(cfg.mapped, kvPair{"restrict-address-families", allowed})
			warns = append(warns, SystemdWarning{"NOTE", "RestrictAddressFamilies=~" + strings.Join(f.fams, " ") +
				" → restrict-address-families allowing every other family, by number"})
		}
	}
	if len(cfg.syscallLines) > 0 {
		refusal, _ := cfg.hasMapped("system-call-error-number")
		v, notes, err := mergeSyscallFilter(cfg.syscallLines, refusal)
		if err != nil {
			cfg.errs = append(cfg.errs, err.Error())
		} else {
			if verr := validateSlinitSetting("system-call-filter", v); verr != nil {
				// A name slinit has no system call for, or no errno: the
				// file would not load. Said here, where the unit is
				// converted.
				secRefuse(cfg, "SystemCallFilter", v, verr)
			} else {
				cfg.mapped = append(cfg.mapped, kvPair{"system-call-filter", v})
				warns = append(warns, notes...)
			}
		}
	}
	if cfg.chroot != "" && !filepath.IsAbs(cfg.chroot) {
		secRefuse(cfg, "RootDirectory", cfg.chroot, fmt.Errorf("the path must be absolute"))
	} else if cfg.chroot != "" && cfg.svcType != "process" {
		// The loader refuses a chroot beside any other type, which would
		// run the command outside the jail.
		secRefuse(cfg, "RootDirectory", cfg.chroot, fmt.Errorf("slinit confines a type = process service only, not type = %s", cfg.svcType))
	}
	if cfg.capAmbient.mask != 0 {
		cfg.mapped = append(cfg.mapped, kvPair{"capabilities", capNames(cfg.capAmbient.mask)})
	}
	if strings.HasPrefix(cfg.runAs, ":") {
		// Group= without User= runs as root with that group, as in
		// systemd; ":group" is a run-as slinit rejects.
		cfg.runAs = "root" + cfg.runAs
	}
	if hooksInCommand {
		// Folded with the hooks above.
	} else if cfg.svcType == "scripted" && len(cfg.commandAll) > 1 {
		// A oneshot runs each ExecStart= in turn, as its ExecStartPre=
		// lines: one shell, the "-" handled per step.
		var priv bool
		if w := foldStartHooks("ExecStart", "command", cfg.commandAll, &cfg.command, &priv); len(w) > 0 && w[0].Level == "NOTE" {
			cfg.commandIgnoreFailure, cfg.commandArgv = false, nil
			warns = append(warns, w...)
		} else {
			warns = append(warns, w...)
		}
	} else if len(cfg.commandAll) > 1 {
		var dropped []string
		for _, c := range cfg.commandAll[:len(cfg.commandAll)-1] {
			dropped = append(dropped, c.value)
		}
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
			"multiple ExecStart= — slinit runs one command, keeping the last (dropped: %q); "+
				"run the steps from one script if they all matter", strings.Join(dropped, "; "))})
	}
	warns = append(warns, cfg.finishExecStart()...)
	if cfg.svcType == "scripted" && !cfg.startTimeoutSet {
		// systemd gives a oneshot no start timeout unless the unit
		// sets one (service_add_extras: DefaultTimeoutStartSec does not
		// apply). slinit's 60 s default interrupted every converted
		// oneshot that ran longer, an fsck or a firmware load.
		cfg.startTimeout = "0"
	}
	setHookTimeout(cfg)
	refuseSchedPriority(cfg)
	if cfg.argv0 != "" && cfg.svcType == "scripted" {
		// A scripted service takes no command-argv0.
		warns = append(warns, warnArgv0("ExecStart", cfg.argv0)...)
		cfg.argv0 = ""
	}
	warns = append(warns, applyStopSignal(cfg)...)
	warns = append(warns, noteTargetsStart(cfg)...)
	warns = append(warns, dropAliasRefs(cfg)...)
	warns = append(warns, finishUnorderedPull(cfg)...)
	warns = append(warns, finishPulledInBefore(cfg)...)
	defaultToJournal(cfg)
	return append(warns, confineHooks(cfg)...)
}

// confineHooks gives the start and finish hooks of a confined unit
// sandbox-hooks: systemd confines each such step as it does ExecStart=, but
// for a "+" one. A "!" one, which lifts User= alone, is slinit's "+", with
// no sandbox either; and the filters of the service's cgroup are not the
// hooks'. Both are said.
func confineHooks(cfg *SystemdConfig) []SystemdWarning {
	var steps, bang []string
	look := func(key string, all []foldCmd, kept bool) {
		if !kept || len(all) == 0 {
			return
		}
		root := all[0].priv // the lines that differ in it are dropped
		switch {
		case !root:
			steps = append(steps, key)
		case slices.ContainsFunc(all, func(c foldCmd) bool { return c.priv && !c.plus }):
			bang = append(bang, key)
		}
	}
	look("ExecStartPre=", cfg.preStartAll, cfg.preStart != "")
	look("ExecStartPost=", cfg.postStartAll, cfg.postStart != "")
	_, finish := cfg.hasMapped("finish-command")
	look("ExecStopPost=", cfg.stopPostAll, finish)
	if len(steps)+len(bang) == 0 || !cfg.sandboxed() {
		return nil
	}
	var warns []SystemdWarning
	if len(bang) > 0 {
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s not confined: \"!\" becomes slinit's \"+\", which runs the "+
			"command as root without the unit's sandbox, capability and system call limits, where systemd lifts User= and Group= "+
			"alone", strings.Join(bang, " and "))})
	}
	if len(steps) > 0 {
		cfg.setMapped("sandbox-hooks", "yes")
		if f := cfg.cgroupFilters(); len(f) > 0 {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %s not applied to it: slinit filters the service's cgroup, "+
				"and runs a start or finish hook outside it, where systemd runs it inside", strings.Join(steps, " and "),
				strings.Join(f, ", "))})
		}
		if own := cfg.ownPerCommand(); len(own) > 0 {
			warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%s with %s: each of these commands gets one of its own, where "+
				"in systemd the unit's commands share one, so a file or an interface that one makes there the next does not see",
				strings.Join(steps, " and "), strings.Join(own, " and "))})
		}
	}
	return warns
}

// ownPerCommand are the settings of the unit whose namespace holds something
// that its commands may hand to one another.
func (cfg *SystemdConfig) ownPerCommand() []string {
	var found []string
	for _, k := range [][2]string{{"private-tmp", "PrivateTmp="}, {"namespace-net", "PrivateNetwork="}} {
		on := false
		for _, kv := range cfg.mapped {
			if kv.key == k[0] {
				on = kv.value == "yes" // the last one counts
			}
		}
		if on {
			found = append(found, k[1])
		}
	}
	return found
}

// cgroupFilters are the unit's settings that filter what its cgroup does.
func (cfg *SystemdConfig) cgroupFilters() []string {
	var found []string
	for _, k := range []string{"device-policy", "device-allow", "ip-address-deny", "socket-bind-deny", "restrict-network-interfaces"} {
		if v, ok := cfg.hasMapped(k); ok && v != "auto" {
			found = append(found, k)
		}
	}
	return found
}

// sdDefaultTimeout is systemd's DefaultTimeoutStartSec= and
// DefaultTimeoutStopSec= as built (DEFAULT_TIMEOUT_USEC), in seconds.
const sdDefaultTimeout = "90"

// setHookTimeout gives the hooks the time systemd gives each of their
// lines: TimeoutStartSec= for ExecStartPre= and ExecStartPost=,
// TimeoutStopSec= for ExecStopPost=. slinit has one hook-timeout for all,
// the longer of the two then; at its default of 5 s, a database whose
// ExecStartPre= sets its files up on the first start was not started.
func setHookTimeout(cfg *SystemdConfig) {
	if cfg.properties {
		return // the unit they are applied to has its own
	}
	longest := 0.0
	take := func(secs string) {
		if secs == "" {
			secs = sdDefaultTimeout
		}
		switch n, err := strconv.ParseFloat(secs, 64); {
		case err != nil:
		case n == 0:
			longest = math.Inf(1)
		default:
			longest = max(longest, n)
		}
	}
	if cfg.preStart != "" || cfg.postStart != "" {
		take(cfg.startTimeout)
	}
	if _, ok := cfg.hasMapped("finish-command"); ok {
		take(cfg.stopTimeout)
	}
	switch {
	case math.IsInf(longest, 1):
		cfg.setMapped("hook-timeout", "infinity")
	case longest > 0:
		cfg.setMapped("hook-timeout", strconv.FormatFloat(longest, 'f', -1, 64))
	}
}

// defaultType gives a unit without Type= the one systemd does
// (service_add_extras in src/core/service.c): dbus when it has a
// BusName=, simple when it has an ExecStart=, oneshot without one. A unit
// with neither ExecStart= nor ExecStop= is left a process service, whose
// start fails for want of a command: systemd refuses it, or runs its
// SuccessAction= at once, which a scripted service would not.
func (cfg *SystemdConfig) defaultType() {
	switch {
	case cfg.unitType != "" || cfg.properties:
	case lcStateOf(cfg).busName != "":
		cfg.unitType = "dbus"
	case len(cfg.commandAll) == 0 && (len(cfg.stopAll) > 0 || cfg.stopSignal != ""):
		cfg.unitType, cfg.svcType = "oneshot", "scripted"
	}
}

// journalType reports whether log-type = journal is for the service's type.
func (cfg *SystemdConfig) journalType() bool {
	return cfg.svcType == "process" || cfg.svcType == "scripted" || cfg.svcType == "bgprocess"
}

// defaultToJournal sends a service's output to the journal when the unit
// names no other destination: systemd's default is StandardOutput=journal,
// and without a log type slinit drops the output.
func defaultToJournal(cfg *SystemdConfig) {
	if !cfg.journalType() {
		return
	}
	for _, kv := range cfg.mapped {
		switch kv.key {
		case "logfile", "log-type", "close-stdout", "tty-path", "output-logger", "shared-logger":
			return
		}
	}
	cfg.mapped = append(cfg.mapped, kvPair{"log-type", "journal"})
}

// applyStopSignal turns ExecStop=kill -s SIG $MAINPID into term-signal
// when SIG stops the daemon: TERM, INT, QUIT, KILL, or the signal
// KillSignal= already names. Many units send a reload or log-reopen
// signal that way instead (kill -s HUP, USR1, USR2), and as term-signal
// it would override KillSignal=: the daemon would take the HUP, keep
// running until stop-timeout, and be SIGKILLed. Such an ExecStop= is
// dropped with a warning and KillSignal= (or TERM) stops the service,
// as on 4.0.2, where the kill without a PID failed and TERM followed.
func applyStopSignal(cfg *SystemdConfig) []SystemdWarning {
	if cfg.stopSignal == "" {
		return nil
	}
	sig, err := parseSignal(cfg.stopSignal)
	if err != nil {
		return nil // killMainPID only returns parseable signals
	}
	ok := sig == syscall.SIGTERM || sig == syscall.SIGINT || sig == syscall.SIGQUIT || sig == syscall.SIGKILL
	if !ok && cfg.termSignal != "" {
		k, err := parseSignal(cfg.termSignal)
		ok = err == nil && k == sig
	}
	if ok {
		cfg.termSignal = cfg.stopSignal
		return []SystemdWarning{{"NOTE", fmt.Sprintf("ExecStop=%s → term-signal = %s", cfg.stopLine, cfg.stopSignal)}}
	}
	return []SystemdWarning{{"WARN", fmt.Sprintf(
		"ExecStop=%s uses $MAINPID, which slinit does not provide — dropped; %s does not stop a daemon as KillSignal= does, "+
			"so it is not made the term-signal; slinit stops the service with its term-signal",
		cfg.stopLine, cfg.stopSignal)}}
}

// dropAliasRefs leaves out the dependencies naming one of the unit's own
// aliases, which [Install] gives only after [Unit] has been read:
// dbus-broker.service is Alias=dbus.service and Requires=dbus.socket,
// its own socket, which would otherwise be a dependency on a "dbus"
// service — itself, or nothing.
func dropAliasRefs(cfg *SystemdConfig) []SystemdWarning {
	if len(cfg.aliases) == 0 {
		return nil
	}
	var warns []SystemdWarning
	isAlias := func(n string) bool {
		for _, a := range cfg.aliases {
			if a == n {
				return true
			}
		}
		return false
	}
	filter := func(key string, refs []string) []string {
		var out []string
		for _, r := range refs {
			if isAlias(r) {
				warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf(
					"%s %s dropped — it names this service itself, through its Alias=", key, r)})
				continue
			}
			out = append(out, r)
		}
		return out
	}
	cfg.depends = filter("depends-on:", cfg.depends)
	cfg.waitsFor = filter("waits-for:", cfg.waitsFor)
	cfg.after = filter("after:", cfg.after)
	cfg.before = filter("before:", cfg.before)
	conds := cfg.conditions[:0]
	for _, c := range cfg.conditions {
		if c.name == "assert-service-started" && isAlias(c.value) {
			warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf(
				"Requisite on %s dropped — it names this service itself, through its Alias=", c.value)})
			continue
		}
		conds = append(conds, c)
	}
	cfg.conditions = conds
	return warns
}

// [Unit] section directives.
func applyUnitKey(cfg *SystemdConfig, key, val string) []SystemdWarning {
	ensureSdRegistry()
	if r, ok := sdUnitRules[key]; ok {
		return cfg.applyRule("Unit", key, val, r)
	}
	var warns []SystemdWarning
	switch key {
	case "Description":
		// A real directive, not a comment. Emitting it as `# description:`
		// dropped it on the floor: the text survived in the generated
		// file for a human to read, but never reached the service, so
		// `slinitctl status` showed nothing.
		cfg.description = trimQuotes(val)
	case "Documentation", "DefaultDependencies", "IgnoreOnIsolate":
		// Informational or systemd-internal; skip silently.
	case "After", "Before":
		// Ordering only, as in systemd: after: and before: apply when both
		// services start, and start neither. Through 4.0 After= became
		// waits-for:, which also started the other service, and Before=
		// was dropped. An ordering edge that closes a start-order loop
		// with the unit's dependencies (wickedd: Wants=wickedd-nanny;
		// wickedd-nanny: After=wickedd) is dropped with a warning once
		// the tree is loaded, as systemd drops an ordering job on a cycle
		// (ordercycle.go). A unit loaded directly leaves out a name that
		// resolves to nothing, as systemd ignores it: see
		// dropMissingSystemdRefs.
		deps, targets, self := splitUnitRefs(val, cfg.svcName)
		if key == "After" {
			cfg.after = append(cfg.after, deps...)
		} else {
			cfg.before = append(cfg.before, deps...)
		}
		warns = append(warns, noteDroppedTargets(key, targets, self)...)
	case "Requires", "RequiresOverridable", "BindsTo", "BindTo":
		// depends-on: starts the dependency first and stops this service
		// when the dependency stops, for whatever reason. That is
		// BindsTo= (BindTo= is its old spelling) more closely than it is
		// Requires=, which only propagates an explicit stop or restart;
		// both have mapped here since the loader began, and for a
		// dependency that does not die on its own they behave alike.
		// RequiresOverridable= is obsolete; systemd reads it as Requires=.
		deps, targets, self := splitUnitRefs(val, cfg.svcName)
		cfg.depends = append(cfg.depends, deps...)
		if key == "BindsTo" || key == "BindTo" {
			cfg.bindsTo = append(cfg.bindsTo, deps...)
		}
		cfg.pullsTargets = appendTargets(cfg.pullsTargets, targets)
		noteSocketOwners(cfg, val)
		warns = append(warns, noteDroppedTargets(key, targets, self)...)
	case "Requisite", "RequisiteOverridable":
		// NOT the same directive as Requires=, though this used to map
		// them to the same thing. Requires=B starts B alongside the
		// unit; Requisite=B says B must ALREADY be active, must not be
		// started by this unit, and the unit fails if it is not. Mapped
		// to depends-on, a unit written to refuse to start without a
		// precondition instead pulled the precondition up and
		// succeeded — the opposite of what it asked for, and silently.
		//
		// assert-service-started is the precondition form: it fails the
		// start (as a dependency failure should) rather than skipping
		// the service the way a condition- would.
		deps, targets, self := splitUnitRefs(val, cfg.svcName)
		for _, d := range deps {
			cfg.conditions = append(cfg.conditions,
				condDir{"assert-service-started", d})
		}
		warns = append(warns, noteDroppedTargets(key, targets, self)...)
		if len(deps) > 0 {
			warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf(
				"Unit `Requisite=%s` mapped to assert-service-started — add `after:` "+
					"if the two could be starting at the same moment", val)})
		}
	case "Wants":
		deps, targets, self := splitUnitRefs(val, cfg.svcName)
		cfg.waitsFor = append(cfg.waitsFor, deps...)
		cfg.pullsTargets = appendTargets(cfg.pullsTargets, targets)
		warns = append(warns, noteDroppedTargets(key, targets, self)...)
	case "Conflicts", "OnFailure", "OnSuccess", "Upholds",
		"PropagatesReloadTo", "PropagateReloadTo", "ReloadPropagatedFrom", "PropagateReloadFrom",
		"PropagatesStopTo", "StopPropagatedFrom":
		// conflicts: and on-failure:, by name like part-of: (a name that
		// is not installed changes nothing, as in systemd). A target in
		// them is dropped: slinit has no targets to stop or start
		// (OnFailure=emergency.target is failure-action's job).
		deps, targets, self := splitUnitRefs(val, cfg.svcName)
		list := &cfg.conflicts
		switch key {
		case "OnFailure":
			list = &cfg.onFailure
		case "OnSuccess":
			list = &cfg.onSuccess
		case "Upholds":
			list = &cfg.upholds
		case "PropagatesReloadTo", "PropagateReloadTo":
			list = &cfg.reloadTo
		case "ReloadPropagatedFrom", "PropagateReloadFrom":
			list = &cfg.reloadFrom
		case "PropagatesStopTo":
			list = &cfg.stopTo
		case "StopPropagatedFrom":
			list = &cfg.stopFrom
		}
		for _, d := range deps {
			if !slices.Contains(*list, d) {
				*list = append(*list, d)
			}
		}
		warns = append(warns, noteDroppedTargets(key, targets, self)...)
	default:
		if g, ok := sdUnitNoEquivalent[key]; ok {
			warns = append(warns, gapWarning("Unit", key, val, g)...)
		} else if _, ok := sdUnitIgnored[key]; ok {
			// systemd-internal; nothing to carry over.
		} else {
			// Was silent for anything but a condition, so BindsTo=,
			// PartOf= and the like vanished without a word.
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("[Unit] `%s=%s` not mapped", key, val)})
		}
	}
	return warns
}

// [Service] section directives.
func applyServiceKey(cfg *SystemdConfig, key, val string, preN, postN *int) []SystemdWarning {
	ensureSdRegistry()
	// "none" starts the address families over too.
	if all, ok := sdConfineResets[key]; ok && (secValue(val) == "" || key == "RestrictAddressFamilies" && secValue(val) == "none") {
		cfg.takeBackRefusals(all...)
	}
	if r, ok := sdServiceRules[key]; ok {
		return cfg.applyRule("Service", key, val, r)
	}
	var warns []SystemdWarning
	switch key {
	case "Type":
		switch val {
		case "simple", "exec", "forking", "oneshot", "notify", "notify-reload", "dbus", "idle":
			// A mapping that depends on the type systemd sees (BusName=
			// with dbus, ReloadSignal= with notify-reload) reads this in
			// its finisher, as svcType folds several types into one.
			cfg.unitType = val
		}
		switch val {
		case "simple", "exec":
			cfg.svcType = "process"
		case "forking":
			cfg.svcType = "bgprocess"
		case "oneshot":
			cfg.svcType = "scripted"
			// Restart= on a oneshot is decided once the unit is read
			// (lcFinishOneshotRestart): a Restart= line before Type=
			// used to survive, one after it was reset.
		case "notify", "notify-reload":
			// ready-notification = sd-notify, once the whole unit is read
			// (systemd_map_notify.go).
			cfg.svcType = "process"
		case "dbus":
			// A process service whose readiness is its BusName= appearing
			// on the bus (bus-name, wired for Type=dbus only).
			cfg.svcType = "process"
		case "idle":
			cfg.svcType = "process"
			cfg.startWhenIdle = true
		default:
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("Type=%s not recognised", val)})
		}
	case "ExecStart", "ExecStop", "ExecStartPre", "ExecStartPost":
		warns = append(warns, cfg.applyExec(key, val, preN, postN)...)
	case "User":
		// systemd expands their specifiers (unit_full_printf); a user
		// instance's are expanded where userRunAs checks the names.
		if !cfg.scope.IsUser() {
			raw := val
			var w []SystemdWarning
			val, w = expandSpecifiers(cfg, key, val)
			warns = append(warns, w...)
			if val == "" && raw != "" { // %i outside a template; not root
				cfg.refuseForGood(key, raw, "it expands to nothing")
				break
			}
			if strings.Contains(val, ":") {
				// In run-as it would choose the group.
				secRefuse(cfg, key, raw, fmt.Errorf("%q is no name of a user or group", val))
				break
			}
		}
		// run-as is user[:group]; either key may come first.
		if _, group, ok := strings.Cut(cfg.runAs, ":"); ok {
			cfg.runAs = val + ":" + group
		} else {
			cfg.runAs = val
		}
	case "Group":
		if !cfg.scope.IsUser() {
			raw := val
			var w []SystemdWarning
			val, w = expandSpecifiers(cfg, key, val)
			warns = append(warns, w...)
			if val == "" && raw != "" { // %i outside a template; not root
				cfg.refuseForGood(key, raw, "it expands to nothing")
				break
			}
			if strings.Contains(val, ":") {
				// In run-as it would choose the group.
				secRefuse(cfg, key, raw, fmt.Errorf("%q is no name of a user or group", val))
				break
			}
		}
		user, _, _ := strings.Cut(cfg.runAs, ":")
		cfg.runAs = user + ":" + val
	case "SupplementaryGroups":
		// A list; assignments add to it, an empty one resets it.
		if g := strings.Fields(val); len(g) > 0 {
			cfg.supGroups = append(cfg.supGroups, g...)
		} else {
			cfg.supGroups = nil
		}
	case "WorkingDirectory":
		cfg.workingDir = val
	case "RootDirectory":
		if val != "" && val[0] != '/' && val[0] != '%' { // a specifier may be left as written
			cfg.refuseForGood(key, val, "the path must be absolute")
			break
		}
		cfg.chroot = val
	case "EnvironmentFile":
		// systemd reads every file listed, later ones overriding; so does
		// env-file (a first `=` and `+=` for the rest), with the same "-"
		// for one that need not be there. An empty value resets the list.
		if strings.TrimPrefix(val, "-") != "" {
			cfg.envFiles = append(cfg.envFiles, val)
		} else {
			cfg.envFiles = nil
		}
	case "Environment":
		// slinit's environment (since 4.1): the same KEY=VALUE words,
		// quoted for slinit's word splitting; an empty assignment resets
		// the list.
		warns = append(warns, mapEnvironment(cfg, key, val)...)
	case "Restart":
		was := cfg.restartRaw
		cfg.restartRaw = val
		switch val {
		case "no":
			cfg.restart = "no"
		case "always":
			cfg.restart = "yes"
		case "on-failure", "on-abnormal", "on-abort":
			cfg.restart = "on-failure"
		case "on-success":
			cfg.restart = "on-success"
		case "on-watchdog":
			// Narrowed to the watchdog's own restart in lcFinish.
			cfg.restart = "on-failure"
		default:
			// An empty value too: systemd keeps the one before it.
			cfg.restartRaw = was
			warns = append(warns, systemdIgnored(key, val))
		}
	case "RestartSec":
		// A value that is no time span is logged and ignored, as above; it
		// used to fail the whole unit.
		if v := systemdSeconds(val, ""); v == "infinity" {
			cfg.restartDelay = v
		} else if secs, ok := parseSystemdSeconds(val, ""); ok {
			cfg.restartDelay = secs
		} else {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s=%s is no time span — ignored, as systemd does", key, val)})
		}
	case "TimeoutStopSec", "TimeoutStartSec", "TimeoutSec":
		// infinity disables the timeout in both; slinit spells it 0.
		// systemd reads 0 as infinity too (parse_sec_fix_0), and 0 is
		// slinit's "wait forever". A value that is no time span, an
		// empty one included, systemd logs and ignores
		// (config_parse_sec_fix_0, config_parse_service_timeout): the
		// timeout keeps its default, and for a oneshot TimeoutStartSec=
		// still counts as unset. It used to be passed through and fail
		// the whole unit.
		secs, ok := parseSystemdSeconds(val, "0")
		if !ok {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s=%s is no time span — ignored, as systemd does", key, val)})
			break
		}
		if key == "TimeoutStopSec" {
			cfg.stopTimeout = secs
			break
		}
		// Was a note only, which the converter hides without --verbose,
		// so every converted unit got slinit's 60 s default: a unit
		// asking for longer, or for none, was interrupted after a
		// minute. TimeoutSec= sets both, as in systemd's
		// config_parse_service_timeout.
		cfg.startTimeout, cfg.startTimeoutSet = secs, true
		if key == "TimeoutSec" {
			cfg.stopTimeout = secs
		}
	case "PIDFile":
		if slices.Contains(strings.Split(val, "/"), "..") {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("PIDFile=%s is not a normalized path — ignored, as systemd ignores it", val)})
			break
		}
		// A relative path is below /run, or the user's runtime directory.
		if val != "" && !filepath.IsAbs(val) {
			dir := "/run"
			if cfg.scope.IsUser() {
				dir = cfg.scope.RuntimeDir
			}
			if dir == "" {
				// systemd --user does not start without one.
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("PIDFile=%s is below the user's runtime directory, and XDG_RUNTIME_DIR is not set — not applied", val)})
				break
			}
			val = filepath.Join(dir, val)
		}
		cfg.pidFile = val
	case "NoNewPrivileges":
		// config_parse_bool: a value it cannot parse leaves the earlier
		// one. Read as "no", an empty line in a drop-in took the flag off.
		if on, err := systemdBool(trimQuotes(val)); err == nil {
			cfg.noNewPrivs = on
		} else {
			warns = append(warns, systemdIgnored(key, val))
		}
	case "UMask":
		// systemd takes up to 07777 (parse_mode); umask(2) keeps the
		// 0777 bits, which is all slinit's umask accepts.
		if m, err := strconv.ParseUint(strings.TrimSpace(val), 8, 32); err == nil && m > 0o777 && m <= 0o7777 {
			val = fmt.Sprintf("%04o", m&0o777)
		}
		if w := badScalar(key, val, "umask"); w != nil {
			return append(warns, w...)
		}
		cfg.umask = val
	case "KillSignal":
		if s, err := lcSignalFrom(val); err == nil {
			val = s // SIGRTMIN+3 is 37, the one form slinit has for it
		}
		if w := badScalar(key, val, "term-signal"); w != nil {
			return append(warns, w...)
		}
		cfg.termSignal = val
	case "LimitNOFILE":
		warns = append(warns, setRlimit(&cfg.rlimitNofile, key, val, "rlimit-nofile", rlimitCount)...)
	case "LimitCORE":
		warns = append(warns, setRlimit(&cfg.rlimitCore, key, val, "rlimit-core", rlimitSize)...)
	case "LimitDATA":
		warns = append(warns, setRlimit(&cfg.rlimitData, key, val, "rlimit-data", rlimitSize)...)
	case "LimitAS":
		warns = append(warns, setRlimit(&cfg.rlimitAS, key, val, "rlimit-as", rlimitSize)...)
	case "LimitMEMLOCK":
		warns = append(warns, setRlimit(&cfg.rlimitMemlock, key, val, "rlimit-memlock", rlimitSize)...)
	// The sandbox and capability directives below used to be dropped
	// with a note although slinit implements each: a unit loaded
	// directly ran without the confinement it declared.
	case "CapabilityBoundingSet":
		warns = append(warns, cfg.capBounding.apply(key, val, allCaps)...)
	case "AmbientCapabilities":
		warns = append(warns, cfg.capAmbient.apply(key, val, 0)...)
	case "ReadOnlyPaths", "ReadWritePaths", "InaccessiblePaths", "NoExecPaths", "ExecPaths":
		slinitKey := map[string]string{
			"ReadOnlyPaths":     "read-only-paths",
			"ReadWritePaths":    "read-write-paths",
			"InaccessiblePaths": "inaccessible-paths",
			"NoExecPaths":       "no-exec-paths",
			"ExecPaths":         "exec-paths",
		}[key]
		// "-" goes along, so that a path missing when the service starts
		// is skipped then, as in systemd. Decided here it lost the
		// protection of a path that was not there yet when the unit was
		// read (one on a file system mounted later). A missing
		// inaccessible path is skipped without it.
		paths, w := systemdPaths(key, val, key != "InaccessiblePaths")
		warns = append(warns, w...)
		if key == "InaccessiblePaths" {
			// Nothing is hidden by an empty mount on "/": refused, as
			// the native setting is.
			paths = refuseRootMounts(cfg, key, val, paths, false)
		}
		cfg.setMappedList(slinitKey, val, paths)
	case "NetworkNamespacePath", "IPCNamespacePath":
		native := map[string]string{"NetworkNamespacePath": "network-namespace-path", "IPCNamespacePath": "ipc-namespace-path"}[key]
		// One path, no "-" prefix in systemd; it must exist when the
		// service starts, which the runner checks.
		if v := strings.TrimSpace(trimQuotes(val)); v == "" {
			cfg.dropMapped(native)
		} else if strings.HasPrefix(v, "-") || strings.HasPrefix(v, "+") {
			// systemd's config_parse_unit_path_printf takes no prefix.
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s=%s: not an absolute path — not applied", key, v)})
		} else if p, ok, w := systemdPath(key, v, false); ok {
			cfg.mapped = append(cfg.mapped, kvPair{native, p})
		} else {
			warns = append(warns, w...)
		}
	case "BindReadOnlyPaths":
		entries, w := systemdBindPaths(key, val)
		warns = append(warns, w...)
		cfg.resetBinds(val)
		cfg.setMappedList("bind-read-only-paths", val, refuseRootMounts(cfg, key, val, entries, true))
	case "TemporaryFileSystem":
		entries, w := systemdTmpfs(key, val)
		warns = append(warns, w...)
		cfg.setMappedList("temporary-filesystem", val, refuseRootMounts(cfg, key, val, entries, false))
	case "ProtectProc":
		switch v := strings.ToLower(trimQuotes(val)); v {
		case "default", "noaccess", "invisible", "ptraceable":
			cfg.mapped = append(cfg.mapped, kvPair{"protect-proc", v})
		default:
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("ProtectProc=%s not recognised — not applied", val)})
		}
	case "ProcSubset":
		switch v := strings.ToLower(trimQuotes(val)); v {
		case "all", "pid":
			cfg.mapped = append(cfg.mapped, kvPair{"proc-subset", v})
		default:
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("ProcSubset=%s not recognised — not applied", val)})
		}
	case "PrivateNetwork":
		switch on, err := systemdBool(trimQuotes(val)); {
		case err != nil:
			warns = append(warns, systemdIgnored(key, val))
		case on:
			// slinit-runner brings lo up in it, as systemd does.
			cfg.setMapped("namespace-net", "yes")
		default:
			// A drop-in's "no" takes the namespace away again.
			cfg.dropMapped("namespace-net")
		}
	// Hardening directives slinit implements as deliberate equivalents of
	// systemd's, sharing the same value vocabulary — these translate
	// rather than earning a "look it up yourself" note.
	case "PrivateTmp", "ProtectKernelTunables", "ProtectKernelModules",
		"ProtectControlGroups", "ProtectClock", "RestrictRealtime",
		"LockPersonality", "MemoryDenyWriteExecute", "RestrictSUIDSGID",
		"ProtectKernelLogs":
		// A boolean; PrivateTmp= and ProtectControlGroups= are enums that
		// also take one. A value systemd cannot parse it ignores, the
		// earlier setting staying: writing "= no" for it switched off what
		// the unit had switched on.
		native := systemdHardeningNames[key]
		var names []string
		switch key {
		case "PrivateTmp":
			names = []string{"connected", "disconnected"}
		case "ProtectControlGroups":
			names = []string{"private", "strict"}
		}
		switch v, ok := systemdEnumBool(val, names...); {
		case !ok:
			warns = append(warns, systemdIgnored(key, val))
		case v == "yes" || v == "no":
			cfg.mapped = append(cfg.mapped, kvPair{native, v})
		case key == "PrivateTmp":
			// slinit's private-tmp is a tmpfs of the service's own, which
			// is what disconnected asks for; connected is systemd's yes.
			cfg.mapped = append(cfg.mapped, kvPair{native, "yes"})
		case v == "strict":
			cfg.mapped = append(cfg.mapped, kvPair{native, "yes"})
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("ProtectControlGroups=%s → protect-control-groups = yes; "+
				"slinit mounts no cgroup file system of a cgroup namespace for the service, so it sees the host's tree, read-only", val)})
		default: // private
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("ProtectControlGroups=%s has no slinit equivalent: "+
				"slinit mounts no cgroup file system of a cgroup namespace for the service; it sees the host's tree, writable as far as "+
				"its privileges go (protect-control-groups = yes makes it read-only)", val)})
		}
	case "ProtectSystem":
		// no|yes|full|strict on both sides, and any boolean on systemd's.
		// An empty or unknown value is ignored there: copied through, an
		// empty ProtectSystem= in a drop-in switched strict off.
		if v, ok := systemdEnumBool(val, "full", "strict"); ok {
			cfg.mapped = append(cfg.mapped, kvPair{"protect-system", v})
		} else {
			warns = append(warns, systemdIgnored(key, val))
		}
	case "ProtectHome":
		// no|yes|read-only|tmpfs on both sides; as ProtectSystem.
		if v, ok := systemdEnumBool(val, "read-only", "tmpfs"); ok {
			cfg.mapped = append(cfg.mapped, kvPair{"protect-home", v})
		} else {
			warns = append(warns, systemdIgnored(key, val))
		}
	case "RestrictNamespaces":
		// A boolean, or a list of namespace types to allow, or with ~
		// to refuse; lines fold, emitted once the whole unit is read.
		warns = append(warns, cfg.namespaces.apply(val)...)
	case "RestrictAddressFamilies":
		// Same AF_* names. A ~ deny-list becomes the allow-list of
		// every other family, once the whole unit is read.
		warns = append(warns, cfg.addrFamilies.apply(val)...)
	case "SystemCallFilter":
		// Same grammar: syscall names, @groups, and a leading ~ on the
		// first item to switch allow-list to deny-list. Lines are
		// merged once the unit is read (mergeSyscallFilter).
		v := strings.TrimSpace(trimQuotes(val))
		if v == "" {
			cfg.syscallLines = nil
			break
		}
		invert := strings.HasPrefix(v, "~")
		items := strings.FieldsFunc(strings.TrimPrefix(v, "~"), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
		if len(items) == 0 && !invert {
			items = []string{"@default"} // "," names nothing, but it makes the list
		}
		cfg.syscallLines = append(cfg.syscallLines, syscallLine{invert, items})
	// The rest of the seccomp family has the same value shape on both
	// sides. These used to be dropped with a "no slinit equivalent"
	// note, or a "not recognised" warning, while slinit implements each:
	// a unit asking for them ran without them.
	case "SystemCallArchitectures":
		// An architecture slinit has no filter for (s390x, x32) is left
		// out with a warning: the list only allows, so the service is
		// confined the more. A line with none it knows would leave the
		// service unconfined by it, and the loader refuses the name:
		// the unit is refused.
		v := trimQuotes(val)
		if strings.TrimSpace(v) == "" {
			cfg.addOrReset("system-call-architectures", v)
			break
		}
		var kept, left []string
		for _, a := range strings.Fields(v) {
			if _, err := seccomp.ResolveArch(a); err != nil {
				left = append(left, a)
			} else {
				kept = append(kept, a)
			}
		}
		if len(left) > 0 {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
				"SystemCallArchitectures=%s: %s is no architecture slinit filters (native, x86-64, x86, arm64, arm, riscv64), left out: "+
					"the service may use fewer architectures than in systemd", val, strings.Join(left, " "))})
		}
		if len(kept) == 0 {
			secRefuse(cfg, key, val, fmt.Errorf("none of its architectures is one slinit filters"))
			break
		}
		cfg.addOrReset("system-call-architectures", strings.Join(kept, " "))
	case "SystemCallErrorNumber":
		// kill, or any errno name — slinit knows every one. The last one
		// counts, and an empty one is the default, kill.
		cfg.dropMapped("system-call-error-number")
		cfg.addOrReset("system-call-error-number", trimQuotes(val))
	case "SystemCallLog":
		// It only logs, so a name slinit does not know is left out, as
		// systemd does; it must not cost the unit.
		v, invert := strings.CutPrefix(strings.TrimSpace(trimQuotes(val)), "~")
		var kept []string
		for _, n := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
			if !settingTakes("system-call-log", n) {
				warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s=%s: %s is no system call slinit knows — not logged", key, val, n)})
				continue
			}
			kept = append(kept, n)
		}
		list := strings.Join(kept, " ")
		if invert && list != "" {
			list = "~" + list
		}
		if list != "" || v == "" && !invert {
			cfg.addOrReset("system-call-log", list)
		}
	case "IOUringFilter":
		// Operation names, comma- or space-separated, ~ to deny. An empty
		// line drops the ones before it, names slinit does not know too.
		if !strings.HasPrefix(val, "~") {
			cfg.ioUringNone = ""
		}
		cfg.addOrReset("io-uring-filter", trimQuotes(val))
	case "ProtectHostname":
		// systemd also has private[:name], a UTS namespace with its own
		// hostname; slinit's protect-hostname refuses the calls and
		// makes the hostname sysctl files read-only, which is stricter:
		// the service cannot change even a hostname of its own. Left
		// out, the service could change the host's.
		// An empty value resets it; a name is case-sensitive and a
		// private:NAME carries a hostname (config_parse_protect_hostname).
		raw := strings.TrimSpace(trimQuotes(val))
		name, host, hasHost := strings.Cut(raw, ":")
		switch v, ok := systemdEnumBool(name, "private"); {
		case raw == "":
			cfg.mapped = append(cfg.mapped, kvPair{"protect-hostname", "no"})
		case !ok || (hasHost && (v == "no" || host == "")):
			warns = append(warns, systemdIgnored(key, val))
		case v == "private" || hasHost:
			cfg.mapped = append(cfg.mapped, kvPair{"protect-hostname", "yes"})
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("ProtectHostname=%s → protect-hostname = yes; "+
				"slinit has no private hostname, so the service cannot set one at all", val)})
		default:
			cfg.mapped = append(cfg.mapped, kvPair{"protect-hostname", v})
		}
	case "PrivateDevices":
		// slinit's private-devices builds the private /dev (since 4.1;
		// before, the service saw every device of the host, with a
		// warning). The device filter systemd adds with it is
		// device-policy = closed, which finishDeviceFilter says is
		// not written.
		switch on, err := systemdBool(trimQuotes(val)); {
		case err != nil:
			warns = append(warns, systemdIgnored(key, val))
		case on:
			cfg.setMapped("private-devices", "yes")
		default:
			cfg.dropMapped("private-devices")
		}
	case "PrivateUsers":
		// private-users since 4.21; before, a warning. What it cannot be
		// combined with is seen once the whole unit is read
		// (finishPrivateUsers). An empty value is an error to systemd,
		// which keeps the one before it.
		switch v := strings.ToLower(trimQuotes(val)); v {
		case "full", "managed":
			cfg.dropMapped("private-users")
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("PrivateUsers=%s is not carried, the service runs "+
				"in the host's user namespace: private-users has only self and identity", val)})
		case "self", "identity":
			cfg.setMapped("private-users", v)
		default:
			switch on, err := systemdBool(v); {
			case err != nil:
				warns = append(warns, systemdIgnored(key, val))
			case on:
				cfg.setMapped("private-users", "self")
			default:
				cfg.dropMapped("private-users")
			}
		}
	// Same directive, same value shape: a space-separated list of names
	// created under /run, /var/lib and so on. Deferring these was not a
	// missing feature, and it mattered: a unit with RuntimeDirectory=
	// relies on the directory existing before ExecStart runs, and /run
	// is a tmpfs, so without it the service starts into a directory
	// that is not there.
	case "RuntimeDirectory", "StateDirectory", "CacheDirectory", "LogsDirectory", "ConfigurationDirectory":
		// Assignments add up, an empty one resets them; a pair of
		// quotes with nothing between them is not empty.
		if strings.TrimSpace(val) == "" {
			cfg.dropMapped(systemdDirNames[key])
			break
		}
		warns = append(warns, cfg.addServiceDirs(key, val)...)
	case "OOMScoreAdjust":
		// oom-score-adj, not oom-score-adjust: the note this replaces
		// named a directive that does not exist, so an operator
		// following it wrote a file slinit rejects.
		warns = append(warns, cfg.setScalar(key, trimQuotes(val), "oom-score-adj")...)
	case "Nice":
		// `nice`, not `nice-level` as the old note claimed.
		warns = append(warns, cfg.setScalar(key, trimQuotes(val), "nice")...)
	case "Slice":
		// This used to warn that "slinit cgroup grouping differs; review
		// manually", which was wrong on both counts: slinit's `slice=` is
		// systemd-style by construction, and the only real difference is
		// the naming convention. systemd encodes nesting in dashes, so
		// user-1000.slice lives under user.slice, where slinit takes the
		// path. Expanding one into the other is mechanical, and a unit
		// that said Slice= was silently losing its grouping until now.
		if sl := expandSystemdSlice(val); sl != "" {
			cfg.mapped = append(cfg.mapped, kvPair{"slice", sl})
		}
	case "Delegate":
		// Same grammar on both sides: yes/no or a controller list —
		// except empty, which in systemd turns delegation ON with no
		// controllers (config_parse_delegate). slinit has no such form:
		// yes would grant every controller the parent has. Leave it out
		// and say so, rather than refuse the unit or grant more.
		if v := trimQuotes(val); v != "" {
			warns = append(warns, cfg.addDelegate(key, v)...)
		} else {
			cfg.dropMapped("delegate")
			warns = append(warns, SystemdWarning{"WARN", "Delegate= (empty) delegates the cgroup with no controllers; " +
				"slinit has no such form — not delegated. Use `delegate = yes` or a controller list if the service needs it"})
		}
	default:
		if g, ok := sdServiceNoEquivalent[key]; ok {
			warns = append(warns, gapWarning("Service", key, val, g)...)
		} else if _, ok := sdServiceIgnored[key]; ok {
			// systemd-internal; nothing to carry over.
		} else {
			// A directive the registry does not know: one systemd added
			// after testdata/systemd-directives.txt was generated, or a
			// misspelling, which systemd also ignores with a warning.
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("[Service] `%s=%s` not mapped", key, val)})
		}
	}
	return warns
}

// addOrReset adds val to a list setting; an empty val starts it over.
func (cfg *SystemdConfig) addOrReset(setting, val string) {
	if strings.TrimSpace(val) == "" {
		cfg.dropMapped(setting)
		return
	}
	cfg.mapped = append(cfg.mapped, kvPair{setting, val})
}

// addDelegate reads a non-empty Delegate=: controller lists add up, yes
// holds every controller and no takes back all before it. A name that
// cannot be a controller is skipped.
func (cfg *SystemdConfig) addDelegate(key, val string) []SystemdWarning {
	if b, err := systemdBool(val); err == nil {
		cfg.setMapped("delegate", map[bool]string{true: "yes", false: "no"}[b])
		return nil
	}
	var warns []SystemdWarning
	for _, c := range strings.Fields(val) {
		if !settingTakes("delegate", c) {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s=%s: %q is not a controller name — ignored, as systemd does", key, val, c)})
			continue
		}
		switch prev, _ := exMapped(cfg, "delegate"); prev {
		case "yes":
		case "", "no":
			cfg.setMapped("delegate", c)
		default:
			if !slices.Contains(strings.Fields(prev), c) {
				cfg.appendMapped("delegate", c)
			}
		}
	}
	return warns
}

// badScalar is a warning when val, which is not empty, is a value the
// slinit setting does not take: systemd logs such a line and goes on
// without it. Passed on, it made the whole unit fail to load. Only for
// settings that do not confine the service; those refuse the unit.
func badScalar(key, val, setting string) []SystemdWarning {
	if strings.TrimSpace(val) == "" || settingTakes(setting, val) {
		return nil
	}
	return []SystemdWarning{{"WARN", fmt.Sprintf("%s=%s is not a value slinit can read — line ignored, as systemd ignores one it cannot read", key, val)}}
}

// settingTakes reports whether slinit's own parser accepts val for setting.
func settingTakes(setting, val string) bool {
	_, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+setting+" = "+val+"\n"), "x", "x")
	return err == nil
}

// setScalar sets setting to val; an empty val takes back an earlier line.
func (cfg *SystemdConfig) setScalar(key, val, setting string) []SystemdWarning {
	if strings.TrimSpace(val) == "" {
		cfg.dropMapped(setting)
		return nil
	}
	if w := badScalar(key, val, setting); w != nil {
		return w
	}
	cfg.setMapped(setting, val)
	return nil
}

// setRlimit sets *dst from a Limit*= line; an empty one takes it back.
func setRlimit(dst *string, key, val, setting string, parse rlimitParse) []SystemdWarning {
	v, w := rlimitLine(key, val, setting, *dst, parse)
	*dst = v
	return w
}

// [Install] section — informational only for the conversion, but
// worth surfacing so the operator knows the systemd enable target.
func applyInstallKey(cfg *SystemdConfig, key, val string) []SystemdWarning {
	switch key {
	case "WantedBy", "RequiredBy", "UpheldBy":
		// An empty one, in a drop-in say, empties its list alone.
		if cfg.installedBy == nil {
			cfg.installedBy = make(map[string]bool)
		}
		cfg.installedBy[key] = val != ""
		cfg.installed = cfg.installedBy["WantedBy"] || cfg.installedBy["RequiredBy"] || cfg.installedBy["UpheldBy"]
		if val == "" {
			return nil
		}
		if key == "UpheldBy" {
			return []SystemdWarning{{"NOTE", fmt.Sprintf("[Install] UpheldBy=%s — on slinit, `slinitctl enable` has the service started "+
				"at boot; restart = yes keeps it up, where systemd starts it again whenever it is found stopped", val)}}
		}
		if cfg.scope.IsUser() {
			// default.target is the user manager's boot target, as
			// multi-user.target is the system's; the user instance's
			// boot service stands for both.
			return []SystemdWarning{{"NOTE", fmt.Sprintf("[Install] %s=%s — on slinit, add to the user instance's boot service graph or run `slinitctl --user enable %s`", key, val, cfg.svcName)}}
		}
		return []SystemdWarning{{"NOTE", fmt.Sprintf("[Install] %s=%s — on slinit, add to your boot service graph or run `slinitctl enable`", key, val)}}
	case "Also":
		var also []string
		for _, u := range strings.Fields(val) {
			// The service's own socket, timer and path unit are read
			// with it.
			switch base, suffix, _ := cutLast(u, "."); {
			case base == cfg.svcName && (suffix == "service" || suffix == "socket" || suffix == "timer" || suffix == "path"):
			default:
				also = append(also, u)
			}
		}
		if len(also) == 0 {
			return nil
		}
		return []SystemdWarning{{"NOTE", fmt.Sprintf("[Install] Also=%s — `slinitctl enable` enables these with the service when it loads it "+
			"from the unit, as systemctl does; with this file, enable them by name", strings.Join(also, " "))}}
	case "Alias":
		for _, a := range strings.Fields(val) {
			if n, ok := strings.CutSuffix(a, ".service"); ok {
				cfg.aliases = append(cfg.aliases, n)
			}
		}
		return []SystemdWarning{{"NOTE", fmt.Sprintf("[Install] Alias=%s — an alias takes effect where its symlink exists, as systemctl enable makes it; slinit's loader follows such a link to this unit", val)}}
	}
	return nil
}

// applyExec maps one ExecStart=, ExecStop=, ExecStartPre= or
// ExecStartPost= line, each of whose commands parseExecLine has split
// as systemd does, to slinit's command settings.
func (cfg *SystemdConfig) applyExec(key, val string, preN, postN *int) []SystemdWarning {
	if strings.TrimSpace(val) == "" {
		// An empty assignment resets the list, as in systemd.
		switch key {
		case "ExecStart":
			cfg.command, cfg.argv0, cfg.commandIgnoreFailure, cfg.commandArgv = "", "", false, nil
			cfg.commandAll = nil
		case "ExecStop":
			cfg.stopCommand, cfg.stopPriv, cfg.stopSignal, cfg.stopLine = "", false, "", ""
			cfg.stopNoted = false
			cfg.stopAll = nil
		case "ExecStartPre":
			cfg.preStart, cfg.preStartPriv, *preN = "", false, 0
			cfg.preStartAll = nil
		case "ExecStartPost":
			cfg.postStart, cfg.postStartPriv, *postN = "", false, 0
			cfg.postStartAll = nil
		}
		return nil
	}
	cmds, warns, err := parseExecLine(cfg, key, val)
	if err != nil {
		cfg.errs = append(cfg.errs, err.Error())
		return warns
	}
	for _, c := range cmds {
		argv := c.cmd.argv
		// Not with "@": exec would give the program its path as argv[0].
		rt := runtimeVars(c.refs) && !c.cmd.hasArgv0
		if rt {
			argv = runtimeShellArgv(argv)
		}
		if c.ignoreFailure && key == "ExecStartPre" {
			// slinit fails the start on a failing pre-start-command and
			// has no way to say otherwise; the shell ignores it instead.
			argv = ignoreFailureArgv(argv)
		}
		value, ok := slinitCommandValue(argv)
		if !ok || c.cmd.hasArgv0 && key == "ExecStart" && holdsNewline(argv) {
			// The shell that makes the newline would get the argv[0].
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
				"%s=%s: an argument holds a newline, which a slinit command setting cannot beside \"@\" or a variable the shell sets itself — command dropped", key, val)})
			continue
		}
		// slinit's "+" for the commands that take it: systemd's "+",
		// and "!" on a start hook, which systemd runs as root, as
		// slinit runs a "+" one (neither gets a sandbox in slinit).
		priv := c.fullPriv || c.noSetuid && (key == "ExecStartPre" || key == "ExecStartPost")
		if key != "ExecStart" && !priv && strings.HasPrefix(value, "+") {
			// Written as it is, slinit would read the "+" as its
			// prefix and run the command as root.
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
				"%s=%s: the program's path starts with \"+\", which slinit would read as its \"+\" prefix — command dropped", key, val)})
			continue
		}
		warns = append(warns, warnExecVarsRT(key, c.refs, c.bad, rt)...)
		warns = append(warns, execPrefixNotes(key, val, c.execPrefixes)...)
		switch key {
		case "ExecStart":
			// A oneshot may list several, run in turn; slinit runs one
			// command: finishOneshotExecStart folds them for a oneshot,
			// and for anything else the last is kept, so that an empty
			// ExecStart= followed by a new one replaces it as in systemd.
			// ExecStart= takes no "+" in slinit (priv is for the hooks).
			cfg.commandAll = append(cfg.commandAll, foldCmd{argv: c.cmd.argv, ignore: c.ignoreFailure, value: value, argv0: c.cmd.hasArgv0, shellSet: refsShellSet(c.refs)})
			cfg.command, cfg.argv0 = value, ""
			if c.cmd.hasArgv0 {
				if v, why, ok := slinitArgv0Value(c.cmd.argv0); ok {
					cfg.argv0 = v
				} else {
					warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
						"%s=%s: argv[0] %q dropped — %s; the program gets its path as argv[0]", key, val, c.cmd.argv0, why)})
				}
			}
			cfg.commandIgnoreFailure, cfg.commandArgv = c.ignoreFailure, argv
		case "ExecStop":
			warns = append(warns, warnArgv0(key, c.cmd.argv0)...)
			// slinit has no $MAINPID: it would expand to nothing. The
			// usual `kill -s SIG $MAINPID` is what term-signal does; any
			// other use cannot act on the right process. With ":" it is
			// no variable but text.
			if slices.Contains(c.refs, "$MAINPID") || slices.Contains(c.refs, "${MAINPID}") {
				if sig, ok := killMainPID(argv); ok {
					// Decided once KillSignal=, which may follow, is known.
					cfg.stopSignal, cfg.stopLine, cfg.stopNoted = sig, val, false
				} else {
					warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
						"ExecStop=%s uses $MAINPID, which slinit does not provide — dropped; slinit stops the service with its term-signal", val)})
				}
				continue
			}
			if cfg.stopSignal != "" && !cfg.stopNoted {
				// A command after the kill, whether it is the first line
				// or in the middle: systemd sends the signal before it.
				cfg.stopNoted = true
				warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf(
					"ExecStop=%s comes before ExecStop=%s: systemd sends it first, slinit sends its term-signal "+
						"after the stop-command", cfg.stopLine, val)})
			}
			// Several run in turn from one shell (foldStartHooks, once
			// the unit is read), as systemd runs them.
			cfg.stopAll = append(cfg.stopAll, foldCmd{argv: c.cmd.argv, ignore: c.ignoreFailure, priv: priv, value: value,
				argv0: c.cmd.hasArgv0, shellSet: refsShellSet(c.refs)})
			if len(cfg.stopAll) == 1 {
				cfg.stopCommand, cfg.stopPriv = value, priv
			}
		case "ExecStartPre", "ExecStartPost":
			n, cur, privp, setting := preN, &cfg.preStart, &cfg.preStartPriv, "pre-start-command"
			if key == "ExecStartPost" {
				n, cur, privp, setting = postN, &cfg.postStart, &cfg.postStartPriv, "post-start-command"
			}
			all := &cfg.preStartAll
			if key == "ExecStartPost" {
				all = &cfg.postStartAll
			}
			*all = append(*all, foldCmd{argv: c.cmd.argv, ignore: c.ignoreFailure, priv: priv, plus: c.fullPriv, value: value, argv0: c.cmd.hasArgv0, shellSet: refsShellSet(c.refs)})
			*n++
			if *n > 1 {
				// Folded into one shell command once the unit is read
				// (foldStartHooks), or warned about there.
				_ = setting
				continue
			}
			*cur, *privp = value, priv
			warns = append(warns, warnArgv0(key, c.cmd.argv0)...)
		}
	}
	return warns
}

// kernelRelease is uname -r, for the %v specifier.
func kernelRelease() string {
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		return ""
	}
	return unix.ByteSliceToString(u.Release[:])
}

// mapEnvironment maps an Environment= line onto environment: systemd's
// quoted KEY=VALUE words, written back quoted for slinit's splitting,
// which removes a backslash before any character, and expands nothing.
func mapEnvironment(cfg *SystemdConfig, key, val string) []SystemdWarning {
	if strings.TrimSpace(val) == "" {
		cfg.dropMapped("environment")
		return nil
	}
	var warns []SystemdWarning
	var words []string
	rest := val
	for {
		w, r, found, err := extractSystemdWord(rest, true)
		if err != nil {
			// The assignments before it stay, as in systemd.
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s=%s: %v — ignored from there on, as systemd ignores it", key, val, err)})
			break
		}
		if !found {
			break
		}
		rest = r
		// Each word's specifiers, once unquoted (unit_env_printf).
		var sw []SystemdWarning
		w, sw = expandSpecifiers(cfg, key, w)
		warns = append(warns, sw...)
		k, _, ok := strings.Cut(w, "=")
		if !ok || !validEnvName(k) {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %q is not KEY=VALUE — ignored, as systemd ignores it", key, w)})
			continue
		}
		if strings.Contains(w, "\n") {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %q holds a newline, which a slinit setting cannot — ignored", key, k)})
			continue
		}
		// splitCommand splits at every blank of Unicode, systemd at ASCII's.
		if strings.ContainsAny(w, "\"'\\") || strings.ContainsFunc(w, unicode.IsSpace) {
			w = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(w) + `"`
		}
		words = append(words, w)
	}
	if len(words) > 0 {
		cfg.appendMapped("environment", strings.Join(words, " "))
	}
	return warns
}

// shellWord writes w, a command word in slinit's $ syntax (sdEnvWord),
// as a shell word that expands its variables when the shell runs, as
// systemd does when it runs the command: a lone $NAME unquoted, so it
// is split into words and vanishes when empty; ${NAME} inside double
// quotes, one argument whatever its value; "$$", a literal $, as \$. A
// word with no $ is single-quoted.
func shellWord(w string) string {
	if !strings.Contains(w, "$") {
		return shellQuote(w) // openrc_confd.go
	}
	if loneVarRe().MatchString(w) {
		return w
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(w); i++ {
		switch c := w[i]; {
		case c == '$' && i+1 < len(w) && w[i+1] == '$':
			b.WriteString(`\$`)
			i++
		case c == '\\' || c == '"' || c == '`':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// shellScript joins the words of a command (shellWord each) and makes
// the result a slinit command word: every $ doubled, so slinit leaves
// it to the shell.
func shellScript(argv []string) string {
	words := make([]string, len(argv))
	for i, w := range argv {
		words[i] = shellWord(w)
	}
	return strings.Join(words, " ")
}

// runtimeShellArgv runs argv through /bin/sh -c "exec ...", so that its
// $VAR and ${VAR} are expanded from the service's environment when it
// runs, the environment setting and the env-file included, as systemd
// expands them from the unit's. exec keeps the process the program: a
// main process stays the one slinit supervises.
//
// "set -f" first: systemd never globs a value it splits, and the shell
// would ("*" became the directory's files). One difference stays: the
// shell splits a value on blanks without removing quotes in it, where
// systemd unquotes ("-o 'a b'" is two words there, three here).
func runtimeShellArgv(argv []string) []string {
	return []string{"/bin/sh", "-c", strings.ReplaceAll("set -f; exec "+shellScript(argv), "$", "$$")}
}

// shSetVars are variables the shell sets itself, whose value there is
// not the environment's: $PPID would be slinit's pid, $PWD the
// directory, $_ the last argument. A command naming one keeps load-time
// expansion, with its warning.
var shSetVars = map[string]bool{
	"PPID": true, "PWD": true, "OLDPWD": true, "_": true, "IFS": true, "LINENO": true,
	"OPTIND": true, "OPTARG": true, "PS1": true, "PS2": true, "PS4": true, "RANDOM": true,
	"SECONDS": true, "SHLVL": true, "HOSTNAME": true, "BASH": true, "UID": true, "EUID": true,
}

// runtimeVars reports whether a command's variables are to be expanded
// at run time: it has some, and no $MAINPID, which slinit handles on its
// own (term-signal, reload-signal) or drops.
func runtimeVars(refs []string) bool {
	for _, r := range refs {
		if r == "$MAINPID" || r == "${MAINPID}" {
			return false
		}
	}
	return len(refs) > 0 && !refsShellSet(refs)
}

// refsShellSet reports whether refs name a variable the shell sets
// itself (shSetVars).
func refsShellSet(refs []string) bool {
	for _, r := range refs {
		if shSetVars[strings.Trim(r, "${}")] {
			return true
		}
	}
	return false
}

// loneVarRe matches a word that is one unbraced $VAR, nothing else.
var loneVarRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^\$[A-Za-z_][A-Za-z0-9_]*$`) })

// foldCmd is one ExecStartPre= / ExecStartPost= line.
type foldCmd struct {
	argv     []string // in slinit's $ syntax, as parseExecLine gives it
	ignore   bool     // the "-" prefix
	priv     bool     // slinit's "+"
	plus     bool     // systemd's "+": no user and no sandbox either
	argv0    bool     // the "@" prefix: argv[0] other than the path
	shellSet bool     // it names a variable the shell sets itself (shSetVars)
	value    string   // the line as one slinit command, for a warning
}

// foldStartHooks gives several ExecStartPre= (or ExecStartPost=) lines
// to slinit's one pre-start-command (post-start-command) as a shell
// running them in turn, as systemd runs them: each must succeed for the
// next to run, unless it has the "-" prefix. sshd's key generation and
// config test, postfix's five steps, mariadb's preparation all used to
// lose every line but the first. Lines that differ in "+" cannot share
// one command, and keep the first with a warning, as before.
func foldStartHooks(key, setting string, all []foldCmd, cur *string, priv *bool) []SystemdWarning {
	warns, _ := foldHooks(key, setting, all, cur, priv, false)
	return warns
}

// foldHooks is foldStartHooks, keeping the last line instead of the
// first when the lines cannot be folded if keepLast, and telling
// whether they were folded.
func foldHooks(key, setting string, all []foldCmd, cur *string, priv *bool, keepLast bool) ([]SystemdWarning, bool) {
	if len(all) < 2 {
		return nil, false
	}
	// keep sets the one line kept and says which, and lists the rest.
	keep := func() (string, string) {
		which, k, rest := "first", all[0], all[1:]
		if keepLast {
			which, k, rest = "last", all[len(all)-1], all[:len(all)-1]
		}
		*cur, *priv = k.value, k.priv
		var dropped []string
		for _, d := range rest {
			dropped = append(dropped, d.value)
		}
		return which, strings.Join(dropped, "; ")
	}
	for _, c := range all {
		if c.shellSet {
			// The shell would read its own value, not the
			// environment's; load-time expansion is one command's.
			which, dropped := keep()
			return []SystemdWarning{{"WARN", fmt.Sprintf(
				"multiple %s= — %q names a variable the shell sets itself, so they cannot run in turn from one "+
					"shell; slinit takes one %s, keeping the %s (dropped: %q)", key, c.value, setting, which, dropped)}}, false
		}
	}
	var warns []SystemdWarning
	for _, c := range all {
		if c.argv0 {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
				"%s=%s: run in turn from one shell, the program gets its path as argv[0], not the name \"@\" gives", key, c.value)})
		}
	}
	for _, c := range all[1:] {
		if c.priv != all[0].priv {
			which, dropped := keep()
			return []SystemdWarning{{"WARN", fmt.Sprintf(
				"multiple %s= with and without \"+\" — slinit takes one %s, keeping the %s (dropped: %q)",
				key, setting, which, dropped)}}, false
		}
	}
	var script []string
	for _, c := range all {
		words := make([]string, len(c.argv))
		for i, w := range c.argv {
			// Expanded by the shell when it runs (shellWord): a lone
			// $VAR split into words and gone when empty (quoted, sshd -t
			// got an empty argument), ${VAR} one argument.
			words[i] = shellWord(w)
		}
		step := strings.Join(words, " ")
		if c.ignore {
			step = "{ " + step + " || :; }"
		}
		script = append(script, step)
	}
	v, ok := slinitCommandValue([]string{"/bin/sh", "-c", strings.ReplaceAll("set -f; "+strings.Join(script, " && "), "$", "$$")})
	if !ok {
		which, _ := keep()
		return []SystemdWarning{{"WARN", fmt.Sprintf("multiple %s= — an argument holds a newline; keeping the %s", key, which)}}, false
	}
	*cur, *priv = v, all[0].priv
	return append(warns, SystemdWarning{"NOTE", fmt.Sprintf("%d %s= lines run in turn from one %s (a shell), as systemd runs them",
		len(all), key, setting)}), true
}

// foldHooksIntoCommand runs the ExecStartPre= and ExecStartPost= lines
// of a Type=oneshot or Type=forking unit from its command. slinit runs
// pre-start-command and post-start-command for type = process only; on
// a scripted or bgprocess service the loader ignores them, so nfs-server
// started without its `exportfs -r` and the plymouth units without their
// message. The command of both types is one that runs and ends, which is
// when systemd runs the ExecStartPost= lines of such a unit
// (service_enter_start_post, after the oneshot's last ExecStart= or the
// forking command's exit), so one shell running pre, start, post in turn
// keeps systemd's order, and its rule that a failing step without "-"
// fails the start. folded: the command now holds the steps.
//
// Each step is judged as systemd judges it (is_clean_exit with the
// unit's SuccessExitStatus=, which applies to the control processes
// too): with a success list the shell compares every status with it
// instead of chaining with &&, which stopped at ExecStartPre= exiting 7
// under SuccessExitStatus=7 and reported the service started with its
// ExecStart= never run. A oneshot's shell ends with the status of the
// last ExecStart=, as systemd reports it.
//
// A hook step one shell cannot run as the unit asks is left out on its
// own, with a warning naming it, and the others run: "+" or "!" where
// the unit sets a user, "+" where it is sandboxed (the command runs as
// that user, in that sandbox; without either the prefix changes
// nothing and the step stays), $MAINPID, a variable the shell sets
// itself. dropped: the hooks are dealt with
// here and must not be written as settings slinit ignores.
func (cfg *SystemdConfig) foldHooksIntoCommand() (warns []SystemdWarning, folded, dropped bool) {
	if cfg.svcType != "scripted" && cfg.svcType != "bgprocess" {
		return nil, false, false
	}
	success := cfg.successStatuses()
	nHooks := len(cfg.preStartAll) + len(cfg.postStartAll)
	if nHooks == 0 && (cfg.svcType != "scripted" || len(cfg.commandAll) < 2 || len(success) == 0) {
		// No hooks; several ExecStart= of a oneshot with no success
		// list are folded by the caller, as they were.
		return nil, false, false
	}
	cfg.preStart, cfg.preStartPriv, cfg.postStart, cfg.postStartPriv = "", false, "", false
	hasUser := cfg.runAs != "" || cfg.mappedOn("dynamic-user") || len(cfg.supGroups) > 0
	sandboxed := cfg.sandboxed()
	unfit := func(c foldCmd, hook bool) string {
		switch {
		case hook && c.priv && hasUser:
			return `it has "+" or "!" and the unit sets a user, as which the command would run it`
		case hook && c.plus && sandboxed:
			return `it has "+" and the unit is sandboxed; the command would run it inside the sandbox`
		case strings.Contains(c.value, "MAINPID"):
			return "it uses $MAINPID, which slinit does not provide"
		case c.shellSet:
			return "it names a variable the shell that runs the steps sets itself"
		}
		return ""
	}
	starts := cfg.commandAll
	if cfg.svcType == "bgprocess" && len(starts) > 1 {
		// Only a oneshot may have several; the last is the one kept.
		starts = starts[len(starts)-1:]
	}
	type step struct {
		c     foldCmd
		key   string
		start bool
	}
	var steps []step
	var nPre, nPost int
	startsFit := len(starts) > 0
	for _, c := range starts {
		startsFit = startsFit && unfit(c, false) == ""
	}
	addHooks := func(key string, all []foldCmd, n *int) {
		for _, c := range all {
			why := unfit(c, true)
			if why == "" && !startsFit {
				why = "the unit's ExecStart= cannot run from a shell (or there is none) for the step to run beside"
			}
			if why == "" {
				steps = append(steps, step{c: c, key: key})
				*n++
				continue
			}
			msg := fmt.Sprintf("%s=%s dropped: slinit has no start hooks for type = %s, and the step cannot "+
				"run from the command: %s", key, c.value, cfg.svcType, why)
			if key == "ExecStartPre" {
				msg += " — the service STARTS WITHOUT THIS SETUP STEP; run it from a script the command calls"
			} else {
				msg += " — the other steps run; run this one from a script if it matters"
			}
			warns = append(warns, SystemdWarning{"WARN", msg})
		}
	}
	addHooks("ExecStartPre", cfg.preStartAll, &nPre)
	if startsFit {
		for _, c := range starts {
			steps = append(steps, step{c: c, key: "ExecStart", start: true})
		}
	}
	addHooks("ExecStartPost", cfg.postStartAll, &nPost)
	if !startsFit || len(steps) < 2 {
		// Nothing to fold: the command stays as it is.
		return warns, false, true
	}
	for _, st := range steps {
		if st.c.argv0 {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
				"%s=%s: run in turn from one shell, the program gets its path as argv[0], not the name \"@\" gives", st.key, st.c.value)})
		}
	}
	var script []string
	for _, st := range steps {
		words := make([]string, len(st.c.argv))
		for i, w := range st.c.argv {
			words[i] = shellWord(w)
		}
		run := strings.Join(words, " ")
		switch {
		case len(success) == 0 && st.c.ignore:
			run = "{ " + run + " || :; }"
		case len(success) == 0:
		case st.start && st.c.ignore:
			run += "; r=$?; if ok $r; then m=$r; else m=0; fi"
		case st.start:
			run += "; r=$?; ok $r || exit $r; m=$r"
		case st.c.ignore:
		default:
			run += "; r=$?; ok $r || exit $r"
		}
		script = append(script, run)
	}
	text := "set -f; " + strings.Join(script, " && ")
	if len(success) > 0 {
		end := "exit $m"
		if cfg.svcType == "bgprocess" {
			// The launcher's status is not the service's.
			end = "exit 0"
		}
		text = "set -f; ok() { case $1 in 0|" + strings.Join(success, "|") + ") return 0;; esac; return 1; }; m=0; " +
			strings.Join(script, "; ") + "; " + end
	}
	command, ok := slinitCommandValue([]string{"/bin/sh", "-c", strings.ReplaceAll(text, "$", "$$")})
	if !ok {
		return append(warns, SystemdWarning{"WARN", "ExecStartPre=/ExecStartPost= dropped: the steps could not be " +
			"written as one command — the service starts without them"}), false, true
	}
	cfg.command, cfg.argv0 = command, ""
	cfg.commandIgnoreFailure, cfg.commandArgv = false, nil
	note := fmt.Sprintf("%d ExecStartPre= and %d ExecStartPost= line(s) run from the command, before and after the "+
		"%d ExecStart= line(s), in one shell: slinit has no start hooks for type = %s; as in systemd a failing step "+
		"without \"-\" fails the start", nPre, nPost, len(starts), cfg.svcType)
	if len(success) > 0 {
		note += "; each step's exit status is judged by SuccessExitStatus= as systemd judges it (a signal it names " +
			"is seen as the status 128+n the shell gives, which a program exiting with that very code shares)"
	}
	if cfg.startTimeoutSet {
		note += "; the steps share one start-timeout, where systemd gives each its own TimeoutStartSec="
	}
	if cfg.svcType == "bgprocess" && nPost > 0 {
		note += "; when an ExecStartPost= step fails, the daemon the command has started by then is left to " +
			"slinit's handling of a failed bgprocess start, where systemd stops the unit"
	}
	return append(warns, SystemdWarning{"NOTE", note}), true, false
}

// successStatuses are the exit statuses SuccessExitStatus= adds to 0,
// as a shell sees them: the codes, and 128+n for a signal.
func (cfg *SystemdConfig) successStatuses() []string {
	var out []string
	for _, w := range lcStateOf(cfg).success {
		if n, err := strconv.Atoi(w); err == nil {
			w = strconv.Itoa(n)
		} else if sig := unix.SignalNum(w); sig != 0 {
			w = strconv.Itoa(128 + int(sig))
		} else {
			continue
		}
		if w != "0" && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// mappedOn reports whether the unit set the slinit boolean key.
func (cfg *SystemdConfig) mappedOn(key string) bool {
	v, ok := cfg.hasMapped(key)
	return ok && v != "no" && v != "false"
}

// sandboxed reports whether the unit confines its processes in a way
// systemd's "+" prefix lifts: a root directory, namespaces, path and
// device rules, capability and syscall limits.
func (cfg *SystemdConfig) sandboxed() bool {
	// Read from the text a load reads, whichever field of cfg a setting
	// is kept in until then (the mapped pairs, the options, the
	// namespaces, the capability sets, ...).
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	for _, line := range strings.Split(buf.String(), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if value == "no" || value == "false" {
			continue
		}
		if key == "options" {
			if slices.Contains(strings.Fields(value), "no-new-privs") {
				return true
			}
			continue
		}
		for _, p := range sandboxKeyPrefixes {
			if strings.HasPrefix(key, p) {
				return true
			}
		}
	}
	return false
}

// sandboxKeyPrefixes are the settings that confine the service's
// process and that a "+" command is run without (what
// process.ExecParams.FullyPrivileged clears), by the start of their
// name. TestSandboxedCoversWhatPlusLifts walks every systemd directive
// and fails for one that confines the process and is not seen here.
var sandboxKeyPrefixes = []string{"protect-", "private-", "restrict-", "system-call-", "capabilit", "read-only-paths",
	"read-write-paths", "inaccessible-paths", "no-exec-paths", "exec-paths", "bind-", "temporary-", "tmpfs",
	"memory-deny-write-execute", "lock-personality", "personality", "device-", "ip-address-", "socket-bind-", "root-",
	"chroot", "mount-", "namespace-", "apparmor", "selinux", "smack", "securebits", "keyring-mode", "proc-subset",
	"network-namespace", "ipc-namespace", "remove-ipc", "io-uring-"}

// finishPulledInBefore maps a unit that pulls another in and orders
// itself before it (auditd: Wants=audit-rules.service with
// Before=audit-rules.service): systemd starts both, this unit first.
// waits-for: and depends-on: start the other one first, so with before:
// on the same service they are a loop. Wants= is a wants: there, which
// waits for nothing. Requires= and BindsTo= are one too (iscsiuio:
// Requires=iscsid.service, Before=iscsid.service): the failure of a unit
// ordered after this one comes too late to fail its start, in systemd as
// well; that a stop of it stops this one is stop-propagated-from:.
func finishPulledInBefore(cfg *SystemdConfig) []SystemdWarning {
	var warns []SystemdWarning
	take := func(list *[]string, name string) bool {
		n := len(*list)
		*list = slices.DeleteFunc(*list, func(s string) bool { return s == name })
		return len(*list) < n
	}
	for _, b := range cfg.before {
		if slices.Contains(cfg.after, b) {
			continue // both orders at once: the loop is the unit's own
		}
		hard, soft := take(&cfg.depends, b), take(&cfg.waitsFor, b)
		switch {
		case hard:
			if !slices.Contains(cfg.stopFrom, b) {
				cfg.stopFrom = append(cfg.stopFrom, b)
			}
			warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf(
				"Requires=/BindsTo=%s with Before=%s → wants:, before: and stop-propagated-from: — %s starts after this "+
					"service, which cannot wait for it", b, b, b)})
		case soft:
			warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf(
				"Wants=%s with Before=%s → wants: and before: — %s starts after this service", b, b, b)})
		default:
			continue
		}
		if !slices.Contains(cfg.wants, b) {
			cfg.wants = append(cfg.wants, b)
		}
	}
	return warns
}

// ignoreFailureArgv runs argv through a shell that turns any failure,
// a missing program or a signal included, into success, as systemd's
// "-" prefix does. "$@" passes the words on untouched; like argv, it is
// in slinit's $ syntax, where "$@" needs no doubling: @ starts no
// variable name, and slinit leaves the $ alone.
func ignoreFailureArgv(argv []string) []string {
	return append([]string{"/bin/sh", "-c", `"$@" || :`, "sh"}, argv...)
}

// finishExecStart settles ExecStart= with "-" once the type is known.
// A oneshot's failure fails the start in slinit as in systemd, so the
// command is wrapped to ignore it; a long-running process cannot be
// wrapped without the shell becoming the main process, and its exit
// status keeps the meaning slinit gives it.
func (cfg *SystemdConfig) finishExecStart() []SystemdWarning {
	if !cfg.commandIgnoreFailure {
		return nil
	}
	if cfg.svcType == "scripted" {
		if v, ok := slinitCommandValue(ignoreFailureArgv(cfg.commandArgv)); ok {
			cfg.command = v
			return []SystemdWarning{{"NOTE", `ExecStart= "-": run through /bin/sh -c '"$@" || :' so that its failure is ignored, as in systemd`}}
		}
		return nil
	}
	// A long-running process: systemd takes any end of it for a
	// success (EXEC_COMMAND_IGNORE_FAILURE turns the result into
	// SERVICE_SUCCESS), so restart = on-failure does not restart it and
	// it is not failed; failure-conditions = none says the same.
	cfg.setMapped("failure-conditions", "none")
	return []SystemdWarning{{"NOTE", `ExecStart= "-" → failure-conditions = none: no end of the process is a failure, ` +
		`as systemd ignores its result`}}
}

// execPrefixNotes reports what becomes of an Exec prefix in slinit.
// ":" is carried exactly (the $ are doubled), "-" on ExecStartPre= by
// a shell and on ExecStart= by finishExecStart; "@" is argv0.
func execPrefixNotes(key, val string, p execPrefixes) []SystemdWarning {
	var warns []SystemdWarning
	note := func(level, msg string) {
		warns = append(warns, SystemdWarning{level, fmt.Sprintf("%s=%s: %s", key, val, msg)})
	}
	hook := key == "ExecStartPre" || key == "ExecStartPost"
	if p.ignoreFailure {
		switch key {
		case "ExecStartPre":
			note("NOTE", `"-" — run through /bin/sh -c '"$@" || :' so that its failure is ignored, as in systemd`)
		case "ExecStartPost":
			note("NOTE", `"-" — slinit only logs a failing post-start-command, which is what "-" asks`)
		case "ExecStop":
			note("NOTE", `"-" — a failing stop-command does not fail the stop in slinit, which is what "-" asks`)
		}
	}
	if p.viaShell {
		note("NOTE", `"|" — run with /bin/sh -c; systemd uses the login shell of User=, /bin/sh when it has none`)
	}
	switch {
	case p.impliedPriv && (hook || key == "ExecStop"):
		note("NOTE", `PermissionsStartOnly=yes — written with slinit's "+": run as root, without the service's run-as and sandbox`)
	case p.fullPriv && (hook || key == "ExecStop"):
		note("NOTE", `"+" — carried as slinit's "+": run as root, without the service's run-as and sandbox`)
	case p.fullPriv:
		note("WARN", `"+" (full privileges, no sandbox) not carried: slinit's command takes no "+" and runs with the service's run-as and sandbox`)
	case p.noSetuid && hook:
		note("NOTE", `"!" (sandbox, but no User=/Group=) — written with slinit's "+": the hook runs as root, as in systemd; slinit gives a start hook no sandbox either way`)
	case p.noSetuid:
		note("WARN", `"!" (sandbox, but no User=/Group=) not carried: slinit runs it with the service's run-as`)
	}
	return warns
}

// privPrefix is slinit's "+" prefix for a command that has it.
func privPrefix(priv bool) string {
	if priv {
		return "+"
	}
	return ""
}

// warnArgv0 warns that the argv[0] an @ gave key's command is dropped:
// slinit's command-argv0 applies to the main command of a process or
// bgprocess service only.
func warnArgv0(key, argv0 string) []SystemdWarning {
	if argv0 == "" {
		return nil
	}
	return []SystemdWarning{{"WARN", fmt.Sprintf(
		"%s=@: argv[0] %q dropped — slinit sets argv[0] (command-argv0) only for the main command of a process or bgprocess service", key, argv0)}}
}

// warnExecVars warns about the variables systemd would substitute in
// an Exec line: refs, the $VAR and ${VAR} references left for slinit to
// expand, and bad, those with no valid name. systemd substitutes them
// from Environment= and EnvironmentFile= when it runs the command;
// slinit expands them when the file is loaded, from slinit's own
// environment, so a variable the unit's env-file sets comes out empty.
// Every other $, which systemd keeps as text, is written $$ and needs no
// warning.
// warnExecVarsRT is warnExecVars for a command whose variables are, with
// rt, expanded at run time (runtimeShellArgv): a note, not a warning.
func warnExecVarsRT(key string, refs, bad []string, rt bool) []SystemdWarning {
	if !rt {
		return warnExecVars(key, refs, bad)
	}
	how := `run through /bin/sh -c "exec ..."`
	if key == "ExecCondition" {
		how = "written $$ for the exec-condition's shell"
	}
	warns := []SystemdWarning{{"NOTE", fmt.Sprintf(
		"%s= uses %s — %s so they are expanded from the service's environment "+
			"(environment, env-file) when it runs, as systemd expands them", key, strings.Join(refs, " "), how)}}
	return append(warns, warnExecVars(key, nil, bad)...)
}

func warnExecVars(key string, refs, bad []string) []SystemdWarning {
	var warns []SystemdWarning
	if len(refs) > 0 {
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
			"%s= uses %s — systemd takes these from the unit's environment when it runs the command; "+
				"slinit expands them when the file is loaded, from its own environment, not the env-file, "+
				"so they are likely empty — write the values in, or run the command through a shell script that reads the file",
			key, strings.Join(refs, " "))})
	}
	if len(bad) > 0 {
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
			"%s= uses %s, no valid variable name — systemd expands it to nothing, and drops an argument that is only that; so does the conversion",
			key, strings.Join(bad, " "))})
	}
	return warns
}

// killMainPID recognises `kill [-s SIG | -SIG] $MAINPID` and returns the
// signal it sends (TERM if none is named), which slinit's term-signal
// delivers to the main process the same way.
func killMainPID(f []string) (string, bool) {
	if len(f) < 2 || filepath.Base(f[0]) != "kill" ||
		(f[len(f)-1] != "$MAINPID" && f[len(f)-1] != "${MAINPID}") {
		return "", false
	}
	sig := "TERM"
	switch args := f[1 : len(f)-1]; {
	case len(args) == 0:
	case len(args) == 2 && (args[0] == "-s" || args[0] == "--signal"):
		sig = args[1]
	case len(args) == 1 && strings.HasPrefix(args[0], "-") && len(args[0]) > 1:
		sig = args[0][1:]
	default:
		return "", false
	}
	if _, err := parseSignal(sig); err != nil {
		return "", false
	}
	return sig, true
}

// splitTargets splits a whitespace-separated list of unit names and
// returns the ones that become slinit dependencies, as bare names.
func splitTargets(v string) []string {
	deps, _, _ := splitUnitRefs(v, "")
	return deps
}

// systemdUnitTypes are the unit-name suffixes systemd knows.
var systemdUnitTypes = []string{
	".service", ".socket", ".target", ".device", ".mount", ".automount",
	".swap", ".path", ".timer", ".slice", ".scope",
}

// splitUnitRefs splits a whitespace-separated list of unit names into
// the slinit service names they stand for, the references dropped
// because they name no service, and the ones naming self, the unit
// being converted.
//
// A .service is the service of that name. A .socket is too: X.socket
// activates X.service unless it says otherwise, and slinit has no
// socket units, so Requires=dm-event.socket means the dm-event service
// must run — lvm2-monitor needs it. A name with no unit suffix is kept
// as written, as it always was.
//
// slinit has no target concept at all: targets are systemd's grouping
// and ordering abstraction, and the boot service graph covers the same
// ground natively. Turning network.target into a dependency on a
// service literally called "network" is what the suffix-stripping used
// to do, and it makes almost every real-world unit unloadable — a
// missing dependency is fatal, and After=network.target appears in
// nearly all of them. Dropping the reference and saying so is the only
// honest option; the operator adds depends-on: for a service that
// actually exists on their system.
//
// The other unit types are no different: a .device, .slice, .path or
// .timer is not a service, nor is a .mount, .automount or .swap there is
// no unit of (mountRefs takes the others out first), and sysroot.mount cut
// down to "sysroot" named something else, while an escaped device name
// (dev-virtio\x2dports-...device) is not a valid service name at all,
// so the unit did not load. Neither is a name slinit cannot spell.
//
// A unit's own socket (avahi-daemon.service: Requires=avahi-daemon.socket)
// maps to the unit itself; a service cannot depend on itself, so those
// are returned apart, to be dropped with a note of their own.
func splitUnitRefs(v, self string) (deps, dropped, selfRefs []string) {
	for _, f := range strings.Fields(v) {
		name := f
		for _, suf := range systemdUnitTypes {
			if base, ok := strings.CutSuffix(f, suf); ok {
				name = base
				if suf != ".service" && suf != ".socket" {
					name = ""
				}
				break
			}
		}
		switch {
		case name == "" || ValidateServiceName(name) != nil:
			dropped = append(dropped, f)
		case self != "" && name == self:
			selfRefs = append(selfRefs, f)
		default:
			deps = append(deps, name)
		}
	}
	return deps, dropped, selfRefs
}

// noteDroppedTargets turns dropped references into one note per
// directive, so the ordering that was asked for is visible rather than
// silently gone: refs that name no service, and self, refs that name
// the unit itself.
func noteDroppedTargets(key string, targets, self []string) []SystemdWarning {
	var warns []SystemdWarning
	// systemd does not unquote a unit list (config_parse_unit_deps reads
	// it without EXTRACT_UNQUOTE): After="a.service" names a unit with
	// quotes in its name, which it logs and ignores. Said as that, not as
	// an unsupported unit type.
	var quoted []string
	targets = slices.DeleteFunc(slices.Clone(targets), func(t string) bool {
		if strings.ContainsAny(t, `"'`) {
			quoted = append(quoted, strings.Trim(t, `"'`))
			return true
		}
		return false
	})
	if len(quoted) > 0 {
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
			"%s: %q dropped — a quoted name is no unit name: systemd does not unquote unit lists and ignores it too; write it without the quotes if the dependency is meant",
			key, strings.Join(quoted, " "))})
	}
	if len(targets) > 0 {
		warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf(
			"%s=%s dropped — only .service and .socket units, and .mount, .automount and .swap units that load, become slinit "+
				"dependencies (slinit has no targets or devices as services); add `depends-on:`/`waits-for:` naming a real service if the ordering matters",
			key, strings.Join(targets, " "))})
	}
	if len(self) > 0 {
		warns = append(warns, SystemdWarning{"NOTE", fmt.Sprintf(
			"%s=%s dropped — it names this service itself (a unit's own socket is the service in slinit)",
			key, strings.Join(self, " "))})
	}
	return warns
}

// trimSec strips a trailing "s"/"sec"/"ms" unit — systemd allows
// `5`, `5s`, `5sec`. Slinit's *-delay/*-timeout directives take a
// bare integer number of seconds.
// systemdUnits is parse_time's multiplier table from systemd's
// time-util.c, in its order: suffixes match as prefixes, first hit wins,
// so "min" and "ms" are tried before "m".
var systemdUnits = []struct {
	suffix string
	usec   uint64
}{
	{"seconds", 1e6}, {"second", 1e6}, {"sec", 1e6}, {"s", 1e6},
	{"minutes", 60e6}, {"minute", 60e6}, {"min", 60e6},
	{"months", 2629800e6}, {"month", 2629800e6}, {"M", 2629800e6},
	{"msec", 1e3}, {"ms", 1e3},
	{"m", 60e6},
	{"hours", 3600e6}, {"hour", 3600e6}, {"hr", 3600e6}, {"h", 3600e6},
	{"days", 86400e6}, {"day", 86400e6}, {"d", 86400e6},
	{"weeks", 604800e6}, {"week", 604800e6}, {"w", 604800e6},
	{"years", 31557600e6}, {"year", 31557600e6}, {"y", 31557600e6},
	{"usec", 1}, {"us", 1}, {"μs", 1}, {"µs", 1},
}

// systemdSeconds translates a systemd time span (RestartSec=,
// TimeoutStopSec=) into slinit's plain decimal seconds, following
// systemd's parse_time: a bare number is seconds, and a span is a list
// of numbers with units, "1min 30s" or "5min". This replaced a helper
// that only cut a trailing "sec"/"s"/"ms", so "5min" was copied through
// and rejected, and "500ms" became "500m". "infinity" becomes inf; a
// value that is not a span is passed through for the parser to reject
// by name.
func systemdSeconds(v, inf string) string {
	if s, ok := parseSystemdSeconds(v, inf); ok {
		return s
	}
	return strings.TrimSpace(v)
}

// parseSystemdSeconds is systemdSeconds that reports whether v is a time
// span (or, with inf, "infinity"); an empty v is none, as in parse_sec.
func parseSystemdSeconds(v, inf string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "infinity" && inf != "" {
		return inf, true
	}
	var usec uint64
	p := v
	something := false
	for {
		p = strings.TrimLeft(p, " \t")
		if p == "" {
			break
		}
		i := 0
		p = strings.TrimPrefix(p, "+") // as strtoll does
		for i < len(p) && p[i] >= '0' && p[i] <= '9' {
			i++
		}
		// ".5h" is half an hour: the whole part may be left out.
		whole, err := uint64(0), error(nil)
		if i > 0 {
			whole, err = strconv.ParseUint(p[:i], 10, 64)
		} else if !strings.HasPrefix(p, ".") {
			return v, false
		}
		if err != nil {
			return v, false
		}
		p = p[i:]
		frac := ""
		if strings.HasPrefix(p, ".") {
			j := 1
			for j < len(p) && p[j] >= '0' && p[j] <= '9' {
				j++
			}
			if j == 1 {
				return v, false
			}
			frac, p = p[1:j], p[j:]
		}
		mult := uint64(1e6)
		rest := strings.TrimLeft(p, " \t")
		for _, u := range systemdUnits {
			if strings.HasPrefix(rest, u.suffix) {
				mult, p = u.usec, rest[len(u.suffix):]
				break
			}
		}
		if whole > ^uint64(0)/mult {
			return v, false
		}
		// The sum can wrap where no part does ("18446744073709551615us
		// 2us" was 1us): systemd's parse_time refuses that too.
		part := whole * mult
		for k, m := 0, mult/10; k < len(frac) && m > 0; k, m = k+1, m/10 {
			part += uint64(frac[k]-'0') * m
		}
		if part < whole*mult || usec > ^uint64(0)-part {
			return v, false
		}
		usec += part
		something = true
	}
	if !something {
		return v, false
	}
	s := strconv.FormatUint(usec/1e6, 10)
	if r := usec % 1e6; r != 0 {
		s += strings.TrimRight(fmt.Sprintf(".%06d", r), "0")
	}
	return s, true
}

// setMappedList records a list directive: systemd appends each
// assignment to the list, and an empty one empties it.
func (cfg *SystemdConfig) setMappedList(slinitKey, val string, entries []string) {
	if strings.TrimSpace(trimQuotes(val)) == "" {
		cfg.dropMapped(slinitKey)
		return
	}
	if len(entries) > 0 {
		cfg.mapped = append(cfg.mapped, kvPair{slinitKey, strings.Join(entries, " ")})
	}
}

// resetBinds drops the bind mounts of both kinds if val is empty: to
// systemd BindPaths= and BindReadOnlyPaths= are one list.
func (cfg *SystemdConfig) resetBinds(val string) {
	if strings.TrimSpace(trimQuotes(val)) == "" {
		cfg.dropMapped("bind-paths")
		cfg.dropMapped("bind-read-only-paths")
	}
}

// addServiceDirs adds the words of a RuntimeDirectory= or sibling line to
// the list, as config_parse_exec_directories reads them: quotes group, a
// name already there is not added again, and a name systemd refuses is left
// out with a warning.
func (cfg *SystemdConfig) addServiceDirs(key, val string) []SystemdWarning {
	var warns []SystemdWarning
	warn := func(format string, a ...any) {
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(format, a...)})
	}
	slinitKey := systemdDirNames[key]
	have := map[string]bool{}
	for _, kv := range cfg.mapped {
		if kv.key == slinitKey {
			for _, n := range strings.Fields(kv.value) {
				have[n] = true
			}
		}
	}
	for rest := val; ; {
		word, next, found, w, err := extractSystemdWordAndWarn(key, rest)
		warns = append(warns, w...)
		if err != nil || found && word == "" {
			// What came before on the line stays.
			warn("%s=%s: invalid syntax from %q on — ignored, as systemd ignores it", key, val, rest)
			return warns
		}
		if !found {
			return warns
		}
		rest = next
		// NAME:ALIAS asks systemd for a symlink ALIAS to NAME beside the
		// directory (NAME:ALIAS:ro and NAME::ro carry flags). slinit
		// makes directories only and takes the token whole, so the
		// directory is called "NAME:ALIAS". Said rather than changed:
		// a unit already loaded this way keeps its data there.
		name, _, alias := strings.Cut(word, ":")
		switch {
		case filepath.IsAbs(name) || slices.Contains(strings.Split(name, "/"), ".."):
			warn("%s=%s: %q is not a normalized relative path — ignored, as systemd ignores it", key, val, name)
			continue
		case strings.ContainsFunc(word, unicode.IsSpace):
			warn("%s=%s: slinit has no directory name with a blank in it, as %q has — not applied", key, val, word)
			continue
		case alias:
			warn("%s=%s: slinit makes one directory named %q, not systemd's directory %q with an alias symlink or flags; write %s=%s",
				key, word, word, name, key, name)
		}
		// path_simplify: "./a///./b/." is a/b. slinit refuses a "." in the
		// name, and the unit with it.
		if c := filepath.Clean(name); name != "" && c != name && c != "." {
			word = c + word[len(name):]
		}
		if word = literalDollars(word); !have[word] {
			have[word] = true
			cfg.appendMapped(slinitKey, word)
		}
	}
}

// systemdPath checks one path from a sandbox directive and strips its
// "-" prefix (ignore the path if it does not exist). ok is false, with a
// warning, for a form slinit has no equivalent of: "+" (relative to
// RootDirectory=), a specifier (%h), an escape or a variable, a relative
// path or one with "..". With keepDash the prefix stays on the path
// returned, for a setting that knows it.
func systemdPath(key, p string, keepDash bool) (path string, ok bool, warns []SystemdWarning) {
	path = p
	ignore := false
	for strings.HasPrefix(path, "-") || strings.HasPrefix(path, "+") {
		if path[0] == '+' {
			return "", false, []SystemdWarning{{"WARN", fmt.Sprintf("%s: %q is relative to RootDirectory=, which slinit cannot express — not applied", key, p)}}
		}
		ignore = true
		path = path[1:]
	}
	if !filepath.IsAbs(path) || strings.ContainsAny(path, "%\\$") || strings.ContainsFunc(path, unicode.IsSpace) ||
		strings.Contains("/"+path+"/", "/../") {
		return "", false, []SystemdWarning{{"WARN", fmt.Sprintf("%s: %q cannot be expressed in slinit — not applied", key, p)}}
	}
	if ignore && keepDash {
		path = "-" + path
	}
	return path, true, nil
}

// systemdPathWords splits a list of paths as systemd does
// (extract_first_word with EXTRACT_UNQUOTE): quotes group, so a word can
// hold a blank. A backslash stays in the word, for systemdPath to refuse.
// What follows a quote that is not closed is left out, as in systemd.
func systemdPathWords(key, val string) (words []string, warns []SystemdWarning) {
	var b strings.Builder
	var quote rune
	in, escaped := false, false
	for _, r := range val {
		switch {
		case escaped:
			escaped = false
			b.WriteRune(r)
		case r == '\\':
			in, escaped = true, true
			b.WriteRune(r)
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '"' || r == '\''):
			in, quote = true, r
		case quote == 0 && strings.ContainsRune(" \t\n\r", r):
			if in {
				words = append(words, b.String())
			}
			b.Reset()
			in = false
		default:
			in = true
			b.WriteRune(r)
		}
	}
	if quote != 0 {
		return words, []SystemdWarning{{"WARN", fmt.Sprintf("%s=%s: a quote is not closed — the rest of the line is ignored, as systemd ignores it", key, val)}}
	}
	if in {
		words = append(words, b.String())
	}
	return words, nil
}

// systemdPaths maps a ReadOnlyPaths=-style list.
func systemdPaths(key, val string, keepDash bool) ([]string, []SystemdWarning) {
	var out []string
	words, warns := systemdPathWords(key, val)
	for _, word := range words {
		p, ok, w := systemdPath(key, word, keepDash)
		warns = append(warns, w...)
		if ok {
			out = append(out, p)
		}
	}
	return out, warns
}

// systemdBindPaths maps BindReadOnlyPaths= entries, "[-]src[:dst[:opts]]",
// to slinit's "[-]src:dst". slinit binds recursively, which is systemd's
// rbind (the default); norbind has no slinit form.
func systemdBindPaths(key, val string) ([]string, []SystemdWarning) {
	var out []string
	words, warns := systemdPathWords(key, val)
	for _, word := range words {
		parts := strings.Split(word, ":")
		if len(parts) > 3 || (len(parts) == 3 && parts[2] != "rbind") {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: %q — slinit binds recursively only — not applied", key, word)})
			continue
		}
		src, ok, w := systemdPath(key, parts[0], true)
		warns = append(warns, w...)
		if !ok {
			continue
		}
		dst := strings.TrimPrefix(src, "-")
		if len(parts) > 1 {
			if dst, ok, w = systemdPath(key, parts[1], false); !ok {
				warns = append(warns, w...)
				continue
			}
		}
		out = append(out, src+":"+dst)
	}
	return out, warns
}

// tmpfsMountFlags are TemporaryFileSystem= options that are mount flags
// rather than tmpfs options; slinit-runner applies them as flags.
// slinit's tmpfs is always nosuid and nodev.
var tmpfsMountFlags = map[string]bool{
	"nosuid": true, "suid": true, "nodev": true, "dev": true,
	"noexec": true, "exec": true, "nosymfollow": true, "symfollow": true,
	"atime": true, "noatime": true, "diratime": true, "nodiratime": true,
	"relatime": true, "norelatime": true, "strictatime": true, "nostrictatime": true,
}

// systemdTmpfs maps TemporaryFileSystem= entries, "path[:options]". The
// mount flags pass through (slinit-runner applies them as flags; suid and
// dev are dropped, the tmpfs being nosuid,nodev), and systemd's default
// mode=0755 is made explicit: a tmpfs's own default is 1777.
func systemdTmpfs(key, val string) ([]string, []SystemdWarning) {
	var out []string
	words, warns := systemdPathWords(key, val)
	for _, word := range words {
		p, opts, _ := strings.Cut(word, ":")
		path, ok, w := systemdPath(key, p, false)
		warns = append(warns, w...)
		if !ok {
			continue
		}
		var keep []string
		mode := false
		for _, o := range strings.Split(opts, ",") {
			switch {
			case o == "":
			case o == "suid" || o == "dev":
				// slinit's tmpfs is always nosuid and nodev.
			case tmpfsMountFlags[o]:
				keep = append(keep, o) // the runner applies it as a mount flag
			default:
				mode = mode || strings.HasPrefix(o, "mode=")
				keep = append(keep, o)
			}
		}
		if !mode {
			keep = append(keep, "mode=0755")
		}
		out = append(out, path+":"+strings.Join(keep, ","))
	}
	return out, warns
}

// allCaps is every capability slinit knows, the bounding set systemd
// starts from.
const allCaps = uint64(1)<<(process.CapCheckpointRestore+1) - 1

// sdCapability is capability_from_name: a number as C writes them, or a name
// with its CAP_, in any case. slinit's own settings take a name without it,
// which systemd ignores: here it would allow what the unit does not get there.
// In a deny-list it may only take more away, and is taken as before.
func sdCapability(word string, deny bool) (uintptr, bool) {
	if n, ok := service.SystemdAtou(word); ok {
		return uintptr(n), n <= uint32(process.CapCheckpointRestore)
	}
	if !deny && (len(word) < 4 || !strings.EqualFold(word[:4], "CAP_") || strings.Contains(word, ",")) {
		return 0, false
	}
	n, err := process.ParseCapabilities(word)
	if err != nil || len(n) != 1 {
		return 0, false
	}
	return n[0], true
}

// capFold is a systemd capability set built up over its assignments.
type capFold struct {
	set  bool
	mask uint64
}

// apply folds one assignment in as systemd's parse_capability_set does:
// the first one (or one after the set was emptied) replaces initial, a
// later one adds to it, or with ~ takes away; an empty one empties it.
// An unknown name is ignored, as systemd ignores it.
func (c *capFold) apply(key, val string, initial uint64) []SystemdWarning {
	if !c.set {
		c.set, c.mask = true, initial
	}
	v := strings.TrimSpace(trimQuotes(val))
	if v == "" {
		c.mask = 0
		return nil
	}
	invert := strings.HasPrefix(v, "~")
	var parsed uint64
	var warns []SystemdWarning
	for _, word := range strings.Fields(strings.TrimPrefix(v, "~")) {
		n, ok := sdCapability(trimQuotes(word), invert)
		if !ok {
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("%s: unknown capability %q ignored", key, word)})
			continue
		}
		parsed |= 1 << n
	}
	switch {
	case parsed == 0 || c.mask == initial:
		c.mask = parsed
		if invert {
			c.mask = allCaps &^ parsed
		}
	case invert:
		c.mask &^= parsed
	default:
		c.mask |= parsed
	}
	return warns
}

// nsFold is RestrictNamespaces= as systemd's config_parse_namespace_flags
// folds it: the namespace types still allowed, or initial (no line yet,
// or an empty one reset it), which restricts nothing. A boolean replaces
// what came before; the first list sets the allowed types (~: every
// other type), a later one adds to them (~: takes away).
type nsFold struct {
	set, touched bool
	allow        uint32
}

func (n *nsFold) apply(val string) []SystemdWarning {
	n.set = true
	v := strings.TrimSpace(trimQuotes(val))
	if v == "" {
		n.touched, n.allow = false, 0
		return nil
	}
	if b, err := systemdBool(v); err == nil {
		n.touched, n.allow = true, 0
		if !b {
			n.allow = seccomp.NamespaceFlagsAll
		}
		return nil
	}
	rest, invert := strings.CutPrefix(v, "~")
	var f uint32
	if strings.TrimSpace(rest) != "" {
		var err error
		if f, err = seccomp.ParseNamespaceTypes(rest); err != nil {
			// systemd ignores the line; any list used to refuse every
			// type, and an unreadable one still does.
			n.touched, n.allow = true, 0
			return []SystemdWarning{{"WARN", fmt.Sprintf("RestrictNamespaces=%s: %v; every type is refused, "+
				"where systemd would ignore the line", val, err)}}
		}
	}
	switch {
	case !n.touched && invert:
		n.allow = seccomp.NamespaceFlagsAll &^ f
	case !n.touched:
		n.allow = f
	case invert:
		n.allow &^= f
	default:
		n.allow |= f
	}
	n.touched = true
	return nil
}

// value is the restrict-namespaces value: no, yes (no type allowed), or
// the allowed types.
func (n nsFold) value() string {
	switch a := n.allow & seccomp.NamespaceFlagsAll; {
	case !n.touched || a == seccomp.NamespaceFlagsAll:
		return "no"
	case a == 0:
		return "yes"
	default:
		return seccomp.NamespaceTypeNames(a)
	}
}

// syscallLine is one SystemCallFilter= assignment.
type syscallLine struct {
	invert bool
	items  []string
}

// mergeSyscallFilter turns a unit's SystemCallFilter= lines into one
// system-call-filter value, as systemd's config_parse_syscall_filter
// merges them: the first line says allow-list or (with ~) deny-list, a
// later line of the same kind adds to it, one of the other kind takes
// away. Lines of one kind join as they are. Mixed ones — the common
//
//	SystemCallFilter=@system-service
//	SystemCallFilter=~@privileged @resources
//
// — have no slinit form with groups (slinit takes ~ on the first item
// only), so the groups are expanded and the resulting set listed by
// name. uname:EPERM, a call taken away with an errno of its own, is the
// same item in slinit; on a line that allows, systemd ignores it, and so
// it is left out. An allow-list always admits @default in slinit, so what
// a later line takes out of that is listed with refusal, the action of
// every other refused call (SystemCallErrorNumber=).
func mergeSyscallFilter(lines []syscallLine, refusal string) (value string, warns []SystemdWarning, err error) {
	allow := !lines[0].invert
	mixed := false
	var all []string
	for i, l := range lines {
		mixed = mixed || l.invert == allow
		if !l.invert {
			var kept []string
			for _, item := range l.items {
				if strings.Contains(item, ":") {
					warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf(
						"SystemCallFilter=%s: a call that is allowed takes no error number — ignored, as systemd does", item)})
					continue
				}
				kept = append(kept, item)
			}
			lines[i].items = kept
			l.items = kept
		}
		all = append(all, l.items...)
	}
	if !mixed {
		switch {
		case !allow:
			return "~" + strings.Join(all, " "), warns, nil
		case len(all) == 0:
			return "@default", warns, nil // the list is there, and names nothing
		}
		return strings.Join(all, " "), warns, nil
	}
	expand := func(name string) []string {
		if names, ok := seccomp.ExpandGroup(name); ok {
			return names
		}
		return []string{name}
	}
	if refusal == "" {
		refusal = "kill"
	}
	set := map[string]string{} // syscall -> its item in the list
	inDefault := map[string]bool{}
	if allow {
		for _, n := range expand("@default") {
			set[n], inDefault[n] = n, true
		}
	}
	for _, l := range lines {
		for _, item := range l.items {
			name, _, own, err := seccomp.SplitItemAction(item)
			if err != nil {
				return "", nil, fmt.Errorf("SystemCallFilter=%s %s (%v)", item, sdRefused, err)
			}
			_, action, _ := strings.Cut(item, ":")
			for _, n := range expand(name) {
				switch {
				case own:
					if allow && !seccomp.KnownSyscall(n) {
						continue // not allowed as it is
					}
					set[n] = n + ":" + action
				case l.invert != allow:
					set[n] = n
				case inDefault[n]:
					set[n] = n + ":" + refusal
				default:
					delete(set, n)
				}
			}
		}
	}
	names := make([]string, 0, len(set))
	for _, item := range set {
		names = append(names, item)
	}
	sort.Strings(names)
	value = strings.Join(names, " ")
	if !allow {
		value = "~" + value
	}
	return value, append(warns, SystemdWarning{"NOTE",
		"SystemCallFilter= lines that add and take away are merged into one list of syscall names"}), nil
}

// afFold is a systemd RestrictAddressFamilies= set built up over its
// assignments, as parse_address_families does: the first assignment
// (or the first after an empty one, or none) says allow or deny, a
// later one of the same kind adds its families, one of the other kind
// takes them away. none is an empty allow-list.
type afFold struct {
	set   bool     // the directive is in force
	alloc bool     // systemd has its set: a later line keeps its kind
	allow bool     // allow-list, else deny-list
	fams  []string // canonical names ("AF_INET"), in order
}

func (f *afFold) apply(val string) (warns []SystemdWarning) {
	v := strings.TrimSpace(trimQuotes(val))
	switch v {
	case "":
		*f = afFold{}
		return nil
	case "none":
		*f = afFold{set: true, allow: true}
		return nil
	}
	invert := strings.HasPrefix(v, "~")
	v = strings.TrimPrefix(v, "~")
	if !f.alloc {
		f.set, f.alloc, f.allow, f.fams = true, true, !invert, nil
	}
	for _, word := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		name := strings.ToUpper(word)
		if !strings.HasPrefix(name, "AF_") {
			name = "AF_" + name
		}
		if _, ok := seccomp.AddressFamily(name); !ok && f.allow {
			// Left out, as systemd leaves it out: the list allows less
			// for it. Kept, it failed the service's start.
			warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("RestrictAddressFamilies=%s: %s is no address family slinit knows — ignored, as systemd does", val, word)})
			continue
		}
		i := slices.Index(f.fams, name)
		switch {
		case invert != f.allow && i < 0:
			f.fams = append(f.fams, name)
		case invert == f.allow && i >= 0:
			f.fams = slices.Delete(f.fams, i, i+1)
		}
	}
	return warns
}

// complement turns a deny-list into the allow-list of every other
// family, as numbers. A family past AF_MAX is refused, where systemd's
// deny-list would let socket(2) refuse it.
func (f afFold) complement() (string, error) {
	denied := map[int]bool{}
	for _, name := range f.fams {
		n, ok := seccomp.AddressFamily(name)
		if !ok {
			return "", fmt.Errorf("RestrictAddressFamilies=~ names unknown family %s; "+
				"the deny-list cannot be turned into an allow-list without it", name)
		}
		denied[n] = true
	}
	var allowed []string
	for n := 1; n < unix.AF_MAX; n++ {
		if !denied[n] {
			allowed = append(allowed, strconv.Itoa(n))
		}
	}
	return strings.Join(allowed, " "), nil
}

// capNames lists the capabilities in mask by name, lowest first.
func capNames(mask uint64) string {
	var names []string
	for n := uintptr(0); n <= process.CapCheckpointRestore; n++ {
		if mask&(1<<n) != 0 {
			names = append(names, process.CapabilityName(n))
		}
	}
	return strings.Join(names, " ")
}

func trimQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// refuseRootMounts refuses the unit for an entry that mounts on the
// root directory (the destination of a bind, the path of a tmpfs) and
// returns the others: slinit's sandbox has no equivalent of systemd's
// TemporaryFileSystem=/ (mountOnRootRefused), and the unit asks for a
// root it would not get.
func refuseRootMounts(cfg *SystemdConfig, key, val string, entries []string, bind bool) []string {
	kept := entries[:0:0]
	for _, e := range entries {
		target, _, _ := strings.Cut(e, ":")
		if bind {
			_, target, _ = strings.Cut(e, ":")
		}
		if filepath.Clean(target) == "/" {
			secRefuse(cfg, key, val, fmt.Errorf("%s", mountOnRootRefused))
			continue
		}
		kept = append(kept, e)
	}
	return kept
}

func truthy(v string) bool {
	on, err := systemdBool(v)
	return err == nil && on
}

// systemdBool is systemd's parse_boolean, the one copy of it here: the
// six spellings of each value in any case (slinit's own parseBool knows
// no y/n, t/f or on/off), blanks around them trimmed. Anything else,
// the empty value included, is an error; what a directive does with
// one is its parser's business in systemd (config_parse_bool ignores
// the line) and the caller's here.
func systemdBool(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "yes", "y", "true", "t", "on":
		return true, nil
	case "0", "no", "n", "false", "f", "off":
		return false, nil
	}
	return false, fmt.Errorf("%q is not a boolean", v)
}

// systemdEnumBool reads the value of a directive that takes a boolean
// or one of names (DEFINE_STRING_TABLE_LOOKUP_WITH_BOOLEAN): a boolean
// in any case comes back as "yes" or "no", a name only as written, for
// systemd compares those case-sensitively. ok is false for a value
// systemd would log and ignore, the empty one included.
func systemdEnumBool(v string, names ...string) (word string, ok bool) {
	v = strings.TrimSpace(trimQuotes(v))
	for _, n := range names {
		if v == n {
			return n, true
		}
	}
	on, err := systemdBool(v)
	switch {
	case err != nil:
		return "", false
	case on:
		return "yes", true
	}
	return "no", true
}

// systemdIgnored is the warning for a value systemd logs and ignores,
// the directive's earlier value staying in force.
func systemdIgnored(key, val string) SystemdWarning {
	return SystemdWarning{"WARN", fmt.Sprintf("%s=%s not recognised — ignored, as systemd ignores it; "+
		"an earlier %s= stays in force", key, val, key)}
}

// --- Emitter ---

func EmitSlinitFile(w io.Writer, c *SystemdConfig) {
	emitSlinitFile(w, c, false)
}

// emitSlinitFile is EmitSlinitFile; loaded says the text is for a unit
// loaded directly, which gets the best-effort slice of a delegating
// unit (delegateSlice) that a file is not given.
func emitSlinitFile(w io.Writer, c *SystemdConfig, loaded bool) {
	if loaded && c.delegateSlice != "" {
		defer fmt.Fprintf(w, "slice = %s\n", c.delegateSlice)
	}
	for _, cm := range c.comments {
		fmt.Fprintf(w, "# %s\n", strings.Map(func(r rune) rune {
			if r < ' ' || r == 0x7f {
				return '?'
			}
			return r
		}, cm))
	}
	fmt.Fprintln(w)
	if c.description != "" {
		fmt.Fprintf(w, "description = %s\n", c.description)
	}
	fmt.Fprintf(w, "type = %s\n", c.svcType)
	if c.command != "" {
		fmt.Fprintf(w, "command = %s\n", c.command)
	}
	if c.argv0 != "" {
		fmt.Fprintf(w, "command-argv0 = %s\n", c.argv0)
	}
	if c.stopCommand != "" {
		fmt.Fprintf(w, "stop-command = %s%s\n", privPrefix(c.stopPriv), c.stopCommand)
	}
	if c.preStart != "" {
		fmt.Fprintf(w, "pre-start-command = %s%s\n", privPrefix(c.preStartPriv), c.preStart)
	}
	if c.postStart != "" {
		fmt.Fprintf(w, "post-start-command = %s%s\n", privPrefix(c.postStartPriv), c.postStart)
	}
	if c.runAs != "" {
		fmt.Fprintf(w, "run-as = %s\n", c.runAs)
	}
	if len(c.supGroups) > 0 {
		fmt.Fprintf(w, "supplementary-groups = %s\n", strings.Join(c.supGroups, " "))
	}
	// systemd expands no variable in these paths, only specifiers.
	for i, f := range c.envFiles {
		op := "="
		if i > 0 {
			op = "+="
		}
		fmt.Fprintf(w, "env-file %s %s\n", op, literalDollars(f))
	}
	if len(c.envFiles) > 0 {
		// Quotes, continuation lines and patterns, as systemd reads them.
		fmt.Fprintln(w, "env-file-format = systemd")
	}
	if c.workingDir != "" {
		fmt.Fprintf(w, "working-dir = %s\n", literalDollars(c.workingDir))
	}
	if c.chroot != "" {
		fmt.Fprintf(w, "chroot = %s\n", literalDollars(c.chroot))
	}
	if c.pidFile != "" {
		fmt.Fprintf(w, "pid-file = %s\n", literalDollars(c.pidFile))
	}
	if c.termSignal != "" {
		fmt.Fprintf(w, "term-signal = %s\n", c.termSignal)
	}
	if c.umask != "" {
		fmt.Fprintf(w, "umask = %s\n", c.umask)
	}
	// Options members, not settings of their own (emitting
	// `no-new-privs = yes` produced a file the parser rejects with
	// "unknown setting"), on one line: options = replaces.
	var opts []string
	if c.noNewPrivs {
		opts = append(opts, "no-new-privs")
	}
	if c.unmaskIntr {
		opts = append(opts, "unmask-intr")
	}
	if len(opts) > 0 {
		fmt.Fprintf(w, "options = %s\n", strings.Join(opts, " "))
	}
	if c.closeStdin {
		fmt.Fprintln(w, "close-stdin = yes")
	}
	for _, h := range c.mapped {
		// A key ending in "+" adds to the setting ("key += value"): a
		// list setting whose "=" replaces it, written once per value.
		if k, ok := strings.CutSuffix(h.key, "+"); ok {
			fmt.Fprintf(w, "%s += %s\n", k, h.value)
			continue
		}
		fmt.Fprintf(w, "%s = %s\n", h.key, h.value)
	}
	if c.restart != "" {
		fmt.Fprintf(w, "restart = %s\n", c.restart)
	}
	if c.startWhenIdle {
		fmt.Fprintln(w, "start-when-idle = yes")
	}
	if c.restartDelay != "" {
		fmt.Fprintf(w, "restart-delay = %s\n", c.restartDelay)
	}
	if c.startTimeout != "" {
		fmt.Fprintf(w, "start-timeout = %s\n", c.startTimeout)
	}
	if c.stopTimeout != "" {
		fmt.Fprintf(w, "stop-timeout = %s\n", c.stopTimeout)
	}
	if c.rlimitNofile != "" {
		fmt.Fprintf(w, "rlimit-nofile = %s\n", c.rlimitNofile)
	}
	if c.rlimitCore != "" {
		fmt.Fprintf(w, "rlimit-core = %s\n", c.rlimitCore)
	}
	if c.rlimitData != "" {
		fmt.Fprintf(w, "rlimit-data = %s\n", c.rlimitData)
	}
	if c.rlimitAS != "" {
		fmt.Fprintf(w, "rlimit-as = %s\n", c.rlimitAS)
	}
	if c.rlimitMemlock != "" {
		fmt.Fprintf(w, "rlimit-memlock = %s\n", c.rlimitMemlock)
	}
	for _, cnd := range c.conditions {
		fmt.Fprintf(w, "%s = %s\n", cnd.name, cnd.value)
	}
	// One edge per service: Wants=db with After=db, or db named twice,
	// emitted the line twice, and slinit added two edges, since a
	// dependency is not merged with an identical one.
	seen := map[string]bool{}
	for _, d := range c.depends {
		if !seen[d] {
			fmt.Fprintf(w, "depends-on: %s\n", d)
			seen[d] = true
		}
	}
	for _, d := range c.waitsFor {
		if !seen[d] {
			fmt.Fprintf(w, "waits-for: %s\n", d)
			seen[d] = true
		}
	}
	for _, d := range c.wants {
		if !seen[d] {
			fmt.Fprintf(w, "wants: %s\n", d)
			seen[d] = true
		}
	}
	// A depends-on: already orders whenever it is held, which is always;
	// a waits-for: only while the link holds, so Wants= with After= keeps
	// the after: for a restart after the link broke.
	hard := map[string]bool{}
	for _, d := range c.depends {
		hard[d] = true
	}
	done := map[string]bool{}
	for _, d := range c.after {
		if !hard[d] && !done[d] {
			fmt.Fprintf(w, "after: %s\n", d)
			done[d] = true
		}
	}
	done = map[string]bool{}
	for _, d := range c.before {
		if !done[d] {
			fmt.Fprintf(w, "before: %s\n", d)
			done[d] = true
		}
	}
	for _, d := range c.partOf {
		fmt.Fprintf(w, "part-of: %s\n", d)
	}
	for _, d := range c.conflicts {
		fmt.Fprintf(w, "conflicts: %s\n", d)
	}
	for _, d := range c.onFailure {
		fmt.Fprintf(w, "on-failure: %s\n", d)
	}
	for _, d := range c.onSuccess {
		fmt.Fprintf(w, "on-success: %s\n", d)
	}
	for _, d := range c.upholds {
		fmt.Fprintf(w, "upholds: %s\n", d)
	}
	for _, d := range c.reloadTo {
		fmt.Fprintf(w, "propagates-reload-to: %s\n", d)
	}
	for _, d := range c.reloadFrom {
		fmt.Fprintf(w, "reload-propagated-from: %s\n", d)
	}
	for _, d := range c.stopTo {
		fmt.Fprintf(w, "propagates-stop-to: %s\n", d)
	}
	for _, d := range c.stopFrom {
		fmt.Fprintf(w, "stop-propagated-from: %s\n", d)
	}
}

// --- Direct loading (no intermediate file) ---

// DefaultSystemdDirs are searched for a .service unit when no native
// slinit description exists, in systemd's own precedence order: what
// systemctl set-property wrote, then local admin config, which wins over
// runtime-generated, which wins over packaged.
var DefaultSystemdDirs = []string{
	"/etc/systemd/system.control",
	"/run/systemd/system.control",
	"/etc/systemd/system",
	"/run/systemd/system",
	"/usr/local/lib/systemd/system",
	"/usr/lib/systemd/system",
	"/lib/systemd/system",
}

// OnSystemdUnitWarning, when set, receives every conversion note raised
// while loading a unit directly. The converter prints these to a
// terminal; loading one live has no terminal, so they would otherwise
// vanish — and a silently dropped hardening directive is exactly the
// kind of thing an operator must be told about. Mirrors
// OnDeprecatedDirective.
var OnSystemdUnitWarning func(service, unitPath, level, message string)

// IsSystemdUnit reports whether path looks like a unit slinit can load as
// a service of its own: a regular file ending in .service, or in .mount,
// .automount or .swap (systemd_mount.go). The other
// unit types are systemd abstractions with no mechanical translation,
// and quietly treating a .timer as a service would produce something
// that starts but never does what the operator asked.
func IsSystemdUnit(path string) bool {
	if !SystemdUnitTypeLoads(filepath.Base(path)) {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// SystemdUnitTypeLoads reports whether a unit of that name is one slinit
// loads as a service of its own.
func SystemdUnitTypeLoads(unit string) bool {
	return strings.HasSuffix(unit, ".service") || mountUnitSuffix(unit) != ""
}

// SystemdUnitFile reports whether the description at path is a systemd unit
// and not slinit's own: a .service, or a .mount, .automount or .swap that
// has a [Section], as a slinit description of that name has not.
func SystemdUnitFile(path string) bool {
	if mountUnitSuffix(filepath.Base(path)) == "" {
		return strings.HasSuffix(path, ".service")
	}
	text, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(text), "\n") {
		if sectionRe().MatchString(strings.TrimSpace(line)) {
			return true
		}
	}
	return false
}

// SystemdUnitMasked is systemdUnitMasked, for slinitctl is-enabled.
func SystemdUnitMasked(path string) bool { return systemdUnitMasked(path) }

// systemdUnitMasked reports whether path masks its unit, as systemctl
// mask does: a symlink to /dev/null, or an empty file. A mask ends the
// search; the unit is not loaded from any later directory.
func systemdUnitMasked(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && unitFileMasks(fi)
}

// unitFileMasks is systemdUnitMasked for a file whose os.Stat is there.
func unitFileMasks(fi os.FileInfo) bool {
	if fi.Mode().IsRegular() {
		return fi.Size() == 0
	}
	null, err := os.Stat("/dev/null")
	return err == nil && os.SameFile(fi, null)
}

// SystemdUnitToServiceDescription reads a .service unit and returns the
// description slinit would run, without writing anything to disk.
//
// It converts, emits, and then runs the production parser over the
// result rather than assembling a description field by field. That
// keeps one mapping in the tree instead of two that drift, and the
// description picks up every default Parse applies — the same reason
// InitDToServiceDescription routes through NewServiceDescription.
// unitDirs are searched for the unit's drop-ins (see systemdDropins).
func SystemdUnitToServiceDescription(unitPath, name string, unitDirs ...string) (*ServiceDescription, error) {
	return systemdUnitDescription(nil, unitPath, name, unitDirs, nil, nil)
}

// SystemdUnitToServiceDescriptionFor is SystemdUnitToServiceDescription
// for a manager scope (nil: the system instance), as the loader of that
// instance reads the unit.
func SystemdUnitToServiceDescriptionFor(scope *ManagerScope, unitPath, name string, unitDirs ...string) (*ServiceDescription, error) {
	return systemdUnitDescription(scope, unitPath, name, unitDirs, nil, nil)
}

// systemdUnitDescription is SystemdUnitToServiceDescription for the
// loader's scope.
func systemdUnitDescription(scope *ManagerScope, unitPath, name string, unitDirs []string, src *sourceList, isUnit func(string) bool) (*ServiceDescription, error) {
	cfg, warns, err := convertServiceUnit(&SystemdConfig{scope: scope, live: true, instanceOf: name, sources: src, isUnit: isUnit}, unitPath, unitDirs)
	return systemdToDescription(cfg, warns, err, unitPath, name)
}

// SystemdAcceptToServiceDescription is SystemdUnitToServiceDescription
// for a template read for its socket's Accept=yes
// (ConvertSystemdAcceptUnitIn).
func SystemdAcceptToServiceDescription(tmplPath, name string, unitDirs ...string) (*ServiceDescription, error) {
	return systemdAcceptDescription(nil, tmplPath, name, unitDirs, nil, nil)
}

// systemdAcceptDescription is SystemdAcceptToServiceDescription for the
// loader's scope.
func systemdAcceptDescription(scope *ManagerScope, tmplPath, name string, unitDirs []string, src *sourceList, isUnit func(string) bool) (*ServiceDescription, error) {
	cfg, warns, err := convertAcceptUnit(&SystemdConfig{scope: scope, live: true, sources: src, isUnit: isUnit}, tmplPath, name, unitDirs)
	return systemdToDescription(cfg, warns, err, tmplPath, name)
}

func systemdToDescription(cfg *SystemdConfig, warns []SystemdWarning, err error, unitPath, name string) (*ServiceDescription, error) {
	if err != nil {
		return nil, fmt.Errorf("systemd unit %q: %w", unitPath, err)
	}

	if OnSystemdUnitWarning != nil {
		for _, w := range warns {
			OnSystemdUnitWarning(name, unitPath, w.Level, w.Msg)
		}
	}

	var buf bytes.Buffer
	emitSlinitFile(&buf, cfg, true)

	desc, err := Parse(bytes.NewReader(buf.Bytes()), name, unitPath)
	if err == nil && cfg.res != nil && cfg.res.sliceImplied {
		desc.sliceImplied = true
	}
	if err == nil {
		desc.sources, desc.socketOwner, desc.mountOrder = cfg.sources, cfg.socketOwner, cfg.mountOrder
	}
	if err != nil {
		// The converter produced something slinit cannot load. That is a
		// converter bug rather than operator error, so say so plainly and
		// include the text: without it the operator sees a parse error
		// pointing at a file that has no such line, because the file they
		// wrote is a systemd unit.
		return nil, fmt.Errorf("systemd unit %q converted to a service slinit cannot load: %w\n--- converted ---\n%s",
			unitPath, err, buf.String())
	}
	return desc, nil
}

// dropMissingSystemdRefs leaves out the waits-for: names of a unit
// loaded directly that resolve to nothing, with a note. They come from
// After= and Wants=, which systemd ignores for a unit that is not
// installed; slinit fails the load on a missing dependency of any kind,
// so display-manager.service, which orders itself after ypbind.service,
// could not load anywhere ypbind was not installed. Only the systemd
// path does this: a native waits-for: on a missing service stays fatal,
// and so does a Requires= (depends-on:), as systemd fails that unit too.
func (dl *DirLoader) dropMissingSystemdRefs(desc *ServiceDescription, name, unitPath string) {
	keep := func(key string, refs []string) []string {
		var out []string
		for _, r := range refs {
			if dl.descriptionExists(r) {
				out = append(out, r)
			} else if OnSystemdUnitWarning != nil {
				OnSystemdUnitWarning(name, unitPath, "NOTE", fmt.Sprintf(
					"%s %s left out: no such service or unit (systemd ignores it too)", key, r))
			}
		}
		return out
	}
	if len(desc.socketOwner) > 0 {
		desc.DependsOn = requireSocketOwners(desc.DependsOn, desc.socketOwner, dl.descriptionExists)
	}
	desc.WaitsFor = keep("waits-for:", desc.WaitsFor)
	// One that also stops this service was a Requires= (finishPulledInBefore):
	// systemd does not start a unit whose requirement is not installed.
	var required, wanted []string
	for _, w := range desc.Wants {
		if slices.Contains(desc.StopPropagatedFrom, w) {
			required = append(required, w)
		} else {
			wanted = append(wanted, w)
		}
	}
	desc.Wants = append(required, keep("wants:", wanted)...)
	desc.After = keep("after:", desc.After)
	desc.Before = keep("before:", desc.Before)
}

// DescriptionExists is descriptionExists for slinit-check, which warns
// about a by-name reference (part-of, conflicts, on-failure, chain-to)
// that names nothing: those load fine and silently do nothing.
func (dl *DirLoader) DescriptionExists(name string) bool {
	dl.mu.Lock()
	defer dl.mu.Unlock()
	return dl.descriptionExists(name)
}

// descriptionExists reports whether findAndParse would find a
// description for name — a loaded service, a service file, an init.d
// script or a .service unit — without parsing it, which could recurse
// through a unit that orders itself against this one.
func (dl *DirLoader) descriptionExists(name string) bool {
	if dl.set.FindService(name, false) != nil {
		return true
	}
	names := []string{name}
	if i := strings.IndexByte(name, '@'); i >= 0 {
		names = append(names, name[:i])
	}
	for _, dir := range dl.dirs {
		for _, n := range names {
			if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
				return true
			}
		}
	}
	for _, dir := range dl.initDirs {
		if IsInitDScript(filepath.Join(dir, name)) {
			return true
		}
	}
	if found, masked := systemdUnitState(name, dl.systemdDirs); found {
		return !masked
	}
	if base := strings.TrimSuffix(name, ".service"); !strings.Contains(base, "@") {
		// One that could not be read is there.
		if _, ok, err := SystemdAcceptTemplate(dl.scope, dl.systemdDirs, base); ok || err != nil {
			return true
		}
	}
	return false
}

// expandSystemdSlice turns a systemd slice name into the path slinit's
// `slice=` takes.
//
// systemd encodes the hierarchy in the name: a-b-c.slice is a child of
// a-b.slice, which is a child of a.slice. slinit takes the path directly,
// so the dashes become the levels they stand for. "-.slice" is systemd's
// name for the root and means no grouping at all, which is the empty
// string here.
func expandSystemdSlice(val string) string {
	name := strings.TrimSpace(trimQuotes(val))
	name = strings.TrimSuffix(name, ".slice")
	if name == "" || name == "-" {
		return ""
	}
	parts := strings.Split(name, "-")
	segs := make([]string, 0, len(parts))
	for i := range parts {
		seg := strings.Join(parts[:i+1], "-")
		if seg == "" {
			return ""
		}
		segs = append(segs, seg+".slice")
	}
	return strings.Join(segs, "/")
}

// noCommandActions is for a unit with no ExecStart= that is not a
// oneshot (systemd-reboot.service: SuccessAction=reboot-force and nothing
// to run). systemd runs its SuccessAction= as soon as the unit is
// started, and refuses the unit when it has none; it never runs the
// FailureAction=, which needs a command (service_verify in
// src/core/service.c). slinit has no service that does nothing and then
// acts: its start of a process service without a command fails, and that
// failure would run the failure-action and the on-failure services, which
// systemd never would. They are left out, and the SuccessAction= is said
// not to run: turning the start of such a unit into a reboot or a
// poweroff is an owner's decision, not the loader's.
func noCommandActions(cfg *SystemdConfig) []SystemdWarning {
	if (cfg.svcType != "process" && cfg.svcType != "bgprocess") || cfg.command != "" || len(cfg.commandAll) > 0 {
		return nil
	}
	var warns []SystemdWarning
	if v, ok := cfg.hasMapped("failure-action"); ok {
		cfg.dropMapped("failure-action")
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("FailureAction=%s left out: the unit has no ExecStart=, so its start fails here, "+
			"and that failure would run the action; systemd never runs a FailureAction= for a unit without a command", v)})
	}
	if len(cfg.onFailure) > 0 {
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("OnFailure=%s left out: the unit has no ExecStart=, so its start fails here, "+
			"and that failure would start them; systemd's start of such a unit does not fail", strings.Join(cfg.onFailure, " "))})
		cfg.onFailure = nil
	}
	if v, ok := cfg.hasMapped("success-action"); ok && v != "none" {
		warns = append(warns, SystemdWarning{"WARN", fmt.Sprintf("SuccessAction=%s will not run: the unit has no ExecStart=, "+
			"systemd runs the action as soon as the unit is started, and slinit's start of a service without a command fails instead. "+
			"Nothing starts the action by loading or starting this unit; if it should, give it a command that exits with status 0 "+
			"(slinit then runs the action when it ends), which is a decision for the owner", v)})
	}
	return warns
}
