package service

import (
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// The realtime signals as glibc numbers them, which systemd's
// signal_to_string counts RTMIN+n from: the kernel's first two are
// glibc's own.
const (
	sigRTMin syscall.Signal = 34
	sigRTMax syscall.Signal = 64
)

// serviceResultEnv is $SERVICE_RESULT, $EXIT_CODE and $EXIT_STATUS as
// systemd passes them to ExecStop= and ExecStopPost= (service_set_env,
// EXEC_SETENV_RESULT, in src/core/service.c; systemd.exec(5)), for
// slinit's stop-command and finish-command.
//
// verdict is systemd's word for slinit's own failure verdict on the run
// (failedBySlinitResult) and failed whether there is one at all; exit
// is how the main process ended, nil while it still runs. The result is
// the verdict when there is one, as systemd keeps its first failure;
// else it comes from the exit as systemd's service_sigchld_event has it:
// success for a clean exit (exit code 0, a status success-exit-status
// lists, or one of a daemon's clean signals, HUP, INT, TERM and PIPE),
// exit-code, signal or core-dump otherwise. A run slinit failed for a
// reason systemd has no word for is never success. EXIT_CODE is exited,
// killed or dumped and EXIT_STATUS the code or the signal's name
// without SIG, set only when the main process ended with a status, as
// systemd sets them only once it has one.
func serviceResultEnv(verdict string, failed bool, exit *process.ChildExit, success SuccessExitStatus) []string {
	var code, status string
	if exit != nil && exit.ExecErr == nil && !exit.Vanished {
		switch ws := exit.Status; {
		case ws.Exited():
			code, status = "exited", strconv.Itoa(ws.ExitStatus())
		case ws.Signaled():
			code, status = "killed", resultSignalName(ws.Signal())
			if ws.CoreDump() {
				code = "dumped"
			}
		}
	}
	result := verdict
	if result == "" {
		var clean bool
		if code != "" {
			es := ExitStatus{WaitStatus: exit.Status, HasStatus: true}
			clean = success.Clean(es) || (code == "killed" && slices.Contains(
				[]syscall.Signal{syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGPIPE}, es.Signal()))
		}
		switch {
		case code == "" && !failed, clean && !failed:
			result = "success"
		case code == "killed":
			result = "signal"
		case code == "dumped":
			result = "core-dump"
		case code == "exited" && status != "0":
			result = "exit-code"
		default:
			// Failed with no status that says how (or exit 0).
			result = "protocol"
		}
	}
	env := []string{"SERVICE_RESULT=" + result}
	if code != "" {
		env = append(env, "EXIT_CODE="+code, "EXIT_STATUS="+status)
	}
	return env
}

// resultSignalName is systemd's signal_to_string: the name without SIG,
// RTMIN+n for a realtime signal, else the number.
func resultSignalName(sig syscall.Signal) string {
	if n := unix.SignalName(sig); n != "" {
		return strings.TrimPrefix(n, "SIG")
	}
	if sig >= sigRTMin && sig <= sigRTMax {
		return "RTMIN+" + strconv.Itoa(int(sig-sigRTMin))
	}
	return strconv.Itoa(int(sig))
}
