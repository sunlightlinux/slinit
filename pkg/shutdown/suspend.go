package shutdown

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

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
// match wins. Same shape as shutdownHookPaths and deliberately a single
// file rather than systemd's directory of scripts: slinit's house
// convention is one hook, and a hook that needs to fan out to several
// scripts can source a directory itself — which is what sunlight-os
// already does for its shutdown hook.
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
		defer restore()
	}
	runSleepHook("pre", state, logger)
	err := os.WriteFile(powerStatePath, []byte(kernelState), 0)
	// The post hook runs even when the write failed, so a pre hook that
	// stopped something always gets its counterpart. Scripts tell the
	// two apart by $1.
	runSleepHook("post", state, logger)
	if err != nil {
		return fmt.Errorf("suspend: write %s: %w", powerStatePath, err)
	}
	return nil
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
func setDiskMode(mode string) (func(), error) {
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
	return func() {
		if prev != "" && prev != mode {
			_ = os.WriteFile(powerDiskPath, []byte(prev), 0)
		}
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
