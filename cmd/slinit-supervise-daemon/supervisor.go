package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// spawnRetryDelay is the least time between two attempts to start a
// daemon that could not be started, whatever the respawn options say.
const spawnRetryDelay = 100 * time.Millisecond

// runSupervisor is the entry into the detached branch. It owns the
// supervisor pidfile, spawns the daemon, and loops on respawn until
// the rate limiter (RespawnMax within RespawnPeriod) says stop, or
// SIGTERM lands.
func runSupervisor(opts Options) int {
	superLogf(opts, "supervisor entered; svc=%s pidfile=%s", opts.Service, opts.PidFile)
	// Signal channel: SIGTERM / SIGINT tell the supervisor to shut the
	// daemon down and exit. SIGHUP is forwarded to the daemon (config
	// reload convention). Before the pidfile names this process: a signal
	// sent as soon as it did ended the supervisor, its files left behind.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sigs)

	// Write our supervisor pidfile so cmdStart's poll loop unblocks.
	if err := writePIDFile(opts.PidFile, os.Getpid()); err != nil {
		superErrorf(opts, "write pidfile %q: %v", opts.PidFile, err)
		return exitInsufficientPri
	}
	superLogf(opts, "supervisor pidfile written pid=%d", os.Getpid())
	// All three files are removed on exit so stale content does not
	// linger for the next start.
	defer removePidfiles(opts)
	// Publish the stop schedule, so --stop knows how long stopping the
	// daemon may take; a --stop given its own --retry replaces it.
	if err := writeFileNoFollow(retryFile(opts), effectiveRetry(opts.Retry)+"\n"); err != nil {
		superLogf(opts, "write %s: %v", retryFile(opts), err)
	}

	// Respawn rate limiter. Zero max = unlimited.
	limiter := newRespawnLimiter(opts.RespawnMax, opts.RespawnPeriod)

	respawn := 0
	lastErr := "" // of a daemon that could not be started, reported once
	for {
		daemon, waitCh, err := startDaemon(opts)
		started := time.Now()
		minDelay := time.Duration(0)
		if err != nil {
			if err.Error() != lastErr {
				lastErr = err.Error()
				superErrorf(opts, "cannot start the daemon: %v", err)
			}
			if respawn == 0 {
				return exitInsufficientPri
			}
			// It ran before: the binary is being replaced, or memory is
			// short. One more crash, as for OpenRC, whose child fails to
			// exec: the limit below decides when it is enough.
			failed := make(chan string, 1)
			failed <- "not started"
			waitCh, minDelay = failed, spawnRetryDelay
			_ = os.Remove(opts.PidFile + ".daemon")
		} else {
			lastErr = ""
			// Recorded so --signal can find it.
			if err := writePIDFile(opts.PidFile+".daemon", daemon.pid); err != nil {
				superLogf(opts, "write daemon pidfile: %v", err)
			}
		}

		// Wait for either the daemon to exit or a supervisor-directed
		// signal. SIGHUP is forwarded and we keep waiting on the same
		// daemon, still listening for SIGTERM/SIGINT.
	wait:
		for {
			select {
			case exitInfo := <-waitCh:
				if opts.Verbose {
					superLogf(opts, "daemon pid=%d exited: %s",
						daemon.pid, exitInfo)
				}
				// Rate check: if we've crashed too much too fast, give up.
				if !limiter.allowRespawn(time.Now()) {
					superErrorf(opts,
						"daemon ended %d times within %s (last: %s); giving up",
						limiter.count, opts.RespawnPeriod, exitInfo)
					return exitInsufficientPri
				}
				respawn = nextRespawn(respawn, time.Since(started), opts.RespawnPeriod)
				delay := max(respawnDelay(opts, respawn), minDelay)
				if delay > 0 {
					timer := time.NewTimer(delay)
				backoff:
					for {
						select {
						case <-timer.C:
							break backoff
						case sig := <-sigs:
							if sig == syscall.SIGHUP {
								// No daemon to forward it to; the
								// respawned one reads its config anew.
								superLogf(opts, "SIGHUP during backoff ignored")
								continue
							}
							// Shutdown request during backoff: propagate exit.
							timer.Stop()
							superLogf(opts, "shutdown during backoff (%s)", sig)
							return exitOK
						}
					}
				}
				// Loop → respawn.
				break wait
			case sig := <-sigs:
				switch sig {
				case syscall.SIGTERM, syscall.SIGINT:
					// Clean shutdown: kill the daemon and exit.
					// --stop may have left its own schedule in
					// the retry file; it replaces the one --start
					// gave.
					stopOpts := opts
					stopOpts.Retry = stopSchedule(opts)
					superLogf(opts, "shutdown signal %s → stopping daemon pid=%d (%s)",
						sig, daemon.pid, stopOpts.Retry)
					if err := stopDaemon(stopOpts, daemon); err != nil {
						superErrorf(opts, "stop daemon: %v", err)
						return exitInsufficientPri
					}
					return exitOK
				case syscall.SIGHUP:
					// Forward to daemon. We do NOT respawn — the daemon
					// stays alive and re-reads its config on HUP.
					_ = daemon.signal(syscall.SIGHUP)
					// Continue supervising the same daemon.
				}
			}
		}
	}
}

// daemonUmask is the daemon's: --umask, or 022 as in OpenRC. Unlike there,
// a caller with a stricter one keeps what it takes away.
func daemonUmask(given *uint32, caller int) int {
	if given != nil {
		return int(*given)
	}
	return caller | 0o022
}

// startDaemon fork/execs the child under the configured attrs and
// returns its identity plus a channel that signals daemon exit. The
// channel receives a short description string once so callers can log
// it verbatim.
func startDaemon(opts Options) (procIdentity, <-chan string, error) {
	binary := opts.Exec
	if !filepath.IsAbs(binary) {
		abs, err := exec.LookPath(binary)
		if err != nil {
			return procIdentity{}, nil, fmt.Errorf("cannot resolve %q: %w", binary, err)
		}
		binary = abs
	}
	argv := append([]string{binary}, opts.Args...)

	// Runner-wrap for hardening flags — same shape as start-stop-daemon.
	runnerBin, runnerArgv, wrapped, err := runnerWrapArgs(opts, binary, argv)
	if err != nil {
		return procIdentity{}, nil, err
	} else if wrapped {
		binary = runnerBin
		argv = runnerArgv
	}

	cmd := exec.Command(binary, argv[1:]...)
	cmd.Args = argv

	if opts.ChDir != "" {
		cmd.Dir = opts.ChDir
	}
	// Always an explicit environment, so the legacy supervisor switch
	// is never handed to the daemon even if something put it back.
	cmd.Env = append(util.DaemonEnv(scrubEnviron(os.Environ()), opts.User), opts.Env...)

	// A session of its own, as OpenRC gives it: a daemon that signals its
	// process group (kill 0) is not to hit the supervisor.
	sys := &syscall.SysProcAttr{Setsid: true}
	if opts.Chroot != "" {
		sys.Chroot = opts.Chroot
	}
	if opts.User != "" || opts.Group != "" {
		cred, err := daemonCredential(opts)
		if err != nil {
			return procIdentity{}, nil, err
		}
		sys.Credential = cred
	}
	cmd.SysProcAttr = sys
	if wrapped {
		cmd.Args = slices.Insert(cmd.Args, 1, process.DeferToRunner(sys, &cmd.Dir)...)
	}

	if err := setupStdio(cmd, opts); err != nil {
		closeStdio(cmd)
		return procIdentity{}, nil, err
	}
	old := syscall.Umask(0o077) // the only way to read it
	defer syscall.Umask(old)
	syscall.Umask(daemonUmask(opts.Umask, old))

	err = cmd.Start()
	// The child has its own copies now; ours would stay open until a
	// garbage collection, three per respawn, and a logger would never
	// see EOF once its daemon is gone.
	closeStdio(cmd)
	if err != nil {
		return procIdentity{}, nil, err
	}
	pid := cmd.Process.Pid
	// Taken before the goroutine below can reap it: its pid is free from
	// then on, and nothing may be signalled by the pid alone.
	_, start, _, _ := procStat(pid)

	// Best-effort post-fork attrs (parent-applicable, mirroring
	// start-stop-daemon's ordering).
	if opts.Nice != nil {
		_ = syscall.Setpriority(syscall.PRIO_PROCESS, pid, *opts.Nice)
	}
	if opts.OOMScoreAdj != nil {
		_ = setOOMScoreAdj(pid, *opts.OOMScoreAdj)
	}
	if opts.IOPrioSet {
		_ = setIOPrio(pid, opts.IOClass, opts.IOLevel)
	}

	exitCh := make(chan string, 1)
	go func() {
		err := cmd.Wait()
		if err == nil {
			exitCh <- "exit status 0"
			return
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCh <- exitErr.String()
			return
		}
		exitCh <- err.Error()
	}()
	return procIdentity{pid: pid, start: start}, exitCh, nil
}

// retryFile is where the supervisor publishes its stop schedule and
// --stop hands it a replacement.
func retryFile(opts Options) string { return opts.PidFile + ".retry" }

// removePidfiles removes the supervisor pidfile and its companions.
func removePidfiles(opts Options) {
	_ = os.Remove(opts.PidFile)
	_ = os.Remove(opts.PidFile + ".daemon")
	_ = os.Remove(retryFile(opts))
}

// effectiveRetry is spec, or the default schedule when it is empty.
func effectiveRetry(spec string) string {
	if spec == "" {
		return defaultStopSchedule
	}
	return spec
}

// stopSchedule is the schedule to stop the daemon with: the one in the
// retry file when it is trusted and parses, else --start's own.
func stopSchedule(opts Options) string {
	if b, err := readTrustedFile(retryFile(opts)); err == nil {
		spec := trimSpace(string(b))
		if _, err := ParseRetry(spec, syscall.SIGTERM); err == nil {
			return spec
		}
	}
	return effectiveRetry(opts.Retry)
}

// stopDaemon shuts the daemon down using --retry when provided,
// otherwise defaultStopSchedule. Waits for the process to actually exit.
func stopDaemon(opts Options, daemon procIdentity) error {
	steps, err := ParseRetry(effectiveRetry(opts.Retry), syscall.SIGTERM)
	if err != nil {
		return err
	}
	if runSchedule(daemon, steps) {
		return nil
	}
	return fmt.Errorf("daemon pid=%d still alive after retry schedule", daemon.pid)
}

// scrubEnviron returns env without legacySupervisorEnvVar.
func scrubEnviron(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, legacySupervisorEnvVar+"=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// closeStdio closes the files setupStdio opened for cmd; exec.Cmd does
// not close a caller's *os.File.
func closeStdio(cmd *exec.Cmd) {
	for _, s := range []any{cmd.Stdin, cmd.Stdout, cmd.Stderr} {
		if f, ok := s.(*os.File); ok && f != nil {
			_ = f.Close()
		}
	}
}

func setupStdio(cmd *exec.Cmd, opts Options) error {
	if opts.Stdin != "" {
		f, err := util.OpenNonblock(opts.Stdin, os.O_RDONLY, 0)
		if err != nil {
			return fmt.Errorf("open --stdin: %w", err)
		}
		cmd.Stdin = f
	} else {
		f, _ := os.Open(os.DevNull)
		cmd.Stdin = f
	}
	if opts.StdoutLogger != "" {
		w, err := startLogger(opts.StdoutLogger)
		if err != nil {
			return fmt.Errorf("--stdout-logger: %w", err)
		}
		cmd.Stdout = w
	} else if opts.Stdout != "" {
		f, err := util.OpenNonblock(opts.Stdout, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW, 0644)
		if err != nil {
			return fmt.Errorf("open --stdout: %w", err)
		}
		cmd.Stdout = f
	} else {
		f, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		cmd.Stdout = f
	}
	if opts.StderrLogger != "" {
		w, err := startLogger(opts.StderrLogger)
		if err != nil {
			return fmt.Errorf("--stderr-logger: %w", err)
		}
		cmd.Stderr = w
	} else if opts.Stderr != "" {
		f, err := util.OpenNonblock(opts.Stderr, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW, 0644)
		if err != nil {
			return fmt.Errorf("open --stderr: %w", err)
		}
		cmd.Stderr = f
	} else {
		f, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		cmd.Stderr = f
	}
	return nil
}

func resolveCredentials(opts Options) (int, int, error) {
	uid := os.Getuid()
	gid := os.Getgid()
	if opts.User != "" {
		u, err := lookupUID(opts.User)
		if err != nil {
			return 0, 0, err
		}
		uid = u
		if opts.Group == "" {
			if g, err := lookupPrimaryGID(opts.User); err == nil {
				gid = g
			}
		}
	}
	if opts.Group != "" {
		g, err := lookupGID(opts.Group)
		if err != nil {
			return 0, 0, err
		}
		gid = g
	}
	return uid, gid, nil
}

// daemonCredential is the identity the daemon runs as. With --user
// its supplementary groups are the user's own plus the primary gid,
// as initgroups(3) sets them in OpenRC: a bare Credential has Go call
// setgroups(0), which left a daemon run as a user without the groups
// that give it access to its sockets, devices and files. With --group
// alone only the gid changes and the supplementary set is kept, again
// as OpenRC does.
func daemonCredential(opts Options) (*syscall.Credential, error) {
	uid, gid, err := resolveCredentials(opts)
	if err != nil {
		return nil, err
	}
	cred := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
	if opts.User == "" {
		cred.NoSetGroups = true
		return cred, nil
	}
	cred.Groups = userGroups(opts.User, uint32(gid))
	// Already exactly these groups: skip setgroups(2), which needs
	// CAP_SETGID even when it changes nothing.
	if cur, err := syscall.Getgroups(); err == nil && sameGIDs(cur, cred.Groups) {
		cred.NoSetGroups = true
	}
	return cred, nil
}

// userGroups is name's group list (by name or numeric uid) with gid
// added; just gid when the user has no entry to look the list up in.
func userGroups(name string, gid uint32) []uint32 {
	groups := []uint32{gid}
	u, err := lookupUser(name)
	if err != nil {
		return groups
	}
	ids, err := u.GroupIds()
	if err != nil {
		return groups
	}
	for _, id := range ids {
		n, err := strconv.ParseUint(id, 10, 32)
		if err != nil || uint32(n) == gid {
			continue
		}
		groups = append(groups, uint32(n))
	}
	return groups
}

// sameGIDs reports whether a and b hold the same set of gids.
func sameGIDs(a []int, b []uint32) bool {
	set := make(map[uint32]bool, len(a))
	for _, g := range a {
		set[uint32(g)] = true
	}
	other := make(map[uint32]bool, len(b))
	for _, g := range b {
		if !set[g] {
			return false
		}
		other[g] = true
	}
	return len(other) == len(set)
}

func lookupUID(s string) (int, error) {
	if n, numeric, err := util.ParseID(s); err != nil {
		return -1, fmt.Errorf("user: %w", err)
	} else if numeric {
		return n, nil
	}
	u, err := user.Lookup(s)
	if err != nil {
		return -1, fmt.Errorf("user %q: %w", s, err)
	}
	return strconv.Atoi(u.Uid)
}

func lookupGID(s string) (int, error) {
	if n, numeric, err := util.ParseID(s); err != nil {
		return -1, fmt.Errorf("group: %w", err)
	} else if numeric {
		return n, nil
	}
	g, err := user.LookupGroup(s)
	if err != nil {
		return -1, fmt.Errorf("group %q: %w", s, err)
	}
	return strconv.Atoi(g.Gid)
}

func lookupPrimaryGID(name string) (int, error) {
	u, err := lookupUser(name)
	if err != nil {
		return -1, err
	}
	return strconv.Atoi(u.Gid)
}

// lookupUser finds the passwd entry of a user given by name or uid.
func lookupUser(name string) (*user.User, error) {
	if _, nerr := strconv.Atoi(name); nerr == nil {
		return user.LookupId(name)
	}
	return user.Lookup(name)
}

func processAlive(pid int) bool {
	if err := syscall.Kill(pid, 0); err == nil {
		return true
	} else if err != syscall.ESRCH {
		return true
	}
	return false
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
	return writeFileNoFollow(path, strconv.Itoa(pid)+"\n")
}

// writeFileNoFollow replaces path's contents, refusing a symlink as
// writePIDFile explains.
func writeFileNoFollow(path, content string) error {
	f, err := os.OpenFile(path,
		os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// superLogf writes verbose supervisor diagnostics to stderr, which is a
// file only with --verbose; see superErrorf for what has to be known.
func superLogf(opts Options, format string, args ...any) {
	if !opts.Verbose {
		return
	}
	fmt.Fprintf(os.Stderr, "supervise-daemon["+opts.Service+"]: "+format+"\n", args...)
}
