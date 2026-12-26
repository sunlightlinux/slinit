package service

import (
	"context"
	"os/exec"
	"syscall"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// sandbox-hooks = yes: pre-start-command, post-start-command, pre-stop-hook,
// control-command-* and finish-command are started through slinit-runner,
// inside the service's sandbox, as systemd starts every Exec*= line. Without
// it they have the run-as user, the directory and the environment alone.
//
// What of the settings hangs on the service's cgroup is not theirs: a hook
// runs in slinit's cgroup as before, also before the service has one and
// after it has emptied it.

// SetSandboxHooks sets it.
func (sr *ServiceRecord) SetSandboxHooks(b bool) { sr.sandboxHooks = b }

// SandboxHooks returns it.
func (sr *ServiceRecord) SandboxHooks() bool { return sr.sandboxHooks }

// hookSandboxLocked is what a hook of the service is confined by, all but
// its command, directory, environment and credential, which are the
// exec.Cmd's (runHookIn). Nil for no sandbox: without sandbox-hooks, or for
// a command with systemd's "+". early: the service has no process yet, and
// its directories may not be there. Caller holds queueMu.
func (sr *ServiceRecord) hookSandboxLocked(privileged, early bool) *process.ExecParams {
	if !sr.sandboxHooks || privileged {
		return nil
	}
	p := &process.ExecParams{}
	sr.ApplyProcessAttrs(p)

	p.CgroupPath, p.CgroupSettings, p.CgroupBestEffort = "", nil, false
	p.Delegate, p.DelegateControllers, p.DelegateSubgroup = false, nil, ""
	p.DevicePolicy, p.DeviceAllow, p.DeviceFilterOwnCgroup, p.DeviceFilterRun = "", nil, false, nil
	p.IPAddressAllow, p.IPAddressDeny = nil, nil
	p.SocketBindAllow, p.SocketBindDeny = nil, nil
	p.RestrictNetworkInterfaces, p.BindNetworkInterface, p.IfaceFilterRun = nil, "", nil
	// Nor do these note the filters of what is started: with none here, they
	// would forget those the service's process runs under, which its next
	// stop-command or reload-command is to run under too.
	p.DeviceFilterBuilt, p.IfaceFilterStarted = nil, nil
	p.DetachDeviceFilter, p.DetachIPFilter, p.DetachBindFilter, p.DetachIfaceFilter = false, false, false, false
	p.Pressure, p.PressureUnset = nil, nil

	// The service's own: its sockets, input, terminal, files and debugger,
	// and its credentials, which a hook has never been given.
	p.SocketAccept, p.StdinBytes, p.StdinFile, p.OpenFiles = false, nil, "", nil
	p.TTYPath, p.TTYReset, p.TTYVHangup, p.TTYVTDisallocate = "", false, false, false
	p.TTYColumns, p.TTYRows = 0, 0
	p.DebugStop = false
	p.Credentials = nil

	p.PrivatePIDs = false // of the main process alone, as for a stop-command
	p.ControlProcess = !early
	return p
}

// runHookIn is runHook with cmd inside sandbox, which hookSandboxLocked
// gave; as runHook for nil. The caller does not hold queueMu.
func (sr *ServiceRecord) runHookIn(ctx context.Context, left *leftBehind, cmd *exec.Cmd, sandbox *process.ExecParams) error {
	if sandbox == nil {
		return runHook(ctx, left, cmd)
	}
	p := *sandbox
	p.Command, p.WorkingDir, p.Env = cmd.Args, cmd.Dir, cmd.Env
	if cmd.SysProcAttr != nil && cmd.SysProcAttr.Credential != nil {
		c := cmd.SysProcAttr.Credential
		p.RunAsUID, p.RunAsGID, p.SupplementaryGIDs = c.Uid, c.Gid, c.Groups
	}
	return left.run(ctx, hookKillGrace.Load(), func() error { return sr.runSandboxed(ctx, p) })
}

// runSandboxed starts p and waits for it; its process group is killed when
// ctx ends first. The error is RunAdhoc's: it carries the exit status.
func (sr *ServiceRecord) runSandboxed(ctx context.Context, p process.ExecParams) error {
	// A start reads what other services hold (their directories, the
	// dynamic users), as that of the main process, under the lock.
	sr.services.queueMu.Lock()
	if err := ctx.Err(); err != nil {
		sr.services.queueMu.Unlock()
		return err
	}
	pid, exitCh, err := process.StartProcess(p)
	sr.services.queueMu.Unlock()
	if err != nil {
		return err
	}
	var exit process.ChildExit
	select {
	case exit = <-exitCh:
	case <-ctx.Done():
		// Not KillProcessGroup: it reaps, and the wait would lose the exit.
		_ = process.SignalProcess(pid, syscall.SIGKILL, false)
		exit = <-exitCh
	}
	if exit.ExecErr != nil {
		return exit.ExecErr
	}
	if exit.Vanished {
		return syscall.ECHILD // as RunAdhoc for a status that is lost
	}
	return process.ExitStatusError(exit.Status)
}
