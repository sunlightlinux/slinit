// slinit-check — offline configuration linter for slinit service files.
//
// Loads and validates service descriptions without requiring a running
// slinit instance. Checks include: parse errors, dependency cycles,
// consumer-of relationships, executable paths, and file accessibility.
//
// Usage:
//
//	slinit-check [options] [service-name ...]
//
// If no service names are given, "boot" is checked by default.
package main

import (
	"encoding/binary"
	goerrors "errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// version is set at build time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

// stdout and stderr are where slinit-check prints. What it reports
// quotes the files it checks, whose lines are their author's, so both
// escape control characters (as slinit-journalctl does a message, even
// into a pipe): a file checked before it is trusted cannot act on the
// terminal of whoever checks it.
var (
	out    util.Stdout
	stdout = util.EscapeWriter{W: &out}
	stderr = util.EscapeWriter{W: os.Stderr}
)

// loadWarnings counts the warnings the loader had printed, for the total.
var loadWarnings int

func main() {
	// --version, alone: checked before anything else runs, so no other
	// argument changes meaning. The value is stamped by the package
	// build (-X main.version=...).
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Fprintf(stdout, "slinit-check version %s\n", version)
		out.Exit("slinit-check", 0)
	}
	// STABILITY.md's deprecation rule: a deprecated directive keeps
	// working and says so, so an operator hears about a removal before
	// it lands rather than at it. Offline is the useful place for
	// that — you find out while editing, not at the next boot.
	//
	// Deduplicated because slinit-check parses each file twice by
	// design — once through the loader for the dependency graph, once
	// directly for the per-file checks — and the operator does not
	// need to hear it twice.
	warned := map[string]bool{}
	config.OnDeprecatedDirective = func(svc, directive, since, replacedBy string) {
		if warned[svc+"\x00"+directive] {
			return
		}
		warned[svc+"\x00"+directive] = true
		loadWarnings++
		fmt.Fprintf(stderr,
			"  WARNING [%s]: %s is deprecated since slinit %s (%s)\n",
			svc, directive, since, replacedBy)
	}

	config.OnIgnoredSetting = func(svc, setting, value, reason string) {
		k := svc + "\x00" + setting + "\x00" + value
		if warned[k] {
			return
		}
		warned[k] = true
		loadWarnings++
		fmt.Fprintf(stderr, "  WARNING [%s]: %s = %s is ignored: %s\n", svc, setting, value, reason)
	}

	config.OnServiceWarning = func(svc, msg string) {
		k := svc + "\x00" + msg
		if warned[k] {
			return
		}
		warned[k] = true
		loadWarnings++
		fmt.Fprintf(stderr, "  WARNING [%s]: %s\n", svc, msg)
	}

	dirs := []string{}
	services := []string{}
	var envFile string
	var socketPath string
	onlineMode := false
	userMode := false

	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-d", "--services-dir":
			if i+1 >= len(args) {
				fatal("missing argument for %s", args[i])
			}
			i++
			dirs = append(dirs, args[i])
		case "-s", "--system":
			dirs = defaultSystemDirs()
			userMode = false
		case "-u", "--user":
			dirs = defaultUserDirs()
			userMode = true
		case "-e", "--env-file":
			if i+1 >= len(args) {
				fatal("missing argument for %s", args[i])
			}
			i++
			envFile = args[i]
		case "-n", "--online":
			onlineMode = true
		case "-p", "--socket-path":
			if i+1 >= len(args) {
				fatal("missing argument for %s", args[i])
			}
			i++
			socketPath = args[i]
		case "--help", "-h":
			printUsage()
			out.Exit("slinit-check", 0)
		default:
			if strings.HasPrefix(args[i], "-") {
				fatal("unknown option: %s", args[i])
			}
			services = append(services, args[i])
		}
	}

	if onlineMode {
		// Online mode: query running daemon for service dirs and environment
		if socketPath == "" {
			socketPath = resolveCheckSocketPath(userMode)
		}
		remoteDirs, remoteEnv, err := queryDaemon(socketPath)
		if err != nil {
			fatal("online mode: %v", err)
		}
		if len(remoteDirs) > 0 {
			dirs = remoteDirs
		}
		for k, v := range remoteEnv {
			os.Setenv(k, v)
		}
	}

	if len(dirs) == 0 {
		dirs = defaultSystemDirs()
	}

	if len(services) == 0 {
		services = []string{"boot"}
	}

	// Load env file if specified (offline mode or override)
	if envFile != "" {
		envVars, err := readEnvFile(envFile)
		if err != nil {
			fmt.Fprintf(stderr, "Warning: could not read env-file %q: %v\n", envFile, err)
		} else {
			for _, e := range envVars {
				parts := strings.SplitN(e, "=", 2)
				if len(parts) == 2 {
					os.Setenv(parts[0], parts[1])
				}
			}
		}
	}

	logger := logging.New(logging.LevelInfo)
	logger.SetOutput(stderr)
	set := service.NewServiceSet(logger)
	loader := newCheckLoader(set, dirs, userMode)

	var errors int
	var warnings int

	// Phase 1: Load and parse each service (recursively with deps)
	for _, name := range services {
		fmt.Fprintf(stdout, "Checking service: %s...\n", name)

		svc, err := loader.LoadService(name)
		if err != nil {
			for _, e := range loadErrors(err) {
				fmt.Fprintf(stderr, "  ERROR: %v\n", e)
				errors++
			}
			continue
		}
		_ = svc
	}

	// Phase 2: Cycle detection via topological sort + DFS with pruning
	fmt.Fprintln(stdout, "\nChecking for dependency cycles...")

	allServices := set.ListServices()
	cycleErrors := detectCycles(allServices)
	if cycleErrors > 0 {
		errors += cycleErrors
	}

	// Phase 3: Depth check — report services exceeding MaxDepDepth
	depthErrors := checkDepthLimits(allServices)
	if depthErrors > 0 {
		errors += depthErrors
	}

	// Phase 4: Secondary checks on all loaded services
	fmt.Fprintln(stdout, "\nPerforming secondary checks...")
	for _, svc := range allServices {
		name := svc.Name()

		// The description again, for deeper checks: the one the daemon
		// would load, from wherever it does, with its overlays.
		desc, path, err := loader.Description(name)
		if err != nil {
			continue // Already reported during load
		}
		// The re-parse sees the parser's default type; the loader may
		// have settled on another (a bundle with no `type` is internal).
		// Judge the service the daemon would actually run.
		desc.Type = svc.Type()

		// Check command executable
		if len(desc.Command) > 0 {
			w := checkExecutable(desc, desc.Command[0], name, "command", path)
			warnings += w
		} else if desc.Type != service.TypeInternal && desc.Type != service.TypeTriggered &&
			desc.FollowPID == "" {
			// follow-pid is the third case with nothing to exec: it
			// adopts a process started elsewhere, so a missing command
			// is the configuration working as intended, not an omission.
			fmt.Fprintf(stderr, "  WARNING [%s]: no command specified for %s service\n",
				name, desc.Type)
			warnings++
		}

		// Check stop-command executable, and those of the hooks
		warnings += checkHostCommands(desc, name, path)

		// A configuration directory a UID of the dynamic-user range
		// owns, or one whose restore did not finish.
		cfgDirs := config.ConfigurationDirectories(desc, config.CurrentManagerScope(userMode))
		for _, dir := range configDirsOfPool(cfgDirs, dirOwner) {
			lo, hi := service.DynamicUIDRange()
			fmt.Fprintf(stderr, "  WARNING [%s]: configuration-directory %q is owned by a UID in the dynamic-user range (%d-%d): "+
				"if a dynamic-user service left it (slinit 4.15 to 4.17 gave it the directory), the next start of this service "+
				"takes it back, with what a pool UID owns in it: to root with dynamic-user = yes, to the service's own user "+
				"otherwise; a service never started again leaves it so: chown it yourself and check what is in it "+
				"(slinit-service(5), dynamic-user)\n",
				name, dir, lo, hi)
			warnings++
		}
		for _, dir := range configDirsPending(cfgDirs, process.ConfigDirRestorePending) {
			fmt.Fprintf(stderr, "  WARNING [%s]: configuration-directory %q is marked as being taken back from the dynamic-user pool "+
				"and is closed: a start of this service with dynamic-user = yes finishes that; after repairing it by hand "+
				"remove the mark (slinit-service(5), dynamic-user)\n",
				name, dir)
			warnings++
		}

		warnings += checkProtectedHardlinks(desc, name)

		// What the start makes itself need not be there yet.
		made := config.ServiceDirectories(desc, config.CurrentManagerScope(userMode))

		// Check working directory
		if desc.WorkingDir != "" && !madeByStart(made, desc.WorkingDir) {
			if info, err := statIn(desc.Chroot, desc.WorkingDir); err != nil {
				fmt.Fprintf(stderr, "  WARNING [%s]: working-dir %q: %v\n",
					name, desc.WorkingDir, err)
				warnings++
			} else if !info.IsDir() {
				fmt.Fprintf(stderr, "  WARNING [%s]: working-dir %q is not a directory\n",
					name, desc.WorkingDir)
				warnings++
			}
		}

		// Check env-file
		for _, ef := range desc.EnvFiles {
			if _, optional := process.OptionalEnvFile(ef); optional {
				continue
			}
			if desc.EnvFileSystemd && strings.ContainsAny(ef, "*?[") {
				continue // a pattern may match nothing yet
			}
			if _, err := os.Stat(ef); err != nil {
				fmt.Fprintf(stderr, "  WARNING [%s]: env-file %q: %v\n",
					name, ef, err)
				warnings++
			}
		}

		// Check PID file directory
		if desc.PIDFile != "" {
			dir := filepath.Dir(desc.PIDFile)
			if _, err := os.Stat(dir); err != nil && !madeByStart(made, dir) {
				fmt.Fprintf(stderr, "  WARNING [%s]: pid-file directory %q: %v\n",
					name, dir, err)
				warnings++
			}
		}

		// Check log file directory
		if desc.LogType == service.LogToFile && desc.LogFile != "" {
			dir := filepath.Dir(desc.LogFile)
			if _, err := os.Stat(dir); err != nil && !madeByStart(made, dir) {
				fmt.Fprintf(stderr, "  WARNING [%s]: logfile directory %q: %v\n",
					name, dir, err)
				warnings++
			}
		}

		for _, p := range desc.SocketPaths {
			if socketListenDotDot(p) {
				fmt.Fprintf(stderr, "  WARNING [%s]: socket-listen %q: a \"..\" component, which systemd's ListenFIFO= does not take\n",
					name, p)
				warnings++
			}
		}

		// Check socket path directory
		if dir, ok := socketDirToCheck(desc.SocketPath); ok {
			if _, err := os.Stat(dir); err != nil && !madeByStart(made, dir) {
				fmt.Fprintf(stderr, "  WARNING [%s]: socket-listen directory %q: %v\n",
					name, dir, err)
				warnings++
			}
		}

		// Check namespace settings
		e, w := checkNamespaceConfig(desc, name)
		errors += e
		warnings += w

		e, w = checkRunAs(desc, name)
		errors += e
		warnings += w

		warnings += checkStrictRun(desc, name)
		warnings += checkReloadNotify(desc, name)
		warnings += checkJobTimeoutAction(desc, name)
		warnings += checkReloadPost(desc, name)
		warnings += checkDelegateSubgroup(desc, name)
		if desc.MountAPIVFS && desc.Chroot == "" {
			fmt.Fprintf(stderr, "  WARNING [%s]: mount-api-vfs does nothing without chroot\n", name)
			warnings++
		}
		warnings += checkPressureExport(desc, name)
		warnings += checkNoExec(desc, name)
		warnings += checkMountTargets(desc, name)
		warnings += checkHiddenPathParents(desc, name)
		warnings += checkNetnsSockets(desc, name)

		// Check chroot path
		if desc.Chroot != "" {
			if info, err := os.Stat(desc.Chroot); err != nil {
				fmt.Fprintf(stderr, "  WARNING [%s]: chroot %q: %v\n",
					name, desc.Chroot, err)
				warnings++
			} else if !info.IsDir() {
				fmt.Fprintf(stderr, "  WARNING [%s]: chroot %q is not a directory\n",
					name, desc.Chroot)
				warnings++
			}
		}

		// Check lock-file directory
		if desc.LockFile != "" {
			dir := filepath.Dir(desc.LockFile)
			if _, err := os.Stat(dir); err != nil && !madeByStart(made, dir) {
				fmt.Fprintf(stderr, "  WARNING [%s]: lock-file directory %q: %v\n",
					name, dir, err)
				warnings++
			}
		}

		// Check env-dir
		if desc.EnvDir != "" {
			if info, err := os.Stat(desc.EnvDir); err != nil {
				fmt.Fprintf(stderr, "  WARNING [%s]: env-dir %q: %v\n",
					name, desc.EnvDir, err)
				warnings++
			} else if !info.IsDir() {
				fmt.Fprintf(stderr, "  WARNING [%s]: env-dir %q is not a directory\n",
					name, desc.EnvDir)
				warnings++
			}
		}

		// The settings that name another service by name only: a name that
		// resolves to nothing loads fine and then does nothing, which is
		// right for a service not installed here and wrong for a typo.
		warnings += checkNamedRefs(loader, name, desc)

		// Check consumer-of: producer must exist, be a process-like service,
		// and have log-type=pipe. Errors here use desc.ConsumerOf (the name
		// string) directly, never a producer-description pointer that may be
		// nil — mirrors dinit-check upstream fix 703e6d3.
		if desc.ConsumerOf != "" {
			e, w := checkConsumerOf(dirs, name, desc.ConsumerOf)
			errors += e
			warnings += w
		}
	}

	fmt.Fprintln(stdout, "\nSecondary checks complete.")

	warnings += loadWarnings
	if errors == 0 && warnings == 0 {
		fmt.Fprintln(stdout, "No problems found.")
		out.Exit("slinit-check", 0)
	}

	parts := []string{}
	if errors > 0 {
		parts = append(parts, fmt.Sprintf("%d error(s)", errors))
	}
	if warnings > 0 {
		parts = append(parts, fmt.Sprintf("%d warning(s)", warnings))
	}
	fmt.Fprintf(stdout, "%s issued.\n", strings.Join(parts, " and "))

	if errors > 0 {
		os.Exit(1)
	}
	out.Exit("slinit-check", 0)
}

// checkConsumerOf validates the consumer-of relationship for svcName.
// producerName is the value of desc.ConsumerOf (a service name string).
// The producer must:
//  1. exist as a service description on disk,
//  2. be a process, bgprocess, or scripted service (something that runs),
//  3. declare log-type = pipe so its stdout/stderr can be piped to us.
//
// Returns (errors, warnings). Note: producer is referenced by name (not
// pointer) in every error path — a non-existing producer must not
// trigger a nil-pointer deref.
// newCheckLoader builds the loader the checks run against. It enables
// the init.d and systemd fallbacks as the daemon does for the instance
// checked: without them, a depends-on naming a systemd unit or an init.d
// script was reported as "service description not found" although the
// daemon loads it. With --user it is the user instance's scope, as
// slinit -u sets up: the user unit directories, no init.d scripts, and
// the user's specifiers and *-directory roots.
// socketDirToCheck is the directory of a socket-listen value that names a
// file, and whether there is one: a path, or the path of a unixgram:,
// unixpacket:, fifo:, special: or special-rw: form. A tcp:, udp:,
// netlink: or abstract (@name) value has none, and a path that merely
// holds a colon is still a path.
// socketListenDotDot reports a fifo: path with a ".." component: it
// loads, as it always did, but systemd ignores such a ListenFIFO=, and
// special: refuses one.
func socketListenDotDot(spec string) bool {
	rest, ok := strings.CutPrefix(spec, "fifo:")
	return ok && service.PathHasDotDot(rest)
}

func socketDirToCheck(spec string) (string, bool) {
	for _, p := range []string{"unixgram:", "unixpacket:", "fifo:", "special:", "special-rw:"} {
		if rest, ok := strings.CutPrefix(spec, p); ok {
			spec = rest
			if strings.HasPrefix(spec, "@") {
				return "", false
			}
			if spec == "" {
				return "", false
			}
			return filepath.Dir(spec), true
		}
	}
	for _, p := range []string{"tcp:", "tcp4:", "tcp6:", "udp:", "udp4:", "udp6:", "unix:", "netlink:"} {
		if strings.HasPrefix(spec, p) {
			return "", false
		}
	}
	if spec == "" {
		return "", false
	}
	return filepath.Dir(spec), true
}

func newCheckLoader(set *service.ServiceSet, dirs []string, userMode bool) *config.DirLoader {
	loader := config.NewDirLoader(set, dirs)
	loader.EnableDefaultFallbackDirs(config.CurrentManagerScope(userMode))
	set.SetLoader(loader)
	// Every bad line of a description, not only the first: one run
	// lists what to fix.
	loader.ReportAllParseErrors()
	// What a systemd unit loses, as the daemon logs it when it loads the
	// unit; once each, since a check reads a unit more than once.
	seen := map[string]bool{}
	config.OnSystemdUnitWarning = func(svc, _, level, msg string) {
		if line := fmt.Sprintf("  WARNING [%s]: %s\n", svc, msg); level == "WARN" && !seen[line] {
			seen[line] = true
			loadWarnings++
			fmt.Fprint(os.Stderr, line)
		}
	}
	return loader
}

// loadErrors is each error a failed load reported: the bad lines of a
// description one by one, each with the context the load put before
// them ("loading dependency 'db' for service 'web': "), or the error
// itself.
func loadErrors(err error) []error {
	var joined interface {
		error
		Unwrap() []error
	}
	if !goerrors.As(err, &joined) {
		return []error{err}
	}
	prefix := strings.TrimSuffix(err.Error(), joined.Error())
	var errs []error
	for _, e := range joined.Unwrap() {
		errs = append(errs, fmt.Errorf("%s%w", prefix, e))
	}
	return errs
}

// checkNamedRefs warns about each part-of, conflicts, on-failure and
// chain-to name that resolves to no service, file, init.d script or
// systemd unit.
func checkNamedRefs(loader *config.DirLoader, svcName string, desc *config.ServiceDescription) int {
	refs := []struct {
		key   string
		names []string
	}{
		{"part-of", desc.PartOf},
		{"conflicts", desc.Conflicts},
		{"on-failure", desc.OnFailure},
		{"on-success", desc.OnSuccess},
		{"upholds", desc.Upholds},
		{"propagates-reload-to", desc.PropagatesReloadTo},
		{"reload-propagated-from", desc.ReloadPropagatedFrom},
		{"propagates-stop-to", desc.PropagatesStopTo},
		{"stop-propagated-from", desc.StopPropagatedFrom},
	}
	if desc.ChainTo != "" {
		refs = append(refs, struct {
			key   string
			names []string
		}{"chain-to", []string{desc.ChainTo}})
	}
	warns := 0
	for _, r := range refs {
		for _, n := range r.names {
			if !loader.DescriptionExists(n) {
				fmt.Fprintf(stderr, "  WARNING [%s]: %s %q names no service here: it will do nothing (a typo?)\n",
					svcName, r.key, n)
				warns++
			}
		}
	}
	return warns
}

func checkConsumerOf(dirs []string, svcName, producerName string) (int, int) {
	prodDesc, _ := findServiceDesc(dirs, producerName)
	if prodDesc == nil {
		fmt.Fprintf(stderr,
			"  ERROR [%s]: consumer-of producer %q does not exist\n",
			svcName, producerName)
		return 1, 0
	}

	errs, warns := 0, 0
	switch prodDesc.Type {
	case service.TypeProcess, service.TypeBGProcess, service.TypeScripted:
		// ok
	default:
		fmt.Fprintf(stderr,
			"  ERROR [%s]: consumer-of producer %q must be process, bgprocess, or scripted (got %s)\n",
			svcName, producerName, prodDesc.Type)
		errs++
	}
	if prodDesc.LogType != service.LogToPipe {
		fmt.Fprintf(stderr,
			"  ERROR [%s]: consumer-of producer %q must declare log-type = pipe\n",
			svcName, producerName)
		errs++
	}
	return errs, warns
}

// madeByStart reports whether dir is one of the directories a start of
// the service makes (runtime-directory and the like), or is above or
// below one.
func madeByStart(made []string, dir string) bool {
	within := func(p, root string) bool { return p == root || strings.HasPrefix(p, root+"/") }
	dir = filepath.Clean(dir)
	for _, m := range made {
		if within(dir, m) || within(m, dir) {
			return true
		}
	}
	return false
}

// statIn is os.Stat of path as a service with that chroot sees it. An
// absolute link inside the chroot leads elsewhere from here, so a link
// that leads nowhere is only looked at itself.
func statIn(chroot, path string) (os.FileInfo, error) {
	if chroot == "" {
		return os.Stat(path)
	}
	p := filepath.Join(chroot, path)
	fi, err := os.Stat(p)
	if err != nil {
		if l, lerr := os.Lstat(p); lerr == nil {
			return l, nil
		}
	}
	return fi, err
}

// servicePath is the PATH a command of the service without a slash is
// looked for in.
func servicePath(desc *config.ServiceDescription) string {
	if desc.ExecSearchPath != "" {
		return desc.ExecSearchPath
	}
	path := defaultPath
	for _, kv := range desc.Environment {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			path = v
		}
	}
	return path
}

// checkHostCommands checks the commands slinit runs beside the service's
// own. They run outside its chroot, which the main command alone enters.
// One written without a slash is looked up only for stop-command, whose PATH
// is the service's. A setting the type does not act on is not looked at: the
// loader has said so (warnIgnoredOnType).
func checkHostCommands(desc *config.ServiceDescription, name, path string) int {
	host := *desc
	host.Chroot = ""
	warns := 0
	check := func(setting string, argv []string) {
		if len(argv) > 0 && filepath.IsAbs(argv[0]) {
			warns += checkExecutable(&host, argv[0], name, setting, path)
		}
	}
	switch desc.Type {
	case service.TypeProcess, service.TypeScripted, service.TypeBGProcess:
	default:
		return 0
	}
	if len(desc.StopCommand) > 0 {
		warns += checkExecutable(&host, desc.StopCommand[0], name, "stop-command", path)
	}
	check("reload-command", desc.ReloadCommand)
	check("reload-post-command", desc.ReloadPostCommand)
	check("finish-command", desc.FinishCommand)
	if desc.Type == service.TypeProcess {
		check("pre-start-command", desc.PreStartCommand)
		check("post-start-command", desc.PostStartCommand)
		check("socket-pre-start-command", desc.SocketOpts.PreStart)
		check("socket-post-start-command", desc.SocketOpts.PostStart)
		check("socket-post-stop-command", desc.SocketOpts.PostStop)
		check("ready-check-command", desc.ReadyCheckCommand)
		check("pre-stop-hook", desc.PreStopHook)
		check("healthcheck-command", desc.HealthCheckCommand)
		check("unhealthy-command", desc.UnhealthyCommand)
	}
	return warns
}

func checkExecutable(desc *config.ServiceDescription, path, svcName, setting, svcFile string) int {
	warns := 0

	if !strings.Contains(path, "/") {
		search := servicePath(desc)
		for _, dir := range filepath.SplitList(search) {
			fi, err := statIn(desc.Chroot, filepath.Join(dir, path))
			if filepath.IsAbs(dir) && err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
				return 0
			}
		}
		fmt.Fprintf(stderr, "  WARNING [%s] (%s): %s %q: not found in %s\n",
			svcName, svcFile, setting, path, search)
		return 1
	}
	if !filepath.IsAbs(path) {
		fmt.Fprintf(stderr, "  WARNING [%s] (%s): %s %q is not an absolute path\n",
			svcName, svcFile, setting, path)
		warns++
		return warns
	}

	info, err := statIn(desc.Chroot, path)
	if err != nil {
		fmt.Fprintf(stderr, "  WARNING [%s] (%s): %s %q: %v\n",
			svcName, svcFile, setting, path, err)
		warns++
		return warns
	}

	if info.IsDir() {
		fmt.Fprintf(stderr, "  WARNING [%s] (%s): %s %q is a directory\n",
			svcName, svcFile, setting, path)
		warns++
		return warns
	}

	if info.Mode()&0111 == 0 {
		fmt.Fprintf(stderr, "  WARNING [%s] (%s): %s %q is not executable\n",
			svcName, svcFile, setting, path)
		warns++
	}

	return warns
}

func findServiceDesc(dirs []string, name string) (*config.ServiceDescription, string) {
	// Support name@argument templates: try the full name first, then fall
	// back to the base name (before '@'), and thread the argument through
	// so $1/${1} gets substituted during the re-parse.
	baseName := name
	var serviceArg *string
	if idx := strings.IndexByte(name, '@'); idx >= 0 {
		baseName = name[:idx]
		arg := name[idx+1:]
		serviceArg = &arg
	}
	searchNames := []string{name}
	if baseName != name {
		searchNames = append(searchNames, baseName)
	}

	for _, dir := range dirs {
		for _, sn := range searchNames {
			path := filepath.Join(dir, sn)
			f, err := os.Open(path)
			if err != nil {
				continue
			}
			var desc *config.ServiceDescription
			if serviceArg != nil {
				desc, err = config.ParseWithArg(f, name, path, *serviceArg)
			} else {
				desc, err = config.Parse(f, name, path)
			}
			f.Close()
			if err != nil {
				return nil, ""
			}
			return desc, path
		}
	}
	return nil, ""
}

func readEnvFile(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var result []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.Contains(line, "=") {
			result = append(result, line)
		}
	}
	return result, nil
}

// defaultSystemDirs and defaultUserDirs are the directories the daemon
// searches (cmd/slinit resolveServiceDirs), in its order. They had
// drifted: the linter searched /usr/lib/slinit.d, which the daemon never
// loads from, and missed /run/slinit.d and /usr/local/lib/slinit.d, so a
// service there was reported "not found" — or a different file than the
// one slinit would run was checked.
func defaultSystemDirs() []string {
	return []string{"/etc/slinit.d", "/run/slinit.d", "/usr/local/lib/slinit.d", "/lib/slinit.d"}
}

func defaultUserDirs() []string {
	dirs := []string{}
	home := os.Getenv("HOME")
	if home == "" {
		home = "~"
	}
	defaultUserDir := filepath.Join(home, ".config", "slinit.d")
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		xdgDir := filepath.Join(xdg, "slinit.d")
		dirs = append(dirs, xdgDir)
		if xdgDir != defaultUserDir {
			dirs = append(dirs, defaultUserDir)
		}
	} else {
		dirs = append(dirs, defaultUserDir)
	}
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" {
		dirs = append(dirs, filepath.Join(rt, "slinit.d"))
	}
	dirs = append(dirs,
		"/etc/slinit.d/user",
		"/usr/lib/slinit.d/user",
		"/usr/local/lib/slinit.d/user",
	)
	return dirs
}

func printUsage() {
	fmt.Fprintln(stdout, `Usage: slinit-check [options] [service-name ...]

Configuration linter for slinit service files.

If no service names are given, "boot" is checked by default.

Options:
  -d, --services-dir <dir>   Service directory to search (can be repeated)
  -s, --system               Use system service directories
  -u, --user                 Use user service directories
  -n, --online               Query running daemon for service dirs and env
  -p, --socket-path <path>   Socket path for online mode
  -e, --env-file <file>      Load environment variables from file
  -h, --help                 Show this help message
      --version              Print the version and exit`)
}

const defaultSystemSocket = "/run/slinit.socket"

func resolveCheckSocketPath(userMode bool) string {
	if !userMode && os.Getuid() == 0 {
		return defaultSystemSocket
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		return xdg + "/slinitctl"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return defaultSystemSocket
	}
	return home + "/.slinitctl"
}

// queryDaemon connects to a running slinit instance and retrieves
// service directories and global environment.
func queryDaemon(socketPath string) ([]string, map[string]string, error) {
	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot connect to %s: %v", socketPath, err)
	}
	defer conn.Close()

	// Query service directories
	if err := control.WritePacket(conn, control.CmdQueryServiceDscDir, nil); err != nil {
		return nil, nil, fmt.Errorf("query service dirs: %v", err)
	}
	rply, payload, err := control.ReadPacket(conn)
	if err != nil {
		return nil, nil, fmt.Errorf("read service dirs reply: %v", err)
	}
	if rply != control.RplyServiceDscDir || len(payload) < 2 {
		return nil, nil, fmt.Errorf("unexpected reply for service dirs: %s", control.ReplyWord(rply))
	}

	count := int(binary.LittleEndian.Uint16(payload))
	off := 2
	var dirs []string
	for i := 0; i < count; i++ {
		if len(payload) < off+2 {
			break
		}
		dirLen := int(binary.LittleEndian.Uint16(payload[off:]))
		off += 2
		if len(payload) < off+dirLen {
			break
		}
		dirs = append(dirs, string(payload[off:off+dirLen]))
		off += dirLen
	}

	// Query global environment (handle=0)
	if err := control.WritePacket(conn, control.CmdGetAllEnv, control.EncodeHandle(0)); err != nil {
		return dirs, nil, fmt.Errorf("query env: %v", err)
	}
	rply, payload, err = control.ReadPacket(conn)
	if err != nil {
		return dirs, nil, fmt.Errorf("read env reply: %v", err)
	}
	if rply != control.RplyEnvList {
		return dirs, nil, fmt.Errorf("unexpected reply for env: %s", control.ReplyWord(rply))
	}

	env, err := control.DecodeEnvList(payload)
	if err != nil {
		return dirs, nil, fmt.Errorf("decode env: %v", err)
	}

	return dirs, env, nil
}

// detectCycles performs DFS-based cycle detection with pruning on the loaded
// service graph. Returns the number of cycles found (reports only the first).
// As the loader has it, a cycle is one of edges that all wait, or of edges
// that all hold: `wants: b` with `before: b` is neither.
func detectCycles(services []service.Service) int {
	if n := detectCyclesAlong(services, service.DependencyType.Waits); n != 0 {
		return n
	}
	return detectCyclesAlong(services, service.DependencyType.Holds)
}

// detectCyclesAlong is detectCycles for the edges of the types follow admits.
func detectCyclesAlong(services []service.Service, follow func(service.DependencyType) bool) int {
	type state int
	const (
		unvisited state = iota
		visiting
		cycleFree
	)

	states := make(map[string]state)
	for _, svc := range services {
		states[svc.Name()] = unvisited
	}

	svcMap := make(map[string]service.Service)
	for _, svc := range services {
		svcMap[svc.Name()] = svc
	}

	// DFS with explicit stack: (service, dep-index)
	type frame struct {
		svc   service.Service
		deps  []*service.ServiceDep
		index int
	}

	for _, root := range services {
		if states[root.Name()] != unvisited {
			continue
		}

		stack := []frame{{svc: root, deps: root.Record().Dependencies(), index: 0}}
		states[root.Name()] = visiting

		for len(stack) > 0 {
			top := &stack[len(stack)-1]

			if top.index >= len(top.deps) {
				// All deps processed — mark cycle-free
				states[top.svc.Name()] = cycleFree
				stack = stack[:len(stack)-1]
				if len(stack) > 0 {
					stack[len(stack)-1].index++
				}
				continue
			}

			dep := top.deps[top.index]
			if !follow(dep.DepType) {
				top.index++
				continue
			}
			depName := dep.To.Name()
			depState := states[depName]

			switch depState {
			case cycleFree:
				// Already known cycle-free — prune
				top.index++
			case visiting:
				// Found a cycle — report it
				fmt.Fprintf(stderr, "  ERROR: dependency cycle detected:\n")
				// Find cycle start in stack
				cycleStart := -1
				for i, f := range stack {
					if f.svc.Name() == depName {
						cycleStart = i
						break
					}
				}
				if cycleStart >= 0 {
					for i := cycleStart; i < len(stack); i++ {
						nextIdx := i + 1
						var nextName string
						if nextIdx < len(stack) {
							nextName = stack[nextIdx].svc.Name()
						} else {
							nextName = depName
						}
						fmt.Fprintf(stderr, "    %s -> %s\n", stack[i].svc.Name(), nextName)
					}
				}
				return 1
			case unvisited:
				depSvc := svcMap[depName]
				if depSvc == nil {
					top.index++
					continue
				}
				states[depName] = visiting
				stack = append(stack, frame{svc: depSvc, deps: depSvc.Record().Dependencies(), index: 0})
			}
		}
	}

	return 0
}

// checkDepthLimits computes the maximum dependency depth for each service
// using BFS (topological order) and reports any that exceed MaxDepDepth.
func checkDepthLimits(services []service.Service) int {
	svcMap := make(map[string]service.Service)
	inDegree := make(map[string]int)
	depth := make(map[string]int)

	for _, svc := range services {
		name := svc.Name()
		svcMap[name] = svc
		inDegree[name] = 0
		depth[name] = 0
	}

	// Count in-degree (only regular/milestone/waits-for deps; a wants: adds no depth
	// and may close a loop with an ordering edge)
	for _, svc := range services {
		for _, dep := range svc.Record().Dependencies() {
			dt := dep.DepType
			if !dt.Holds() || !dt.Waits() {
				continue
			}
			if _, ok := inDegree[dep.To.Name()]; ok {
				inDegree[dep.To.Name()]++
			}
		}
	}

	// BFS from roots (in-degree 0)
	var queue []service.Service
	for _, svc := range services {
		if inDegree[svc.Name()] == 0 {
			queue = append(queue, svc)
		}
	}

	errors := 0
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		for _, dep := range cur.Record().Dependencies() {
			dt := dep.DepType
			if !dt.Holds() || !dt.Waits() {
				continue
			}
			depName := dep.To.Name()
			newDepth := depth[cur.Name()] + 1
			if newDepth > depth[depName] {
				depth[depName] = newDepth
			}
			inDegree[depName]--
			if inDegree[depName] == 0 {
				if newDepth > config.MaxDepDepth {
					fmt.Fprintf(stderr, "  ERROR: service '%s' exceeds maximum dependency depth (%d)\n",
						depName, config.MaxDepDepth)
					errors++
				}
				queue = append(queue, svcMap[depName])
			}
		}
	}

	return errors
}

// checkRunAs reports a run-as the service could not start with. One
// with no user, or more than one group, never resolves: an error. A
// user or group this host lacks may exist where the service runs: a
// warning. Returns (errors, warnings).
func checkRunAs(desc *config.ServiceDescription, name string) (int, int) {
	if desc.RunAs == "" {
		return 0, 0
	}
	user, group, _ := strings.Cut(desc.RunAs, ":")
	if strings.TrimSpace(user) == "" || strings.Contains(group, ":") {
		fmt.Fprintf(stderr, "  ERROR [%s]: run-as %q is not user[:group] — the service cannot start "+
			"(more groups go in supplementary-groups)\n", name, desc.RunAs)
		return 1, 0
	}
	uid, gid, err := process.ResolveRunAs(desc.RunAs)
	if err != nil {
		fmt.Fprintf(stderr, "  WARNING [%s]: %v — the service cannot start until it resolves\n", name, err)
		return 0, 1
	}
	if desc.DynamicUser {
		return 0, 0 // the dynamic UID wins at runtime
	}
	return 0, checkRunAsInPool(name, desc.RunAs, uid, gid)
}

// protectedHardlinksPath is the fs.protected_hardlinks sysctl of the
// machine checked; a variable for the tests.
var protectedHardlinksPath = "/proc/sys/fs/protected_hardlinks"

// checkProtectedHardlinks warns about a dynamic-user service on a
// machine where fs.protected_hardlinks is 0: any user can then hard-link
// a file it cannot read into a directory it owns, a dynamic-user
// service into its state directory. slinit leaves a file with a link
// outside the directory with the owner it has, but what the link is
// for is the service's to say, and the files stay behind. A sysctl
// that cannot be read says nothing. Returns the number of warnings.
func checkProtectedHardlinks(desc *config.ServiceDescription, name string) int {
	if !desc.DynamicUser {
		return 0
	}
	b, err := os.ReadFile(protectedHardlinksPath)
	if err != nil || strings.TrimSpace(string(b)) != "0" {
		return 0
	}
	fmt.Fprintf(stderr, "  WARNING [%s]: dynamic-user = yes and fs.protected_hardlinks is 0 on this machine: "+
		"the service can hard-link other users' files into its directories; slinit does not give such a file "+
		"to the directory's next owner, but leaves it there and warns at each start that finds one. "+
		"Set fs.protected_hardlinks = 1 (slinit-service(5), dynamic-user)\n", name)
	return 1
}

// checkRunAsInPool warns about a run-as whose UID or GID lies in the
// dynamic-user range: the pool hands those IDs to dynamic-user services,
// which then own this service's files, and slinit takes a directory
// owned by such an ID for one a dynamic-user service left. Returns the
// number of warnings.
func checkRunAsInPool(name, spec string, uid, gid uint32) int {
	lo, hi := service.DynamicUIDRange()
	in := func(id uint32) bool { return id >= lo && id <= hi }
	if !in(uid) && !in(gid) {
		return 0
	}
	fmt.Fprintf(stderr, "  WARNING [%s]: run-as %q resolves to %d:%d, inside the dynamic-user range (%d-%d): "+
		"a dynamic-user service may be given the same ID, and a directory that ID owns is taken for one "+
		"a dynamic-user service left; move the account out of the range (slinit-service(5), dynamic-user)\n",
		name, spec, uid, gid, lo, hi)
	return 1
}

// checkStrictRun warns about a pid-file the daemon cannot write: under
// protect-system=strict /run is read-only (since 4.6.0, as in systemd
// 263) except for the service's runtime-directory and its
// read-write-paths, and a forking daemon writing its pid file elsewhere
// in /run fails to start. Returns the number of warnings.
func checkStrictRun(desc *config.ServiceDescription, name string) int {
	if desc.ProtectSystem != "strict" || desc.PIDFile == "" {
		return 0
	}
	pid := filepath.Clean(desc.PIDFile)
	if !strings.HasPrefix(pid, "/run/") && !strings.HasPrefix(pid, "/var/run/") {
		return 0
	}
	pid = strings.Replace(pid, "/var/run/", "/run/", 1)
	under := func(dir string) bool {
		dir = filepath.Clean(dir)
		return pid == dir || strings.HasPrefix(pid, dir+"/")
	}
	for _, d := range desc.RuntimeDirs {
		if under(filepath.Join("/run", d)) {
			return 0
		}
	}
	for _, d := range desc.ReadWritePaths {
		if under(strings.Replace(filepath.Clean(strings.TrimPrefix(d, "-")), "/var/run", "/run", 1)) {
			return 0
		}
	}
	fmt.Fprintf(stderr, "  WARNING [%s]: pid-file %s is under /run, which protect-system = strict "+
		"makes read-only: add a runtime-directory for it, or a read-write-paths entry\n", name, desc.PIDFile)
	return 1
}

// checkReloadNotify warns about reload-notify with nothing to ask for a
// reload: no reload-signal and no reload-command. slinitctl reload-signal
// is then refused, and the setting does nothing.
func checkReloadNotify(desc *config.ServiceDescription, name string) int {
	if !desc.ReloadNotify || desc.ReloadSignal != 0 || len(desc.ReloadCommand) > 0 {
		return 0
	}
	fmt.Fprintf(stderr, "  WARNING [%s]: reload-notify is set, but there is no reload-signal or "+
		"reload-command to ask the service to reload\n", name)
	return 1
}

// checkDelegateSubgroup warns about a delegate-subgroup that does
// nothing: without delegate the main process starts in the service's
// cgroup, as systemd ignores DelegateSubgroup= without Delegate=.
func checkDelegateSubgroup(desc *config.ServiceDescription, name string) int {
	if desc.DelegateSubgroup == "" || desc.Delegate {
		return 0
	}
	fmt.Fprintf(stderr, "  WARNING [%s]: delegate-subgroup = %s does nothing without delegate\n",
		name, desc.DelegateSubgroup)
	return 1
}

// checkReloadPost warns about a reload-post-command with no reload for
// it to follow: no reload-signal and no reload-command, so slinitctl
// reload-signal is refused and the command never runs.
func checkReloadPost(desc *config.ServiceDescription, name string) int {
	if len(desc.ReloadPostCommand) == 0 || desc.ReloadSignal != 0 || len(desc.ReloadCommand) > 0 {
		return 0
	}
	fmt.Fprintf(stderr, "  WARNING [%s]: reload-post-command never runs: there is no reload-signal or "+
		"reload-command to reload the service with\n", name)
	return 1
}

// checkJobTimeoutAction warns about a job-timeout-action that can never
// fire (no job-timeout-sec) and a job-timeout-reboot-argument with no
// reboot to pass it to.
func checkJobTimeoutAction(desc *config.ServiceDescription, name string) int {
	warns := 0
	if desc.JobTimeoutAction != service.ActionNone && desc.JobTimeoutSec <= 0 && desc.JobRunningTimeoutSec <= 0 {
		fmt.Fprintf(stderr, "  WARNING [%s]: job-timeout-action = %s never fires: there is no job-timeout-sec "+
			"or job-running-timeout-sec\n", name, desc.JobTimeoutAction)
		warns++
	}
	if desc.JobTimeoutRebootArgument != "" && desc.JobTimeoutAction != service.ActionReboot {
		fmt.Fprintf(stderr, "  WARNING [%s]: job-timeout-reboot-argument is set, but job-timeout-action is not reboot\n", name)
		warns++
	}
	return warns
}

// checkPressureExport warns about a *-pressure-export = yes that exports
// nothing: the service has no cgroup of its own, or names one that is
// not its alone (the root or a slice directory). A cgroup another
// service shares is only seen at start, where the daemon skips it too.
func checkPressureExport(desc *config.ServiceDescription, name string) int {
	yes := []string{}
	for key, e := range map[string]service.PressureExport{
		"memory-pressure-export": desc.MemoryPressureExport,
		"cpu-pressure-export":    desc.CPUPressureExport,
		"io-pressure-export":     desc.IOPressureExport,
	} {
		if e == service.PressureExportYes {
			yes = append(yes, key)
		}
	}
	if len(yes) == 0 {
		return 0
	}
	sort.Strings(yes)
	why := ""
	switch p := filepath.Clean(desc.CgroupPath); {
	case desc.CgroupPath == "" && desc.Slice == "":
		why = "the service has no cgroup of its own (slice or cgroup)"
	case desc.CgroupPath != "" && (p == "/sys/fs/cgroup" || strings.HasSuffix(filepath.Base(p), ".slice")):
		why = fmt.Sprintf("cgroup = %s is not the service's alone", desc.CgroupPath)
	default:
		return 0
	}
	fmt.Fprintf(stderr, "  WARNING [%s]: %s = yes exports nothing: %s\n", name, strings.Join(yes, ", "), why)
	return 1
}

// checkNamespaceConfig validates namespace-related settings for consistency.
// Returns (errors, warnings).
func checkNamespaceConfig(desc *config.ServiceDescription, name string) (int, int) {
	var errors, warnings int

	hasAnyNS := desc.NamespacePID || desc.NamespaceMount || desc.NamespaceNet ||
		desc.NamespaceUTS || desc.NamespaceIPC || desc.NamespaceUser || desc.NamespaceCgroup

	// UID/GID maps without namespace-user is an error
	if len(desc.NamespaceUidMap) > 0 && !desc.NamespaceUser {
		fmt.Fprintf(stderr, "  ERROR [%s]: namespace-uid-map set but namespace-user is not enabled\n", name)
		errors++
	}
	if len(desc.NamespaceGidMap) > 0 && !desc.NamespaceUser {
		fmt.Fprintf(stderr, "  ERROR [%s]: namespace-gid-map set but namespace-user is not enabled\n", name)
		errors++
	}

	// User namespace without explicit UID/GID maps — warn (will use default 1:1)
	if desc.NamespaceUser && len(desc.NamespaceUidMap) == 0 {
		fmt.Fprintf(stderr, "  WARNING [%s]: namespace-user enabled without namespace-uid-map (default 1:1 mapping will be used)\n", name)
		warnings++
	}
	if desc.NamespaceUser && len(desc.NamespaceGidMap) == 0 {
		fmt.Fprintf(stderr, "  WARNING [%s]: namespace-user enabled without namespace-gid-map (default 1:1 mapping will be used)\n", name)
		warnings++
	}

	// PID namespace without mount namespace — warn (can't mount new /proc)
	if desc.NamespacePID && !desc.NamespaceMount {
		fmt.Fprintf(stderr, "  WARNING [%s]: namespace-pid without namespace-mount — process won't have isolated /proc\n", name)
		warnings++
	}

	// Overlapping UID/GID ranges — check for overlaps within the map list
	if len(desc.NamespaceUidMap) > 1 {
		if overlap := findMappingOverlap(desc.NamespaceUidMap); overlap != "" {
			fmt.Fprintf(stderr, "  ERROR [%s]: namespace-uid-map: overlapping container ID ranges: %s\n", name, overlap)
			errors++
		}
	}
	if len(desc.NamespaceGidMap) > 1 {
		if overlap := findMappingOverlap(desc.NamespaceGidMap); overlap != "" {
			fmt.Fprintf(stderr, "  ERROR [%s]: namespace-gid-map: overlapping container ID ranges: %s\n", name, overlap)
			errors++
		}
	}

	// Namespace flags on internal/triggered services make no sense
	if hasAnyNS && (desc.Type == service.TypeInternal || desc.Type == service.TypeTriggered) {
		fmt.Fprintf(stderr, "  WARNING [%s]: namespace settings on %s service have no effect (no process is forked)\n",
			name, desc.Type)
		warnings++
	}

	return errors, warnings
}

// findMappingOverlap checks if any two ID mappings have overlapping container ID ranges.
// Returns a description of the first overlap found, or "" if none.
func findMappingOverlap(maps []config.IDMapping) string {
	for i := 0; i < len(maps); i++ {
		for j := i + 1; j < len(maps); j++ {
			a, b := maps[i], maps[j]
			aEnd := a.ContainerID + a.Size
			bEnd := b.ContainerID + b.Size
			if a.ContainerID < bEnd && b.ContainerID < aEnd {
				return fmt.Sprintf("%d:%d:%d overlaps with %d:%d:%d",
					a.ContainerID, a.HostID, a.Size,
					b.ContainerID, b.HostID, b.Size)
			}
		}
	}
	return ""
}

func fatal(format string, args ...interface{}) {
	fmt.Fprintf(stderr, "slinit-check: "+format+"\n", args...)
	os.Exit(2)
}

// dirOwner is the UID that owns the directory at path, not following a
// link; false when there is none.
func dirOwner(path string) (uint32, bool) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.IsDir() {
		return 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Uid, true
}

// configDirsOfPool are the directories among dirs that a UID in the
// dynamic-user range owns: left to it by a start of slinit 4.15 to
// 4.17 (and then taken back only by a dynamic-user start of a service
// naming them), or an account's that happens to lie in the range.
func configDirsOfPool(dirs []string, owner func(string) (uint32, bool)) []string {
	lo, hi := service.DynamicUIDRange()
	var out []string
	for _, d := range dirs {
		if uid, ok := owner(d); ok && uid >= lo && uid <= hi {
			out = append(out, d)
		}
	}
	return out
}

// configDirsPending are the directories among dirs that carry the mark
// of a restore that did not finish.
func configDirsPending(dirs []string, pending func(string) bool) []string {
	var out []string
	for _, d := range dirs {
		if pending(d) {
			out = append(out, d)
		}
	}
	return out
}
