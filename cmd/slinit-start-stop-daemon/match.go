package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/sunlightlinux/slinit/internal/safepath"
	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/process"
	"golang.org/x/sys/unix"
)

// MatchCriteria narrows the /proc scan when locating running processes.
// Empty fields are wildcards; a pidfile short-circuits to a single PID.
type MatchCriteria struct {
	Exec        string // full path to executable (matched against /proc/PID/exe symlink)
	Name        string // /proc/PID/comm (kernel 15-char task name)
	UID         int    // -1 = don't match
	PidFile     string
	Interpreted bool // --interpreted: match the script when exe is an interpreter

	// execInfo is stat(Exec), taken once per scan by prepare(). Nil
	// when Exec is empty or does not exist (an upgrade removed it):
	// matching then falls back to comparing path strings.
	execInfo os.FileInfo
	// execResolved is Exec with its directory resolved, set instead of
	// execInfo when Exec is itself a symlink; matched by name.
	execResolved string
	// execTarget is the file that symlink leads to, execTargetPath its
	// name.
	execTarget     os.FileInfo
	execTargetPath string
	prepared       bool
}

// prepare stats Exec once so a /proc scan does not re-stat it for
// every process.
func (m MatchCriteria) prepare() MatchCriteria {
	if m.prepared {
		return m
	}
	m.prepared = true
	if m.Exec == "" {
		return m
	}
	if li, err := os.Lstat(m.Exec); err == nil && li.Mode()&os.ModeSymlink != 0 {
		// --exec is itself a symlink: on busybox systems an applet
		// such as /usr/sbin/crond -> /bin/busybox. Its inode is the
		// multi-call binary every applet runs, so an inode match
		// would take ash, getty and syslogd for crond. Resolve the
		// directory only (which still covers merged /usr) and
		// compare names, as OpenRC does.
		if dir, err := filepath.EvalSymlinks(filepath.Dir(m.Exec)); err == nil {
			m.execResolved = filepath.Join(dir, filepath.Base(m.Exec))
		}
		if fi, err := os.Stat(m.Exec); err == nil {
			m.execTarget = fi
			m.execTargetPath, _ = filepath.EvalSymlinks(m.Exec)
		}
		return m
	}
	if fi, err := os.Stat(m.Exec); err == nil {
		m.execInfo = fi
	}
	return m
}

// FindMatchingPIDs walks /proc looking for processes that satisfy every
// non-empty criterion. When PidFile is set and readable, the search is
// confined to that PID; a stale pidfile (PID missing or fails criteria)
// yields nil, nil (caller decides between "not running" and "stale").
// A pidfile that anyone but root (or us) could have written is refused
// with an error, as Debian's start-stop-daemon refuses it.
//
// Init, this process and its parent never match: a pidfile naming
// PID 1 would otherwise have it signalled (SIGTERM is a reboot under
// slinit), and a --name scan could catch the script calling us. Nor,
// unless a pidfile names it, does a process of another PID namespace.
func FindMatchingPIDs(m MatchCriteria) ([]int, error) {
	pids, unseen, err := findPIDs(m)
	if w := unseenWarning(m, unseen); w != "" {
		fmt.Fprintln(os.Stderr, w)
	}
	return pids, err
}

// maxUnseen is how many pids unseenWarning names.
const maxUnseen = 10

// unseenWarning says which processes may be the daemon but were not
// matched, "" for none.
func unseenWarning(m MatchCriteria, pids []int) string {
	if len(pids) == 0 {
		return ""
	}
	what, more := m.Exec, ""
	if what == "" {
		what = m.Name
	}
	if n := len(pids) - maxUnseen; n > 0 {
		pids, more = pids[:maxUnseen], fmt.Sprintf(" and %d more", n)
	}
	list := strings.Trim(fmt.Sprint(pids), "[]")
	return fmt.Sprintf("warning: pid %s%s may be %q but was left out: reading /proc/PID/exe takes CAP_SYS_PTRACE; use --pidfile",
		list, more, what)
}

// findPIDs is FindMatchingPIDs. unseen are the processes of a search that
// may be the daemon by their arguments or task name, which would do for
// the one that a pidfile names, but whose executable may not be read.
func findPIDs(m MatchCriteria) (pids, unseen []int, err error) {
	m = m.prepare()
	self, parent := os.Getpid(), os.Getppid()
	if m.PidFile != "" {
		pid, err := readTrustedPIDFile(m.PidFile, m.Exec == "" && m.Name == "" && m.UID < 0)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		if err != nil {
			return nil, nil, err
		}
		if pid <= 1 || pid == self || pid == parent {
			return nil, nil, nil
		}
		if !processMatches(pid, m) {
			return nil, nil, nil
		}
		return []int{pid}, nil, nil
	}

	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, nil, err
	}
	named := m
	named.PidFile = "-" // as if one named the process
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if pid == 1 || pid == self || pid == parent {
			continue
		}
		if processMatches(pid, m) {
			pids = append(pids, pid)
		} else if _, err := readExeLink("/proc/" + e.Name() + "/exe"); errors.Is(err, os.ErrPermission) &&
			inOurPIDNamespace(pid) && processMatches(pid, named) {
			unseen = append(unseen, pid)
		}
	}
	return pids, unseen, nil
}

func processMatches(pid int, m MatchCriteria) bool {
	// Existence check: /proc/PID must be there. Stale pidfiles and dead
	// scanned pids drop out here before any per-criterion match.
	info, err := os.Stat("/proc/" + strconv.Itoa(pid))
	if err != nil {
		return false
	}
	m = m.prepare()
	if m.PidFile == "" && !inOurPIDNamespace(pid) {
		// A container's process, visible from its host. Its paths and
		// names are the container's own: "/usr/sbin/nginx" there is not
		// the daemon asked for here. OpenRC skips these too.
		return false
	}
	exe, exeErr := readExeLink("/proc/" + strconv.Itoa(pid) + "/exe")
	argv := readArgv(pid)
	// The kernel runs a script's interpreter: the script is an argument.
	script, interpreter := "", false
	if m.Interpreted || m.PidFile != "" {
		script, interpreter = scriptOf(undeleted(exe), argv, m)
	}
	if m.Exec != "" && !runsExec(pid, exe, exeErr, argv, script, interpreter, m) {
		return false
	}
	if m.Name != "" {
		match := commOf(pid) == commName(m.Name)
		if script != "" {
			// The script's name is what an operator thinks of as the name
			// of the daemon. It is not a comm: never truncated.
			byScript := filepath.Base(script) == m.Name
			match = byScript || match && !m.Interpreted
		} else if interpreter && m.Interpreted && len(argv) > 1 && argv[1] != "" {
			// It runs no file ("sh -c"). With no arguments left, a daemon
			// wrote its title there, and its task name can be the name.
			match = false
		}
		if !match {
			return false
		}
	}
	if m.UID >= 0 {
		if uid, ok := statUID(info); !ok || uid != uint32(m.UID) {
			return false
		}
	}
	return true
}

// readExeLink is os.Readlink; a test replaces it.
var readExeLink = os.Readlink

// runsExec reports whether pid runs the file --exec names. This is all
// there is to that question:
//
//   - The file it executes is --exec (sameExecutable). For a process found
//     by looking through /proc nothing else counts: any user's process can
//     call itself what it likes.
//
//   - With --interpreted, a script that an interpreter runs is compared in
//     place of the interpreter, as that option asks for.
//
//   - A pidfile names one process, and what is left to tell is only
//     whether that is still the daemon. So its arguments count too, where
//     the file it executes cannot be --exec: the interpreter of a script,
//     and a multi-call binary, --exec /sbin/syslogd -> /bin/busybox, which
//     is the same for all its applets.
//
//   - Nor can that file be read for a daemon that runs as another user, or
//     holds capabilities, without CAP_SYS_PTRACE, which root in a container
//     does not have by default. Then the path it was started by decides
//     or, if it replaced that with a title, the name the kernel took from
//     the file, as in OpenRC.
func runsExec(pid int, exe string, exeErr error, argv []string, script string, interpreter bool, m MatchCriteria) bool {
	exeLink := "/proc/" + strconv.Itoa(pid) + "/exe"
	if script != "" && sameExecutable(m, script, "") {
		return true
	}
	if interpreter && m.Interpreted {
		return false // also with no script, "sh -c": --exec is not run
	}
	if exeErr == nil && sameExecutable(m, exe, exeLink) {
		return true
	}
	if m.PidFile == "" || len(argv) == 0 {
		return false
	}
	if errors.Is(exeErr, os.ErrPermission) {
		if filepath.IsAbs(argv[0]) {
			if sameExecutable(m, argv[0], "") || m.isTarget(argv[0]) {
				return true
			}
			// "/usr/bin/redis-server 127.0.0.1:6379" is no path but a
			// title, all in one argument.
			word, _, title := strings.Cut(argv[0], " ")
			if !title || strings.Join(argv[1:], "") != "" {
				return false
			}
			if sameExecutable(m, word, "") || m.isTarget(word) {
				return true
			}
		}
		return commOf(pid) == commName(filepath.Base(m.Exec))
	}
	if m.execTarget == nil || exeErr != nil || filepath.Base(argv[0]) != filepath.Base(m.Exec) {
		return false
	}
	return sameExecutable(MatchCriteria{Exec: m.execTargetPath, execInfo: m.execTarget}, exe, exeLink)
}

// isTarget reports whether path is the file that --exec, a symlink, leads
// to: /usr/bin/postgres -> /usr/libexec/postgresql/postgres, started by the
// latter. It has to have the name of --exec too: busybox is no crond.
func (m MatchCriteria) isTarget(path string) bool {
	return m.execTarget != nil && filepath.Base(path) == filepath.Base(m.Exec) &&
		sameExecutable(MatchCriteria{Exec: m.execTargetPath, execInfo: m.execTarget}, path, "")
}

// readArgv returns the arguments of pid, nil when it has none (a kernel
// thread, or one that has exited).
func readArgv(pid int) []string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil || len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
}

// sameExecutable reports whether got (a path the kernel or argv names
// for the process) is the file --exec names. Like Debian's
// start-stop-daemon it compares device and inode, not spelling: the
// kernel reports the path it resolved, so on a merged-/usr system
// (/usr/sbin -> bin) a daemon started as /usr/sbin/foo reads back as
// /usr/bin/foo and a string compare never matched it -- --start
// launched duplicates and --stop reported "no matching process".
//
// statPath is what to stat for the process side (/proc/PID/exe, which
// follows to the running image even when its name was unlinked);
// empty means stat got itself. The string compare is the fallback for a
// binary an upgrade replaced: the running image is the old, deleted
// inode, which no stat of --exec can reach. The name alone of an image
// that is still there says nothing: another mount namespace has its own
// file by that name.
func sameExecutable(m MatchCriteria, got, statPath string) bool {
	if got == "" && statPath == "" {
		return false
	}
	image := statPath != ""
	if !image && filepath.IsAbs(got) {
		statPath = got
	}
	if m.execInfo != nil && statPath != "" {
		if fi, err := os.Stat(statPath); err == nil {
			if os.SameFile(m.execInfo, fi) {
				return true
			}
			if image && !strings.HasSuffix(got, deletedSuffix) {
				return false
			}
		}
	}
	got = undeleted(got)
	return got == m.Exec || (m.execResolved != "" && got == m.execResolved)
}

// deletedSuffix ends /proc/PID/exe when the file is no longer there.
const deletedSuffix = " (deleted)"

// undeleted is the path a /proc/PID/exe link had before an upgrade
// replaced the binary: it is still the daemon to stop, as OpenRC and
// Debian match it.
func undeleted(exe string) string { return strings.TrimSuffix(exe, deletedSuffix) }

// inOurPIDNamespace reports whether pid is in the PID namespace this
// process is in. Without CAP_SYS_PTRACE another user's namespace link
// cannot be read; its status can, and has one pid for each namespace the
// process is in.
func inOurPIDNamespace(pid int) bool {
	ours, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return true
	}
	if theirs, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/ns/pid"); err == nil {
		return theirs == ours
	}
	ourStatus, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return true
	}
	theirStatus, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return true
	}
	return pidNamespaceDepth(ourStatus) == pidNamespaceDepth(theirStatus)
}

// pidNamespaceDepth counts the pids on the NSpid line of a
// /proc/PID/status: 1 for a process of the namespace /proc shows, one
// more for each namespace below it. 0 on a kernel without the line.
func pidNamespaceDepth(status []byte) int {
	for _, line := range strings.Split(string(status), "\n") {
		if rest, ok := strings.CutPrefix(line, "NSpid:"); ok {
			return len(strings.Fields(rest))
		}
	}
	return 0
}

// commLen is the longest task name the kernel keeps (TASK_COMM_LEN
// 16, NUL included); /proc/PID/comm holds the first 15 bytes.
const commLen = 15

// commName is what /proc/PID/comm reads for a process named name. A
// --name longer than that never equalled any comm, so --start
// launched duplicates and --stop found nothing; it now matches on the
// first 15 bytes, as the kernel stored them.
func commName(name string) string {
	if len(name) > commLen {
		return name[:commLen]
	}
	return name
}

// nameLengthWarning is the warning for a --name the kernel truncates;
// "" when it fits. dpkg's start-stop-daemon warns the same way (but
// still compares the whole name, so it never matches).
func nameLengthWarning(name string) string {
	if len(name) <= commLen {
		return ""
	}
	return fmt.Sprintf("warning: --name %q is longer than the %d characters the kernel keeps "+
		"as a process name; matching on %q (use --exec to match exactly)",
		name, commLen, commName(name))
}

func commOf(pid int) string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(data), "\n")
}

// scriptOf returns the script a process runs, exe being its interpreter: the
// first argument that is not an option, as execve(2) puts it there for a
// "#!" line and as `sh /path/to/script` does. Empty when exe is no
// interpreter, or runs no file ("sh -c", "python3 -m"); interpreter tells
// which.
//
// exe counts as one by its name, or because the "#!" line of --exec names
// it. An editor or a pager with the script as its argument does not.
func scriptOf(exe string, argv []string, m MatchCriteria) (script string, interpreter bool) {
	if len(argv) == 0 {
		return "", false
	}
	if exe == "" && m.PidFile != "" { // not ours to read: what it was called as
		exe = argv[0]
	}
	lang := interpreterName(exe, argv[0])
	if lang == "" && !interpretsExec(exe, argv[0], m) {
		return "", false
	}
	return scriptArg(lang, argv[1:]), true
}

// scriptArg is the script among an interpreter's arguments.
func scriptArg(lang string, args []string) string {
	for _, a := range args {
		if a == "--" {
			continue
		}
		if a == "" || a == "-" {
			return ""
		}
		if a[0] != '-' {
			return a
		}
		if runsNoFile(lang, a) {
			return ""
		}
	}
	return ""
}

// runsNoFile reports whether the option opt has lang take its program
// from the argument after it, or a module.
func runsNoFile(lang, opt string) bool {
	if strings.HasPrefix(opt, "--") {
		return false
	}
	switch lang {
	case "sh", "bash", "dash", "ksh", "zsh", "ash":
		return strings.ContainsAny(opt, "cs") // a string, stdin
	case "python":
		return opt[1] == 'c' || opt[1] == 'm'
	case "perl", "ruby", "lua", "node":
		return strings.ContainsAny(opt, "eE")
	}
	return false
}

// interpreters are the common "#!" programs, without a version. Not
// exhaustive: extend as init.d scripts elsewhere surface new ones.
var interpreters = map[string]bool{
	"sh": true, "bash": true, "dash": true, "ksh": true, "zsh": true, "ash": true,
	"python": true, "perl": true, "ruby": true, "lua": true, "tclsh": true, "node": true,
}

// interpreterName names the interpreter exe is, "" if it is none:
// "python" for /usr/bin/python3.12, which is what /proc/PID/exe reads for
// a python3 link. A busybox is what it was called as.
func interpreterName(exe, argv0 string) string {
	base := filepath.Base(exe)
	if base == "busybox" {
		base = strings.TrimPrefix(filepath.Base(argv0), "-")
	}
	if base = strings.TrimRight(base, "0123456789."); interpreters[base] {
		return base
	}
	return ""
}

// interpretsExec reports whether exe is the program the "#!" line of
// --exec has the kernel run, straight or by way of env(1), and was called
// as that: in a multi-call binary (busybox), sh and vi are the same file.
func interpretsExec(exe, argv0 string, m MatchCriteria) bool {
	name := shebangProgram(m.Exec)
	if name == "" || !filepath.IsAbs(exe) || filepath.Base(argv0) != filepath.Base(name) {
		return false
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return false
	}
	want, err := os.Stat(path)
	if err != nil {
		return false
	}
	got, err := os.Stat(exe)
	return err == nil && os.SameFile(want, got)
}

// shebangProgram is the interpreter the "#!" line of the file path names;
// with env(1), the program that env is told to run. "" for no such line.
func shebangProgram(path string) string {
	if path == "" {
		return ""
	}
	f, err := util.OpenNonblock(path, os.O_RDONLY, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, 256) // the kernel's BINPRM_BUF_SIZE
	n, _ := io.ReadFull(f, buf)
	line, ok := strings.CutPrefix(string(buf[:n]), "#!")
	if !ok {
		return ""
	}
	line, _, _ = strings.Cut(line, "\n")
	words := strings.Fields(line)
	if len(words) == 0 {
		return ""
	}
	if filepath.Base(words[0]) != "env" {
		return words[0]
	}
	for _, w := range words[1:] {
		if w[0] != '-' && !strings.Contains(w, "=") {
			return w
		}
	}
	return ""
}

// readTrustedPIDFile is readPIDFile for a pidfile whose pid we are
// about to signal, checked as Debian's start-stop-daemon checks it
// (dpkg 1.19.3) on the open file. pidfileOnly says nothing else will
// cross-check the process the file names.
func readTrustedPIDFile(path string, pidfileOnly bool) (int, error) {
	open := openPIDFile
	if pidfileOnly {
		open = openUnplantedPIDFile
	}
	f, err := open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		return 0, err
	}
	if why := process.PIDFileInsecure(&st, os.Getuid(), os.Getgid(), pidfileOnly); why != "" {
		return 0, fmt.Errorf("%s pidfile %s is insecure", why, path)
	}
	data, err := io.ReadAll(io.LimitReader(f, pidFileMax))
	if err != nil {
		return 0, err
	}
	return parsePID(data), nil
}

// pidFileMax is as much of a pidfile as is read: the daemon's user may
// have written it, and a sparse one can have any size.
const pidFileMax = 4096

// openUnplantedPIDFile is openPIDFile when nothing but the pidfile says
// whom to signal. The owner of the file is no guide if someone else chose
// the file, so a symlink is followed only where neither it nor the
// directory it is in is another user's to write, and the way to the file
// keeps to safepath's rule.
func openUnplantedPIDFile(path string) (*os.File, error) {
	self := uint32(os.Getuid())
	for range 8 {
		pfd, name, err := safepath.OpenParentFor(path, self)
		if err != nil {
			return nil, err
		}
		fd, err := unix.Openat(pfd, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != unix.ELOOP {
			unix.Close(pfd)
			if err != nil {
				return nil, &os.PathError{Op: "open", Path: path, Err: err}
			}
			return regularPIDFile(os.NewFile(uintptr(fd), path), path)
		}
		target, err := pidFileLink(pfd, name, self)
		unix.Close(pfd)
		if err != nil {
			return nil, fmt.Errorf("pidfile %s: %w", path, err)
		}
		path = target
	}
	return nil, &os.PathError{Op: "open", Path: path, Err: unix.ELOOP}
}

// pidFileLink is where the symlink name in the directory pfd leads, if
// only root or self can have put it there.
func pidFileLink(pfd int, name string, self uint32) (string, error) {
	var dir, link unix.Stat_t
	if err := unix.Fstat(pfd, &dir); err != nil {
		return "", err
	}
	if err := unix.Fstatat(pfd, name, &link, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return "", err
	}
	trusted := func(uid uint32) bool { return uid == 0 || uid == self }
	if !trusted(dir.Uid) || !trusted(link.Uid) || dir.Mode&0o022 != 0 && dir.Mode&unix.S_ISVTX == 0 {
		return "", errors.New("insecure: a symlink where another user can write")
	}
	at, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(pfd))
	if err != nil {
		return "", err
	}
	target, err := os.Readlink(filepath.Join(at, name))
	if err != nil || filepath.IsAbs(target) {
		return target, err
	}
	return filepath.Join(at, target), nil
}

// openPIDFile opens a pidfile that must be a regular file. The daemon may
// own the directory, and a FIFO it left at the path blocked --stop, and
// the shutdown waiting for it, until something opened the other end.
func openPIDFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return regularPIDFile(f, path)
}

func regularPIDFile(f *os.File, path string) (*os.File, error) {
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("pidfile %s is not a regular file", path)
	}
	return f, nil
}

// readPIDFile parses the first integer from a pidfile. Returns 0 with
// nil error when the file exists but is empty or malformed — caller
// treats that as "not running" (dinit/OpenRC behaviour).
func readPIDFile(path string) (int, error) {
	f, err := openPIDFile(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, pidFileMax))
	if err != nil {
		return 0, err
	}
	return parsePID(data), nil
}

func parsePID(data []byte) int {
	line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
	if line == "" {
		return 0
	}
	pid, err := strconv.Atoi(line)
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// writePIDFile writes pid to path, refusing to follow a symlink.
//
// O_NOFOLLOW because the path comes from --pidfile and a pid-file's
// directory is routinely writable by the daemon's own user — that is
// how an unprivileged daemon rewrites its own pid-file. slinit says so
// itself where it *reads* these files: pkg/process/pidfile.go opens
// them O_NOFOLLOW with the note that "services often write their
// pid-file into world-writable locations". Writing them as root
// without the same flag made this a truncate-to-a-pid-line of whatever
// the name resolved to, which pkg/service/bgprocess.go calls "an
// arbitrary write primitive" where it opens service logs.
//
// A pre-existing symlink now fails with ELOOP rather than being
// followed; a stale regular pid-file is still replaced, which is what
// O_TRUNC is for. A FIFO nobody reads fails with ENXIO (O_NONBLOCK);
// the open used to wait for a reader.
func writePIDFile(path string, pid int) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	f, err := os.OpenFile(path,
		os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(strconv.Itoa(pid) + "\n"); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
