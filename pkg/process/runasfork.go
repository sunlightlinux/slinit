package process

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync/atomic"
	"syscall"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// A fork returns when the child has reached its exec, and until then
// slinit waits for it. A command that runs as another user is therefore
// started through slinit-runner: what slinit forks stays root until it has
// exec'ed the runner, and it is the runner that becomes the user and execs
// the command. It reports an exec that failed through a pipe, which a
// successful one closes, so such a command still fails to start, for the
// same reason as one slinit forks directly.

// ExecStatusEnv names the environment variable that tells slinit-runner
// which descriptor to report a failed exec on.
const ExecStatusEnv = "SLINIT_RUNNER_EXEC_STATUS_FD"

// runAsNeedsRunner reports whether the command goes through the runner for
// its user alone.
func runAsNeedsRunner(p ExecParams) bool {
	return p.RunnerPath != "" && otherUser(p.RunAsUID) && rootInUserNS(p) && runnerReports(p)
}

// ipcNeedsRunner reports whether the command goes through the runner only
// for the /dev/mqueue of its IPC namespace. Not where the runner could not
// mount it, nor in a chroot, whose /dev only mount-api-vfs mounts.
func ipcNeedsRunner(p ExecParams) bool {
	return p.RunnerPath != "" && p.Cloneflags&syscall.CLONE_NEWIPC != 0 && !p.HostMounts &&
		p.Chroot == "" && rootInUserNS(p) && (p.PrivateUsers == "" || os.Geteuid() == 0) && runnerReports(p)
}

// runnerReports reports whether the runner is there, fits in the cgroup and
// says when its exec failed.
func runnerReports(p ExecParams) bool {
	if r := lookAtRunner(p.RunnerPath); !r.reports {
		if p.Warn != nil && !r.warned.Swap(true) {
			why := " is missing or older than slinit"
			if r.unread != nil {
				why = " cannot be read (" + r.unread.Error() + ")"
			}
			p.Warn(p.RunnerPath + why + ": what runs as another user, or has namespace-ipc alone, is started without it")
		}
		return false
	}
	return runnerHasRoom(p)
}

// rootInUserNS reports whether slinit's user is root in the user namespace p
// has made. Where it is not, the runner's exec would cost it the
// capabilities it needs to become the service's user.
func rootInUserNS(p ExecParams) bool {
	if p.Cloneflags&syscall.CLONE_NEWUSER == 0 || len(p.UidMappings) == 0 {
		return true
	}
	uid := os.Geteuid()
	for _, m := range p.UidMappings {
		if m.ContainerID == 0 && m.HostID == uid && m.Size > 0 {
			return true
		}
	}
	return false
}

func otherUser(uid uint32) bool { return uid != 0 && uid != uint32(os.Geteuid()) }

// runnerFile is what is known of the file at the runner's path, for as long
// as it stays the same file.
type runnerFile struct {
	id runnerID
	// reports: it is there, and knows ExecStatusEnv. One of an earlier
	// version (slinit upgraded alone, or the runner downgraded) would
	// leave the pipe and the variable to the service, and the service
	// STARTING.
	reports bool
	// enters: it knows CgroupProcsEnv.
	enters bool
	unread error // why that could not be found out
	warned atomic.Bool
}

type runnerID struct {
	path       string
	dev, ino   uint64
	size       int64
	mode       os.FileMode
	mtim, ctim syscall.Timespec
}

var runnerSeen atomic.Pointer[runnerFile]

// openRunner is os.Open; a variable for tests.
var openRunner = func(path string) (io.ReadCloser, error) { return os.Open(path) }

// runnerKnows reads the file at path and reports which of words are in it.
// It keeps a small part of it in memory at a time: the runner is some
// megabytes, which PID 1 would hold on to for a look at its first start.
func runnerKnows(path string, words ...string) ([]bool, error) {
	f, err := openRunner(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	longest := 0
	for _, w := range words {
		longest = max(longest, len(w))
	}
	found := make([]bool, len(words))
	buf := make([]byte, 64<<10)
	kept := 0 // the end of the last part: a word may go on in the next
	for {
		n, err := f.Read(buf[kept:])
		part := buf[:kept+n]
		for i, w := range words {
			found[i] = found[i] || bytes.Contains(part, []byte(w))
		}
		if err == io.EOF {
			return found, nil
		}
		if err != nil {
			return nil, err
		}
		kept = copy(buf, part[max(0, len(part)-(longest-1)):])
	}
}

// lookAtRunner reads the file once, and again when it is another one. What
// a failed read says (no descriptors left, say) holds for this start only.
func lookAtRunner(path string) *runnerFile {
	id := runnerID{path: path}
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			id.dev, id.ino = uint64(st.Dev), st.Ino
			id.size, id.mode, id.mtim, id.ctim = st.Size, fi.Mode(), st.Mtim, st.Ctim
		}
	}
	if r := runnerSeen.Load(); r != nil && r.id == id {
		return r
	}
	r := &runnerFile{id: id}
	if id.mode != 0 {
		knows, err := runnerKnows(path, ExecStatusEnv, CgroupProcsEnv)
		if err != nil {
			r.unread = err
			return r
		}
		r.reports, r.enters = knows[0], knows[1]
	}
	runnerSeen.Store(r)
	return r
}

// resolveForRunner looks the command up as a direct start does, so the
// runner is given a path and the command the name it had.
func resolveForRunner(p *ExecParams) error {
	cmd := exec.Command(p.Command[0])
	if p.Chroot == "" {
		cmd.Env = InheritedEnv(p.Env, p.InheritEnv)
		findInOwnPath(cmd, p.Command[0])
	}
	if cmd.Err != nil {
		return cmd.Err
	}
	if cmd.Path != p.Command[0] {
		if p.Argv0 == "" {
			p.Argv0 = p.Command[0]
		}
		p.Command = append([]string{cmd.Path}, p.Command[1:]...)
	}
	return nil
}

// execStatus is slinit's side of the runner's report.
type execStatus struct {
	r, w *os.File
	path string // the command, for the error
}

// newExecStatus adds the pipe to cmd, whose Env and ExtraFiles are final
// but for it.
func newExecStatus(cmd *exec.Cmd, path string) (*execStatus, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env[:len(cmd.Env):len(cmd.Env)], ExecStatusEnv+"="+strconv.Itoa(3+len(cmd.ExtraFiles)))
	cmd.ExtraFiles = append(cmd.ExtraFiles, w)
	runnersStarting.Add(1)
	return &execStatus{r: r, w: w, path: path}, nil
}

func (s *execStatus) close() {
	runnersStarting.Add(-1)
	s.r.Close()
	s.w.Close()
}

// wait returns once the command runs (nil) or the runner has said why not,
// with the error cmd.Start gives for it. The runner may be held up before
// either, so nothing is to be locked here.
func (s *execStatus) wait() error {
	s.w.Close()
	defer s.r.Close()
	defer runnersStarting.Add(-1)
	b, err := io.ReadAll(io.LimitReader(s.r, 4096))
	if err != nil || len(b) < 4 {
		return nil // gone without a word: its exit status says the rest
	}
	if errno := syscall.Errno(binary.LittleEndian.Uint32(b)); errno != 0 {
		return &os.PathError{Op: "fork/exec", Path: s.path, Err: errno}
	}
	return &os.PathError{Op: "fork/exec", Path: s.path, Err: errors.New(string(b[4:]))}
}

// watch waits in a goroutine. It sends true on running when the command
// runs, then the outcome on the returned channel.
func (s *execStatus) watch(running chan<- bool) <-chan error {
	done := make(chan error, 1)
	crashguard.Go("process.execStatus", func() {
		err := s.wait()
		if err == nil && running != nil {
			running <- true
		}
		done <- err
	})
	return done
}

var adhocRunner atomic.Pointer[string]

// SetAdhocRunner says where slinit-runner is, for the commands RunAdhoc and
// its kin run as another user: hooks, checks, cron jobs. Empty: there is
// none, and they are forked directly.
func SetAdhocRunner(path string) {
	adhocRunner.Store(&path)
	if path != "" {
		lookAtRunner(path) // now, and not at the first start
	}
}

// adhocThroughRunner makes cmd one that goes through the runner, when it
// runs as another user. The status is nil when it does not.
func adhocThroughRunner(cmd *exec.Cmd) (*execStatus, error) {
	runner := adhocRunner.Load()
	if runner == nil || *runner == "" || cmd.Err != nil || cmd.SysProcAttr == nil ||
		cmd.SysProcAttr.Credential == nil || cmd.SysProcAttr.Chroot != "" {
		return nil, nil
	}
	cred := cmd.SysProcAttr.Credential
	p := ExecParams{
		RunnerPath:        *runner,
		Command:           append([]string{cmd.Path}, cmd.Args[1:]...),
		WorkingDir:        cmd.Dir,
		RunAsUID:          cred.Uid,
		RunAsGID:          cred.Gid,
		SupplementaryGIDs: cred.Groups,
		AmbientCaps:       cmd.SysProcAttr.AmbientCaps,
		IgnoreSIGPIPESet:  true, // and not ignored
	}
	if !runAsNeedsRunner(p) {
		return nil, nil
	}
	if cmd.Args[0] != cmd.Path {
		p.Argv0 = cmd.Args[0]
	}
	env := cmd.Environ() // with the PWD os/exec gives it for Dir
	path := cmd.Path
	args := wrapWithRunner(p)
	cmd.Path, cmd.Args, cmd.Dir, cmd.Env = args[0], args, "", env
	attr := *cmd.SysProcAttr
	attr.Credential, attr.AmbientCaps = nil, nil
	cmd.SysProcAttr = &attr
	return newExecStatus(cmd, path)
}
