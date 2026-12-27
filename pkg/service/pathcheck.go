package service

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// The paths a start looks at: those of its conditions and assertions, of
// required-files and required-dirs, of wants-mounts-for, and the files and
// directories its launch opens. On a file system whose server or daemon is
// gone (mounts.MayNotAnswer) such a look does not return, and under queueMu
// the whole service manager waited with it. Paths on one of those are looked
// at off the lock, in a state hook: the service is STARTING, a stop ends it, a
// reload is refused. All other paths are looked at where they always were, in
// the step of the start itself.
//
// The order is the start's own: the predicates (predicatePathsLocked, or with
// an exec-condition, whose command may make what a later one looks for, each
// in its place: predicateEval), and only when they hold the rest
// (bringUpPathsLocked).
//
// systemd has no answer to borrow: it evaluates the conditions of a unit in
// PID 1, with no limit, and waits.

// pathCheckTimeout bounds the looks made side by side, and one that is made
// among exec-conditions. As long as nameLookupTimeout, and longer than an
// exec-condition's: an automount may first have to wake a disk or wait for a
// network. What gets no answer in that time holds neither way: a condition
// skips the start and an assertion fails it, as with an exec-condition that
// runs out of time, and a negated one does the same, since no answer is not
// "no". A required path, or one the launch opens, fails the start. A test
// shortens it.
var pathCheckTimeout = 30 * time.Second

// noPathAnswer says that the file system path is on gave no answer in limit.
func noPathAnswer(path string, limit time.Duration) string {
	return fmt.Sprintf("the file system of %q gave no answer in %v", path, limit)
}

// pathCallsMax bounds the calls of one check that are under way.
const pathCallsMax = 4

// pathCall is a look at a path that may take for ever. Nothing can end it
// but an answer: who waits for it gives up, and the call goes on with its
// thread. So a check, which is what is asked about which path, has one call at
// a time on the same mounts, however often a service is started. On others it
// has one more, since a mount that has taken the place of a dead one answers,
// but no more than pathCallsMax in all, as each of those may be dead too.
//
// Who asks with no call of its own waits for the next one, not for an answer
// that may be older than the question: the next on the same mounts, or with
// pathCallsMax under way the one after the newest.
//
// on does not name a mount reached through a link inside a network mount that
// answers (slowMountAt): one that takes its place gets no call of its own.
type pathCall struct {
	check, on string // what is asked, and the mounts it may wait for
	look      func() any
	done      chan struct{}
	v         any       // set once done is closed
	next      *pathCall // under pathCalls
}

// pathCalls has the calls under way, by a number that grows.
var pathCalls struct {
	sync.Mutex
	m    map[int]*pathCall
	last int
}

// startPathCall has look called on a goroutine of its own, at once or after a
// call that is under way (pathCall).
func startPathCall(check, on string, look func() any) *pathCall {
	pathCalls.Lock()
	defer pathCalls.Unlock()
	same, newest, n := 0, 0, 0
	for nr, c := range pathCalls.m {
		if c.check == check {
			n++
			newest = max(newest, nr)
			if c.on == on {
				same = max(same, nr)
			}
		}
	}
	if same == 0 && n >= pathCallsMax {
		same = newest
	}
	c := &pathCall{check: check, on: on, look: look, done: make(chan struct{})}
	if same != 0 {
		cur := pathCalls.m[same]
		if cur.next == nil {
			cur.next = c
		}
		cur.next.on = on // it will look at what is there then
		return cur.next
	}
	if pathCalls.m == nil {
		pathCalls.m = make(map[int]*pathCall)
	}
	pathCalls.last++
	nr := pathCalls.last
	pathCalls.m[nr] = c
	crashguard.Go("service.startPathCall", func() {
		for c := c; c != nil; {
			c.v = c.look()
			pathCalls.Lock()
			delete(pathCalls.m, nr)
			next := c.next
			if next != nil {
				pathCalls.last++
				nr = pathCalls.last
				pathCalls.m[nr] = next
			}
			pathCalls.Unlock()
			close(c.done)
			c = next
		}
	})
	return c
}

// wait returns the answer, or nil when ctx ends before there is one. An
// answer that is there counts, though another call has used up the time.
func (c *pathCall) wait(ctx context.Context) any {
	select {
	case <-c.done:
		return c.v
	case <-ctx.Done():
	}
	select {
	case <-c.done:
		return c.v
	default:
		return nil
	}
}

// checkedPath is the path p looks at, or "" when it looks at none a server
// may be behind.
func (p Predicate) checkedPath() string {
	switch p.Kind {
	case PredPathExists, PredPathExistsGlob, PredPathIsDirectory, PredPathIsMountPoint, PredFileNotEmpty,
		PredDirectoryNotEmpty, PredPathIsSocket, PredFileIsExecutable, PredPathIsSymbolicLink,
		PredPathIsReadWrite, PredMountsFor, PredNeedsUpdate, PredPathIsEncrypted:
		return strings.TrimSpace(p.Param)
	case PredFileValue:
		if i := strings.LastIndexByte(p.Param, ':'); i > 0 {
			return p.Param[:i]
		}
	}
	return ""
}

// mayNotAnswerFor reports whether p looks at a path that may get no answer. A
// pattern may match anywhere.
func (t *mountTable) mayNotAnswerFor(p Predicate) bool {
	path := p.checkedPath()
	return t != nil && path != "" && (p.Kind == PredPathExistsGlob || t.mayNotAnswerAt(path))
}

// launchPaths returns what the launch opens or enters with queueMu held; of
// those, command is what an exec-condition's command needs too. ok is false
// for a service that launches nothing.
func (sr *ServiceRecord) launchPaths() (launch, command []string, ok bool) {
	var argv, envFiles []string
	var dir, chroot, logFile string
	var logType LogType
	switch s := sr.self.(type) {
	case *ProcessService:
		dir, chroot, argv, envFiles = s.workingDir, s.chroot, s.command, s.envFiles
		logType, logFile = s.logType, s.logFile
	case *ScriptedService:
		dir, argv, envFiles = s.workingDir, s.startCommand, s.envFiles
		logType, logFile = s.logType, s.logFile
	case *BGProcessService:
		dir, argv, envFiles = s.workingDir, s.command, s.envFiles
		logType, logFile = s.logType, s.logFile
		launch = append(launch, s.pidFile)
	default:
		return nil, nil, false
	}
	for _, f := range envFiles {
		f, _ = process.OptionalEnvFile(f)
		launch = append(launch, f)
		command = append(command, f)
	}
	command = append(command, dir)
	if chroot != "" {
		launch = append(launch, chroot) // the two others are inside it
	} else {
		launch = append(launch, dir)
		if len(argv) > 0 {
			launch = append(launch, argv[0])
		}
	}
	if logType == LogToFile {
		launch = append(launch, logFile)
	}
	launch = append(launch, sr.standardInputFile)
	// The system's own directories are not worth reading the mount table
	// for, at every start of every service.
	skip := func(p string) bool {
		return !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "/usr/") ||
			strings.HasPrefix(p, "/bin/") || strings.HasPrefix(p, "/sbin/") || strings.HasPrefix(p, "/dev/")
	}
	return slices.DeleteFunc(launch, skip), slices.DeleteFunc(command, skip), true
}

// probePath waits until the file system path is on has answered for it,
// whatever the answer is: the launch reports what is wrong with the path. It
// opens nothing. A server is asked even for what is in the cache.
func probePath(path string) {
	var stx unix.Statx_t
	for unix.Statx(unix.AT_FDCWD, path, unix.AT_STATX_FORCE_SYNC, unix.STATX_TYPE, &stx) == unix.EINTR {
	}
}

// pathCheck is a look at a path: take gets the answer, or nil for none.
type pathCheck struct {
	check, on string // as in pathCall
	look      func() any
	take      func(any)
}

// probeCheck asks the file system path is on for an answer, whatever it is.
func (t *mountTable) probeCheck(path string, none func()) pathCheck {
	return pathCheck{"probe " + path, t.slowMounts(path),
		func() any { probePath(path); return true },
		func(v any) {
			if v == nil {
				none()
			}
		}}
}

// lookLocked makes the checks side by side, off the lock, and goes on with
// then. False means the start failed. Caller holds queueMu.
func (sr *ServiceRecord) lookLocked(checks []pathCheck, limit time.Duration, then func() bool) bool {
	if sr.startHookLocked(hookPaths,
		func(ctx context.Context) func() error {
			return func() error {
				ctx, cancel := context.WithTimeout(ctx, limit)
				defer cancel()
				calls := make([]*pathCall, len(checks))
				for i, c := range checks {
					calls[i] = startPathCall(c.check, c.on, c.look)
				}
				for i, c := range checks {
					c.take(calls[i].wait(ctx))
				}
				return nil
			}
		},
		func(_ error, cancelled bool) {
			sr.hookGoesOnLocked(func() bool {
				if cancelled {
					// With no stop asked for: the shutdown's final kill.
					sr.services.logger.Error("Service '%s': %s ended", sr.serviceName, hookPaths)
					return false
				}
				return then()
			})
		}) {
		return true
	}
	sr.services.logger.Error("Service '%s': start while a hook of it still runs", sr.serviceName)
	return false
}

// predicatePathsLocked looks at the paths of the predicates that may get no
// answer, and goes on with rest, the rest of BringUp, which evaluates the
// predicates: here and now when there is none. With an exec-condition they
// are evaluated off the lock anyway, in their order, and only what its command
// cannot do without is looked at here. False means the start failed. Caller
// holds queueMu.
func (sr *ServiceRecord) predicatePathsLocked(rest func() bool) bool {
	preds, exec := sr.predicates, sr.hasExecCondition()
	var command []string
	if exec {
		_, command, _ = sr.launchPaths()
	}
	if len(command) == 0 &&
		(exec || !slices.ContainsFunc(preds, func(p Predicate) bool { return p.checkedPath() != "" })) {
		return rest()
	}
	t := readSlowMountTable()
	if t == nil {
		return rest()
	}
	limit := pathCheckTimeout // read here, under the lock
	answers := make(map[int]predResult)
	for i, r := range sr.nameAnswers {
		answers[i] = r
	}
	var checks []pathCheck
	for _, path := range command {
		if !t.mayNotAnswerAt(path) {
			continue
		}
		checks = append(checks, t.probeCheck(path, func() {
			for i, p := range preds {
				if p.Kind == PredExecCondition {
					answers[i] = predResult{why: noPathAnswer(path, limit)}
				}
			}
		}))
	}
	for i, p := range preds {
		if !exec && t.mayNotAnswerFor(p) {
			checks = append(checks, t.predicateCheck(p, limit, func(r predResult) { answers[i] = r }))
		}
	}
	if len(checks) == 0 {
		return rest()
	}
	return sr.lookLocked(checks, limit, func() bool {
		sr.nameAnswers = answers
		defer func() { sr.nameAnswers = nil }()
		return rest()
	})
}

// predicateCheck evaluates p, which is no exec-condition.
func (t *mountTable) predicateCheck(p Predicate, limit time.Duration, take func(predResult)) pathCheck {
	on := t.slowMounts(p.checkedPath())
	if p.Kind == PredPathExistsGlob {
		on = t.slowMountsOf(p.checkedPath())
	}
	return pathCheck{p.String(), on,
		func() any { ok, why := p.Evaluate(); return predResult{ok, why} },
		func(v any) {
			r, ok := v.(predResult)
			if !ok {
				r.why = noPathAnswer(p.checkedPath(), limit)
			}
			take(r)
		}}
}

// predicateEval evaluates the predicates of a start with an exec-condition,
// one after the other and off the lock.
type predicateEval struct {
	limit time.Duration
	table *mountTable // nil: no path has to wait
	read  bool        // table is as the last command left it
}

func (e *predicateEval) evaluate(ctx context.Context, p Predicate, prep func(*exec.Cmd)) (r predResult) {
	if p.Kind == PredExecCondition {
		e.read = false // the command may mount something
	} else if p.checkedPath() != "" {
		if !e.read {
			e.table, e.read = readSlowMountTable(), true
		}
		if e.table.mayNotAnswerFor(p) {
			ctx, cancel := context.WithTimeout(ctx, e.limit)
			defer cancel()
			c := e.table.predicateCheck(p, e.limit, func(got predResult) { r = got })
			c.take(startPathCall(c.check, c.on, c.look).wait(ctx))
			return r
		}
	}
	r.ok, r.why = p.evaluateCtx(ctx, prep)
	return r
}

// bringUpPathsLocked is the rest of BringUp once the predicates hold: it logs
// what wants-mounts-for misses, fails the start when a path of required-files
// or required-dirs is not as it should be, and goes on with launch. Off the
// lock when one of these paths, or of those launch opens, may get no answer. An
// internal or triggered service has no required paths. False means the start
// failed. Caller holds queueMu.
func (sr *ServiceRecord) bringUpPathsLocked(launch func() bool) bool {
	paths, _, launches := sr.launchPaths()
	var dirs, files []string
	if launches {
		dirs, files = slices.Clone(sr.requiredDirs), slices.Clone(sr.requiredFiles)
	}
	required, wants := slices.Concat(dirs, files), slices.Clone(sr.wantsMountsFor)

	// One answer for each of wants.
	done := func(mounted []predResult, err error) bool {
		for _, r := range mounted {
			if !r.ok {
				logWarn(sr.services.logger, "Service '%s': wants-mounts-for: %s; starting without it", sr.serviceName, r.why)
			}
		}
		if err != nil {
			sr.services.logger.Error("Service '%s': %v", sr.serviceName, err)
			return false
		}
		return launch()
	}
	mounted := make([]predResult, len(wants))
	var t *mountTable
	if len(paths)+len(required)+len(wants) > 0 {
		t = readSlowMountTable()
	}
	if t == nil || !slices.ContainsFunc(slices.Concat(paths, required, wants), t.mayNotAnswerAt) {
		for i, path := range wants {
			mounted[i].ok, mounted[i].why = wantsMountsCheck(path)
		}
		return done(mounted, checkRequiredPaths(dirs, files))
	}

	limit, mountsCheck := pathCheckTimeout, wantsMountsCheck // read here, under the lock
	var checks []pathCheck
	for i, path := range wants {
		checks = append(checks, pathCheck{"wants " + path, t.slowMounts(path),
			func() any { ok, why := mountsCheck(path); return predResult{ok, why} },
			func(v any) {
				r, ok := v.(predResult)
				if !ok {
					r.why = noPathAnswer(path, limit)
				}
				mounted[i] = r
			}})
	}
	var requiredErr, launchErr error
	if len(required) > 0 {
		type result struct{ err error }
		checks = append(checks, pathCheck{fmt.Sprintf("required %q %q", dirs, files), t.slowMounts(required...),
			func() any { return result{checkRequiredPaths(dirs, files)} },
			func(v any) {
				r, ok := v.(result)
				if !ok {
					i := slices.IndexFunc(required, t.mayNotAnswerAt)
					r.err = fmt.Errorf("required paths: %s", noPathAnswer(required[max(i, 0)], limit))
				}
				requiredErr = r.err
			}})
	}
	for _, path := range paths {
		if t.mayNotAnswerAt(path) {
			checks = append(checks, t.probeCheck(path, func() { launchErr = errors.New(noPathAnswer(path, limit)) }))
		}
	}
	return sr.lookLocked(checks, limit, func() bool {
		if requiredErr == nil {
			requiredErr = launchErr
		}
		return done(mounted, requiredErr)
	})
}
