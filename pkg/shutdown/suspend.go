package shutdown

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// powerStatePath is the sysfs entry the kernel exposes for suspend /
// standby / freeze / hibernate. Overridable for tests.
var powerStatePath = "/sys/power/state"

// suspendAllowedStates lists the kernel-defined values we accept
// straight through. Passing anything else risks a stray write to
// sysfs; the /sys/power/state parser rejects unknown strings with
// EINVAL, but validating upfront gives a clearer error message.
// Ordering matches Documentation/admin-guide/pm/sleep-states.rst.
var suspendAllowedStates = map[string]struct{}{
	"freeze":  {}, // suspend-to-idle (s2idle)
	"standby": {}, // power-on suspend
	"mem":     {}, // suspend-to-RAM (s3)
	"disk":    {}, // hibernate (s4). Does not return on success.
	// hybrid is not a kernel token: it is hibernation with
	// /sys/power/disk set to "suspend", so the kernel writes the image
	// and then suspends to RAM instead of powering off. The machine
	// wakes from RAM if the battery lasts, from the image if not.
	"hybrid": {},
}

// powerDiskPath is the hibernation mode selector. A var for tests.
var powerDiskPath = "/sys/power/disk"

// sleepHookPaths is where a pre/post sleep hook is looked for, first
// match wins. Same shape as shutdownHookPaths: slinit's own hook is one
// file. The directories systemd and elogind run, which packages install
// into, are run as well (sleepHookDirs).
// sleepHookTimeout bounds one run of the sleep hook. The value is the
// shutdown hook's; a var for tests.
var sleepHookTimeout = EmergencyShutdownTimeout

var sleepHookPaths = []string{
	"/etc/slinit/sleep-hook",
	"/lib/slinit/sleep-hook",
}

// Suspend writes `state` to /sys/power/state, putting the system to
// sleep. Blocks until wake for freeze/standby/mem; returns EINVAL if
// the state isn't supported by the kernel or the request is
// malformed. finit-parity for `initctl suspend`. Callers: the
// CmdSuspend control handler in pkg/control.
//
// The sleep hook runs before the write and again after the kernel
// returns, which for suspend-to-RAM is after the machine has woken. A
// nil logger silences the hook's own output but still runs it.
//
// This is the one place the kernel write happens, so it is also the one
// place the hook can be guaranteed to bracket it — slinit-logind routes
// its D-Bus Suspend() through here rather than writing sysfs itself, so
// a lid close and `slinitctl suspend` get the same hooks.
func Suspend(state string, logger *logging.Logger) error {
	return SuspendUsing(state, nil, logger)
}

// suspendBusy says why the machine may not be put to sleep now; see
// SetSuspendBusy.
var suspendBusy = func() error { return nil }

// SetSuspendBusy sets what Suspend and SuspendUsing ask, before they do
// anything and again before each step that may be the sleep, whether the
// machine may: f
// returns why not, or nil. To be called before the first of them.
func SetSuspendBusy(f func() error) { suspendBusy = f }

// SuspendUsing is Suspend with elogind's SuspendByUsing= and
// HibernateByUsing=: between the sleep hooks, each program in using is
// run in turn instead of the kernel write until one exits 0, and the
// state is written only when none does (runSleepTools). The hooks, the
// hybrid disk mode and the checks are Suspend's. A program that is not
// an absolute clean path is refused before anything runs.
func SuspendUsing(state string, using []string, logger *logging.Logger) error {
	if err := suspendBusy(); err != nil {
		return err
	}
	for _, p := range using {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return fmt.Errorf("suspend: program %q is not an absolute path", p)
		}
	}
	state = strings.TrimSpace(state)
	if state == "" {
		state = "mem"
	}
	if _, ok := suspendAllowedStates[state]; !ok {
		return fmt.Errorf("suspend: unknown state %q (want freeze|standby|mem|disk|hybrid)", state)
	}
	kernelState := state
	if state == "hybrid" {
		kernelState = "disk"
	}
	// Read supported states to give a specific error when the
	// kernel isn't configured for the requested mode (e.g. mem on
	// a board without S3 support). Best-effort: if the read fails,
	// fall through to the write and let the kernel produce EINVAL.
	if data, err := os.ReadFile(powerStatePath); err == nil {
		if !stateIsSupported(kernelState, string(data)) {
			return fmt.Errorf("suspend: kernel does not support %q (supported: %q)",
				state, strings.TrimSpace(string(data)))
		}
	}
	if state == "hybrid" {
		restore, err := setDiskMode("suspend")
		if err != nil {
			return fmt.Errorf("suspend: hybrid sleep: %w", err)
		}
		defer func() {
			// Left at "suspend", every later plain hibernate would be a
			// hybrid sleep and drain the battery: say so loudly.
			if err := restore(); err != nil && logger != nil {
				logger.Error("hybrid sleep: cannot restore the hibernation mode: %v", err)
			}
		}()
	}
	runSleepHook("pre", state, logger)
	runSleepHookDirs("pre", state, logger)
	// A shutdown may have begun while the hooks ran.
	slept, err := false, suspendBusy()
	if err == nil {
		slept, err = runSleepTools(using, state, logger)
	}
	if !slept && err == nil {
		// Or while the programs did, for minutes each.
		err = suspendBusy()
	}
	if !slept && err == nil {
		if err = os.WriteFile(powerStatePath, []byte(kernelState), 0); err != nil {
			err = fmt.Errorf("suspend: write %s: %w", powerStatePath, err)
		}
	}
	// The post hooks run even when the write failed, so a pre hook that
	// stopped something always gets its counterpart. Scripts tell the
	// two apart by $1.
	runSleepHookDirs("post", state, logger)
	runSleepHook("post", state, logger)
	return err
}

// sleepToolTimeout bounds one program of SuspendUsing. It is awake time:
// Go's timers run on CLOCK_MONOTONIC, which stops while the machine is
// suspended, so the sleep itself does not count; writing a hibernation
// image does, hence minutes. A var for tests.
var sleepToolTimeout = 5 * time.Minute

// runSleepTools runs elogind's SuspendByUsing= / HibernateByUsing=
// programs (sleep.c, execute_external): each in turn, with no arguments,
// until one exits 0, which is the sleep done (slept). One that fails, or
// that PID 1 will not run (hookFileTrusted, as the hooks: owned by root
// and writable by no one else, nor its directory), is logged and the
// next tried; none left, the caller writes the state, as elogind does.
//
// One that outlives sleepToolTimeout is killed and the sleep fails (err)
// with nothing more tried: whether it slept before it hung cannot be
// known, and writing the state after one that did would put a machine
// just woken straight back to sleep. elogind waits for ever.
//
// Each runs as the hooks do: no shell, stdin /dev/null, its output
// logged, no descriptor of PID 1's but the standard three (every other
// one is close-on-exec), SYSTEMD_SLEEP_ACTION set as for the hooks.
func runSleepTools(using []string, state string, logger *logging.Logger) (slept bool, err error) {
	op := sleepOperationArg(state)
	for _, tool := range using {
		if _, why := sleepToolTrusted(tool); why != "" {
			if logger != nil {
				logger.Error("suspend: not running %s: %s", tool, why)
			}
			continue
		}
		if logger != nil {
			logger.Notice("suspend: running %s to %s", tool, op)
		}
		// Run by the name as configured, as elogind's execlp runs it:
		// pm-suspend and pm-hibernate are links to pm-action, which picks
		// the action from its own name, and a script's $0 is the path
		// given to execve. Every link on the way and every directory
		// above them is root's (sleepToolTrusted), so nothing can be
		// swapped between the check and the exec.
		r := runHookScript(tool, nil, sleepToolTimeout, "SYSTEMD_SLEEP_ACTION="+op)
		logHookResult(tool, r, logger)
		if r.timedOut {
			return false, fmt.Errorf("suspend: %s did not finish within %s; not writing %s", tool, sleepToolTimeout, powerStatePath)
		}
		if r.err == nil {
			return true, nil
		}
	}
	if len(using) > 0 && logger != nil {
		logger.Notice("suspend: no program put the machine to sleep; writing %s", powerStatePath)
	}
	return false, nil
}

// sleepToolUntrusted is sleepToolTrusted's reason alone.
func sleepToolUntrusted(tool string) string {
	_, why := sleepToolTrusted(tool)
	return why
}

// sleepToolTrusted resolves a SuspendUsing program and says why PID 1
// will not run it, or "" with the file it resolves to. As the hooks: an
// executable regular file owned by root and writable by no one else.
// And nobody else may be able to replace it: every directory on the way
// to it - each ancestor of the path as given, of every symbolic link
// followed, and of the file it ends at, up to / - must be root's and not
// writable by group or others, unless sticky (a user can then add
// entries there, but not rename or remove root's). Checking only the
// file's own directory let a user who could write a grandparent rename
// the directory under it and put a program of their own in its place,
// which PID 1 would then run as root. Every link followed must be root's
// as well, and a relative one is resolved from its real directory, as
// the kernel does. The program is then run by the name it was given
// (its $0), which nobody but root can now redirect.
func sleepToolTrusted(tool string) (string, string) {
	real, why := resolveTrusted(tool)
	if why != "" {
		return "", why
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err.Error()
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", "not an executable file"
	}
	if !hookFileTrusted(filepath.Dir(real), info) {
		return "", "not owned by root, or writable by others"
	}
	// Ownership means nothing on a filesystem a user supplied: a FUSE
	// mount reports whatever its daemon says, and an image a user had
	// mounted (udisks) holds whatever owners they wrote. Both are mounted
	// nosuid, as user mounts always are; the system's programs are not.
	if why := fsUntrusted(real, false); why != "" {
		return "", why
	}
	return real, ""
}

// fsUntrusted says why the filesystem path is on cannot be trusted, or
// "": procfs (dir: any path through it - its magic links, such as
// /proc/<pid>/root, jump where their text does not say, so the walk
// would check one file and the kernel run another), FUSE, or for the
// file itself a nosuid mount.
func fsUntrusted(path string, dir bool) string {
	st, err := fsStat(path)
	if err != nil {
		return err.Error()
	}
	switch {
	case st.Type == unix.PROC_SUPER_MAGIC:
		return fmt.Sprintf("%s is on procfs", path)
	case st.Type == unix.FUSE_SUPER_MAGIC:
		return fmt.Sprintf("%s is on a FUSE filesystem", path)
	case !dir && st.Flags&unix.ST_NOSUID != 0:
		return fmt.Sprintf("%s is on a filesystem mounted nosuid, as user mounts are", path)
	}
	return ""
}

// fsStat is statfs(2); a variable for the tests.
var fsStat = realFsStat

func realFsStat(path string) (unix.Statfs_t, error) {
	var st unix.Statfs_t
	err := unix.Statfs(path, &st)
	return st, err
}

// resolveTrusted resolves path one component at a time, as the kernel
// does when it is executed, and says why it cannot be trusted, or ""
// with the file it ends at. Every directory traversed must pass
// dirTrusted, and every symbolic link met - a directory one in the
// middle of the path included - must pass linkTrusted, its target taking
// the place of the link in what is left of the path; ".." climbs from
// the real directory reached so far, never lexically. The program is
// then executed by the path as given, which the kernel resolves through
// the same links and directories: none of them can be changed by anyone
// but root in between. Checking only the final component's link, or
// resolving a link target's ".." lexically, let a user who owns a
// directory link (in a sticky directory) or a link in the middle point
// PID 1 at a program of their own between the check and the exec.
func resolveTrusted(path string) (string, string) {
	const maxLinks = 40
	if !filepath.IsAbs(path) {
		return "", "not an absolute path"
	}
	fi, err := os.Stat("/")
	if err != nil || !dirTrusted(fi) {
		return "", "not owned by root, or writable by others: /"
	}
	cur := "/"
	rest := strings.Split(path, "/")
	links := 0
	for len(rest) > 0 {
		c := rest[0]
		rest = rest[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur) // cur is a real directory: no link in it
			continue
		}
		next := filepath.Join(cur, c)
		li, err := os.Lstat(next)
		if err != nil {
			return "", err.Error()
		}
		if li.Mode()&os.ModeSymlink != 0 {
			if links++; links > maxLinks {
				return "", "too many levels of symbolic links"
			}
			if !linkTrusted(li) {
				return "", fmt.Sprintf("the symbolic link %s is not root's", next)
			}
			t, err := os.Readlink(next)
			if err != nil {
				return "", err.Error()
			}
			if filepath.IsAbs(t) {
				cur = "/"
			}
			rest = append(strings.Split(t, "/"), rest...)
			continue
		}
		if len(rest) == 0 || allEmpty(rest) {
			// A trailing "/" (or "/.") names a directory, as the kernel
			// takes it: on a file it fails at exec, so it is refused here.
			if len(rest) > 0 && !li.IsDir() {
				return "", fmt.Sprintf("%s is not a directory", next)
			}
			return next, "" // the file itself: checked by the caller
		}
		if !li.IsDir() {
			return "", fmt.Sprintf("%s is not a directory", next)
		}
		if !dirTrusted(li) {
			return "", fmt.Sprintf("not owned by root, or writable by others: %s", next)
		}
		if why := fsUntrusted(next, true); why != "" {
			return "", why
		}
		cur = next
	}
	return "", "the path names a directory"
}

// allEmpty reports whether the components left are only "" and ".".
func allEmpty(rest []string) bool {
	for _, c := range rest {
		if c != "" && c != "." {
			return false
		}
	}
	return true
}

// linkTrusted is the check on each symbolic link followed to a sleep
// tool: root's. A variable for the tests, as dirTrusted.
var linkTrusted = func(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == 0
}

// dirTrusted is the check on each directory above a sleep tool; a
// variable for the tests, which run as a user in temporary directories.
var dirTrusted = func(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == 0 && (fi.Mode().Perm()&0o022 == 0 || fi.Mode()&os.ModeSticky != 0)
}

// sleepOperationArg maps a kernel sleep state to the operation name
// systemd passes its system-sleep scripts, so a script copied from
// /usr/lib/systemd/system-sleep/ reads the argument it expects.
func sleepOperationArg(state string) string {
	switch state {
	case "disk":
		return "hibernate"
	case "hybrid":
		return "hybrid-sleep"
	}
	return "suspend"
}

// setDiskMode selects a hibernation mode in /sys/power/disk and returns
// what puts the previous one back. The file lists the modes the kernel
// offers with the current one in brackets, "[platform] shutdown reboot
// suspend"; a mode it does not list is refused here rather than by an
// EINVAL from the write.
func setDiskMode(mode string) (func() error, error) {
	b, err := os.ReadFile(powerDiskPath)
	if err != nil {
		return nil, err
	}
	prev, offered := "", false
	for _, tok := range strings.Fields(string(b)) {
		name := strings.Trim(tok, "[]")
		if name == mode {
			offered = true
		}
		if strings.HasPrefix(tok, "[") {
			prev = name
		}
	}
	if !offered {
		return nil, fmt.Errorf("kernel offers no %q hibernation mode (%s)", mode, strings.TrimSpace(string(b)))
	}
	if err := os.WriteFile(powerDiskPath, []byte(mode), 0); err != nil {
		return nil, err
	}
	return func() error {
		if prev != "" && prev != mode {
			return os.WriteFile(powerDiskPath, []byte(prev), 0)
		}
		return nil
	}, nil
}

// runSleepHook invokes the sleep hook as `hook <phase> <operation>
// <state>`: phase is "pre" or "post", operation is systemd's vocabulary
// for script compatibility, and state is the raw kernel token for
// scripts that need to tell s2idle from S3.
//
// A failing hook is logged and otherwise ignored, matching systemd. The
// alternative — aborting the suspend — is worse on the hardware this is
// for: a laptop whose lid is shut and which then stays awake because a
// script exited non-zero cooks itself in a bag.
func runSleepHook(phase, state string, logger *logging.Logger) {
	var hookPath string
	for _, path := range sleepHookPaths {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			continue
		}
		hookPath = path
		break
	}
	if hookPath == "" {
		return
	}

	op := sleepOperationArg(state)
	if logger != nil {
		logger.Notice("Running sleep hook: %s %s %s %s", hookPath, phase, op, state)
	}

	// Bounded as the shutdown hook is: the hook gets sleepHookTimeout,
	// and WaitDelay stops a child it leaves running from holding the
	// output pipe — Wait waits for EOF on it, so a background child
	// otherwise held the suspend for as long as it lived.
	ctx, cancel := context.WithTimeout(context.Background(), sleepHookTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, hookPath, phase, op, state)
	ownProcessGroup(cmd)
	cmd.Env = append(os.Environ(), "SYSTEMD_SLEEP_ACTION="+op)
	cmd.WaitDelay = 2 * time.Second
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	err := process.RunAdhoc(cmd)
	if errors.Is(err, exec.ErrWaitDelay) {
		// The hook itself exited 0; only its output pipe outlived it.
		err = nil
	} else if ctx.Err() != nil {
		err = fmt.Errorf("killed after %s: %w", sleepHookTimeout, err)
	}

	if logger != nil {
		for _, line := range bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n")) {
			if len(line) > 0 {
				logger.Info("sleep-hook: %s", string(line))
			}
		}
		if err != nil {
			logger.Error("Sleep hook %s failed: %v (continuing — a stuck "+
				"suspend is worse than a failed script)", phase, err)
		}
	}
}

// sleepHookDirs are systemd's and elogind's system-sleep directories.
// Packages drop scripts there (tlp and nvidia ship one for elogind on
// Void, in /usr/libexec/elogind/system-sleep), and with elogind gone
// nothing ran them: a laptop
// suspended without its power-management script being told. Each is run
// as systemd runs it — `script pre|post OPERATION` — after the slinit
// hook on the way down and before it on the way up. A name in /etc
// overrides the same name in /usr/lib, as in systemd, and an empty or
// /dev/null-linked file there masks it.
var sleepHookDirs = []string{
	"/etc/elogind/system-sleep",
	"/etc/systemd/system-sleep",
	"/usr/libexec/elogind/system-sleep", // Void's elogind: rootlibexecdir
	"/usr/lib/elogind/system-sleep",
	"/usr/lib/systemd/system-sleep",
}

// backupSuffixes are the leftovers systemd's hidden_or_backup_file skips:
// an editor's or a package manager's copy is not a script to run.
var backupSuffixes = []string{
	"~", ".rpmnew", ".rpmsave", ".rpmorig", ".dpkg-old", ".dpkg-new",
	".dpkg-tmp", ".dpkg-dist", ".dpkg-bak", ".dpkg-backup", ".dpkg-remove",
	".ucf-new", ".ucf-old", ".ucf-dist", ".swp", ".bak", ".old", ".new",
}

// hookFileTrusted reports whether PID 1 may run a hook it found: owned
// by root and writable by no one else, as is the directory it is in.
// They run as root, so one a user could edit is that user running code
// as root. systemd does not check this; a hook refused here is logged.
var hookFileTrusted = trustedHook

func trustedHook(dir string, info os.FileInfo) bool {
	trusted := func(fi os.FileInfo) bool {
		st, ok := fi.Sys().(*syscall.Stat_t)
		return ok && st.Uid == 0 && fi.Mode().Perm()&0o022 == 0
	}
	di, err := os.Stat(dir)
	return err == nil && trusted(di) && trusted(info)
}

// hookDirScripts lists the executables in dirs by name, the first
// directory holding a name winning, sorted by name. A file that is
// empty, a link to /dev/null, or not an executable regular file masks
// the name without running; hidden and backup files are not scripts;
// one not owned by root, or writable by others, is refused.
func hookDirScripts(dirs []string) []string {
	seen := map[string]bool{}
	var names []string
	byName := map[string]string{}
	for _, d := range dirs {
		ents, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range ents {
			name := e.Name()
			if seen[name] || strings.HasPrefix(name, ".") || isBackupName(name) {
				continue
			}
			seen[name] = true
			path := filepath.Join(d, name)
			if t, err := os.Readlink(path); err == nil && t == "/dev/null" {
				continue
			}
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Mode().Perm()&0o111 == 0 {
				continue
			}
			// Judged as a SuspendUsing program is (sleepToolTrusted): every
			// directory and link on the way to the file it ends at is
			// root's, and so are the file and its directory. The hook is
			// run by this path, which the kernel resolves again; checking
			// only the hook directory and the target's own directory let a
			// user who owned a directory further along (vendor software
			// under /opt chowned to its user) swap the program in between.
			if !hookFileTrusted(d, info) {
				fmt.Fprintf(os.Stderr, "slinit: refusing hook %s: not owned by root, or writable by others\n", path)
				continue
			}
			if _, why := sleepToolTrusted(path); why != "" {
				fmt.Fprintf(os.Stderr, "slinit: refusing hook %s: %s\n", path, why)
				continue
			}
			names = append(names, name)
			byName[name] = path
		}
	}
	sort.Strings(names)
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = byName[n]
	}
	return out
}

// hookResult is what one hook printed and how it ended.
type hookResult struct {
	output   []byte
	err      error
	timedOut bool // killed at the timeout
}

// runHookScript runs one hook with args, bounded by timeout; a failure
// is never fatal to what it hooks. Logging is the caller's, so hooks run
// side by side log in order.
func runHookScript(path string, args []string, timeout time.Duration, env ...string) hookResult {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	ownProcessGroup(cmd)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.WaitDelay = 2 * time.Second
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	err := process.RunAdhoc(cmd)
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	} else if ctx.Err() != nil {
		err = fmt.Errorf("killed after %s: %w", timeout, err)
	}
	return hookResult{output.Bytes(), err, ctx.Err() != nil && err != nil}
}

// logHookResult logs one hook's output and any failure.
func logHookResult(path string, r hookResult, logger *logging.Logger) {
	if logger == nil {
		return
	}
	for _, line := range bytes.Split(bytes.TrimSpace(r.output), []byte("\n")) {
		if len(line) > 0 {
			logger.Info("%s: %s", filepath.Base(path), string(line))
		}
	}
	if r.err != nil {
		logger.Error("%s failed: %v (continuing)", path, r.err)
	}
}

func isBackupName(name string) bool {
	for _, suf := range backupSuffixes {
		if strings.HasSuffix(name, suf) {
			return true
		}
	}
	return false
}

// runHookDir runs scripts with args side by side under one budget, as
// systemd's execute_directories does for these directories
// (EXEC_DIR_PARALLEL, one alarm for the pass): a hung script neither
// holds a lid-shut laptop awake, or a reboot, past the limit, nor keeps
// the scripts after it from running. Output is logged in script order
// once all have ended.
func runHookDir(scripts, args []string, budget time.Duration, logger *logging.Logger, env ...string) {
	if len(scripts) == 0 {
		return
	}
	if logger != nil {
		for _, path := range scripts {
			logger.Notice("Running %s %s", path, strings.Join(args, " "))
		}
	}
	results := make([]hookResult, len(scripts))
	var wg sync.WaitGroup
	for i, path := range scripts {
		wg.Add(1)
		crashguard.Go("shutdown.runHookDir", func() {
			defer wg.Done()
			results[i] = runHookScript(path, args, budget, env...)
		})
	}
	wg.Wait()
	for i, path := range scripts {
		logHookResult(path, results[i], logger)
	}
}

// runSleepHookDirs runs the system-sleep scripts for one phase.
func runSleepHookDirs(phase, state string, logger *logging.Logger) {
	// systemd sets SYSTEMD_SLEEP_ACTION for its sleep scripts, and they
	// read it (Void's nvidia one logs it).
	op := sleepOperationArg(state)
	runHookDir(hookDirScripts(sleepHookDirs), []string{phase, op}, sleepHookTimeout, logger,
		"SYSTEMD_SLEEP_ACTION="+op)
}

// stateIsSupported checks whether the requested state appears in the
// space-separated list the kernel prints in /sys/power/state.
func stateIsSupported(state, kernelList string) bool {
	for _, tok := range strings.Fields(kernelList) {
		if tok == state {
			return true
		}
	}
	return false
}
