package service

import (
	"errors"
	"fmt"
	"strconv"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// reload-command (systemd's ExecReload= with a command): what slinitctl
// reload-signal runs to have a running service re-read its own
// configuration, where the daemon offers a command for it rather than a
// signal (nft, avahi-daemon -r, apachectl graceful, multipathd
// reconfigure). It runs as stop-command does: the service's run-as,
// sandbox, environment and credentials ("+" for root and no sandbox),
// with $MAINPID set to the main process, as systemd sets it for
// ExecReload=. The caller waits for it, bounded by start-timeout, as
// systemd bounds ExecReload= by TimeoutStartSec= (hook-timeout without one); a
// non-zero exit is the reload's failure, as it fails systemctl reload.
// A stop or restart asked for meanwhile ends it (endReloadLocked).
// A reload-signal set as well is sent after a command that succeeded,
// as Type=notify-reload sends ReloadSignal= after ExecReload=.
//
// reload-post-command (systemd's ExecReloadPost=, v259) runs the same
// way once the reload has succeeded: after the reload-command and the
// signal, or, with reload-notify, once the service's READY=1 ends the
// reload (reloadsignal.go).

// ErrNoReloadCommand: the service has no reload-command (or, asked for
// the post command, no reload-post-command).
var ErrNoReloadCommand = errors.New("no reload-command")

// reloadSpec is what RunReloadCommand needs of a service type: the
// command, its exec parameters with $MAINPID, and the bound. post asks
// for the reload-post-command instead. ok is false when there is no
// command; running tells whether the service can be reloaded, which it
// can be with no main process (pid 0). Caller holds queueMu.
type reloadSpec struct {
	params  process.ExecParams
	pid     int
	running bool // started: a scripted job is, with no process (pid 0)
	timeout time.Duration
}

func (s *ProcessService) reloadSpec(post bool) (reloadSpec, bool) {
	cmd := s.reloadCommand
	if post {
		cmd = s.reloadPostCommand
	}
	if len(cmd) == 0 {
		return reloadSpec{}, false
	}
	// With exit-type = cgroup or remain-after-exit the service may go on
	// with no main process, and so with no $MAINPID.
	if s.state.Load() != StateStarted || s.pid <= 0 && s.drain == nil && s.exited == nil {
		return reloadSpec{}, true
	}
	env := s.hookEnv()
	if s.pid > 0 {
		env = append(env, "MAINPID="+strconv.Itoa(s.pid))
	}
	params := process.ExecParams{
		Command:           cmd,
		WorkingDir:        s.workingDir,
		Env:               env,
		RunAsUID:          s.effectiveRunAsUID(),
		RunAsGID:          s.effectiveRunAsGID(),
		SupplementaryGIDs: s.supplementaryGIDs,
	}
	return reloadSpec{params: params, pid: s.pid, running: true, timeout: reloadBound(s.startTimeout, s.effectiveHookTimeout())}, true
}

func (s *BGProcessService) reloadSpec(post bool) (reloadSpec, bool) {
	cmd := s.reloadCommand
	if post {
		cmd = s.reloadPostCommand
	}
	if len(cmd) == 0 {
		return reloadSpec{}, false
	}
	pid := s.daemonPID
	if s.state.Load() != StateStarted || pid <= 0 && !s.exited {
		return reloadSpec{}, true
	}
	env := s.buildEnv()
	if pid > 0 { // none with remain-after-exit, the daemon gone
		env = append(env, "MAINPID="+strconv.Itoa(pid))
	}
	params := process.ExecParams{
		Command:           cmd,
		WorkingDir:        s.workingDir,
		Env:               env,
		RunAsUID:          s.effectiveRunAsUID(),
		RunAsGID:          s.effectiveRunAsGID(),
		SupplementaryGIDs: s.supplementaryGIDs,
	}
	return reloadSpec{params: params, pid: pid, running: true, timeout: reloadBound(s.startTimeout, defaultFinishTimeout)}, true
}

// A scripted job (a oneshot that stays started, nftables, apparmor)
// reloads by its command while started: there is no main process, so
// no $MAINPID, as systemd leaves it unset for a oneshot.
func (s *ScriptedService) reloadSpec(post bool) (reloadSpec, bool) {
	cmd := s.reloadCommand
	if post {
		cmd = s.reloadPostCommand
	}
	if len(cmd) == 0 {
		return reloadSpec{}, false
	}
	// Skipped by a condition, it is started without having run: not
	// running, as systemd reports such a oneshot inactive.
	if s.state.Load() != StateStarted || s.startSkipped {
		return reloadSpec{}, true
	}
	params := process.ExecParams{
		Command:           cmd,
		WorkingDir:        s.workingDir,
		Env:               s.Record().BuildEnvWithFile(s.envFiles...),
		RunAsUID:          s.effectiveRunAsUID(),
		RunAsGID:          s.effectiveRunAsGID(),
		SupplementaryGIDs: s.supplementaryGIDs,
	}
	// start-timeout bounds it, and 0 (a converted oneshot's) means no
	// bound, as systemd gives a oneshot's ExecReload= none.
	return reloadSpec{params: params, running: true, timeout: s.startTimeout}, true
}

// reloadBound is the reload's time limit: start-timeout, as systemd
// bounds ExecReload= by TimeoutStartSec=, else the hook bound.
func reloadBound(startTimeout, hook time.Duration) time.Duration {
	if startTimeout > 0 {
		return startTimeout
	}
	return hook
}

// RunReloadCommand runs svc's reload-command and waits for it. hasPID
// is false when the service is not running, which the reply reports
// as for a signal. What the command leaves behind in its process group
// is killed when it ends, as stop-command's is.
func (ss *ServiceSet) RunReloadCommand(svc Service) (hasPID bool, err error) {
	return ss.runReloadHook(svc, false)
}

// RunReloadPostCommand runs svc's reload-post-command, as
// RunReloadCommand runs the reload-command; ErrNoReloadCommand when it
// has none.
func (ss *ServiceSet) RunReloadPostCommand(svc Service) (hasPID bool, err error) {
	return ss.runReloadHook(svc, true)
}

func (ss *ServiceSet) runReloadHook(svc Service, post bool) (hasPID bool, err error) {
	what := "reload-command"
	if post {
		what = "reload-post-command"
	}
	r, ok := svc.(interface{ reloadSpec(bool) (reloadSpec, bool) })
	if !ok {
		return true, ErrNoReloadCommand
	}
	ss.queueMu.Lock()
	spec, has := r.reloadSpec(post)
	if !has {
		ss.queueMu.Unlock()
		return true, ErrNoReloadCommand
	}
	if !spec.running {
		ss.queueMu.Unlock()
		return false, nil
	}
	params := spec.params
	svc.Record().ApplyProcessAttrs(&params)
	// Beside the service's process: with delegation, in ".control".
	params.ControlProcess = true
	if priv := svc.Record().privHooks; (!post && priv.Reload) || (post && priv.ReloadPost) {
		params.FullyPrivileged()
	}
	params.ReuseCredentials = true // the running service's, left in place
	// systemd's SuccessExitStatus= covers ExecReload= too.
	success := svc.Record().SuccessExit()
	pid, exitCh, err := process.StartProcess(params)
	rec := svc.Record()
	if rec.reloadStop == nil {
		rec.reloadStop = make(chan struct{})
	}
	stopped := rec.reloadStop
	ss.queueMu.Unlock()
	if err != nil {
		return true, fmt.Errorf("%s: %w", what, err)
	}
	ss.logger.Info("Service '%s': %s started (pid %d)", svc.Name(), what, pid)
	defer process.KillProcessGroup(pid)
	var timeout <-chan time.Time // nil, for no bound, never fires
	if spec.timeout > 0 {
		t := time.NewTimer(spec.timeout)
		defer t.Stop()
		timeout = t.C
	}
	ended := func() error {
		return fmt.Errorf("%s ended: the service is being stopped", what)
	}
	select {
	case exit := <-exitCh:
		select {
		case <-stopped:
			// Its cgroup may have had the stop signal first. Whatever
			// the command made of it, the reload did not take place.
			return true, ended()
		default:
		}
		if exit.ExecErr != nil {
			return true, fmt.Errorf("%s: %w", what, exit.ExecErr)
		}
		if !success.CleanChild(exit) {
			if exit.Status.Signaled() {
				return true, fmt.Errorf("%s killed by %v", what, exit.Status.Signal())
			}
			return true, fmt.Errorf("%s exited %d", what, exit.Status.ExitStatus())
		}
		return true, nil
	case <-stopped:
		_ = process.SignalProcess(pid, syscall.SIGTERM, false)
		t := time.NewTimer(reloadStopGrace)
		defer t.Stop()
		select {
		case <-exitCh:
		case <-t.C:
			_ = syscall.Kill(pid, syscall.SIGKILL)
			<-exitCh
		}
		return true, ended()
	case <-timeout:
		_ = syscall.Kill(pid, syscall.SIGKILL)
		<-exitCh
		return true, fmt.Errorf("%s did not finish within %v; killed", what, spec.timeout)
	}
}

// reloadStopGrace is how long a reload's command has to end on the
// SIGTERM a stop sends it, before SIGKILL. The stop does not wait for it.
const reloadStopGrace = 5 * time.Second

// endReloadLocked ends the reload commands still running when the service
// is stopped or restarted, as systemd does (a stop during ExecReload=
// signals the control process). A service that goes down by itself keeps
// them: the command may be what is restarting the daemon. Caller holds
// queueMu.
func (sr *ServiceRecord) endReloadLocked() {
	// The reason, not the desired state: a service that died and is not to
	// restart has been released by now, and wants to be STOPPED too.
	if sr.reloadStop == nil || sr.stopReason == ReasonTerminated || sr.stopReason == ReasonTimedOut {
		return
	}
	close(sr.reloadStop)
	sr.reloadStop = nil
}
