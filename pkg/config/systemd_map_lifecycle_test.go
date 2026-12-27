package config

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// lcConvert runs a unit holding the [Service] lines through both
// consumers: the converter (ConvertSystemdUnit + EmitSlinitFile, the
// emitted lines) and the direct loader (SystemdUnitToServiceDescription,
// which parses what was emitted).
func lcConvert(t *testing.T, lines string) (emitted []string, warns []SystemdWarning, desc *ServiceDescription) {
	t.Helper()
	p := writeUnit(t, t.TempDir(), "lc.service", "[Service]\nExecStart=/usr/bin/lc\n"+lines+"\n")
	cfg, warns, err := ConvertSystemdUnit(p)
	if err != nil {
		t.Fatalf("convert:\n%s\n%v", lines, err)
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	desc, err = SystemdUnitToServiceDescription(p, "lc")
	if err != nil {
		t.Fatalf("load:\n%s\n%v", lines, err)
	}
	for _, l := range strings.Split(buf.String(), "\n") {
		if l != "" && !strings.HasPrefix(l, "#") {
			emitted = append(emitted, l)
		}
	}
	return emitted, warns, desc
}

// lcWarned reports whether a warning of level holds every one of subs.
func lcWarned(warns []SystemdWarning, level string, subs ...string) bool {
	for _, w := range warns {
		if w.Level != level {
			continue
		}
		ok := true
		for _, s := range subs {
			ok = ok && strings.Contains(w.Msg, s)
		}
		if ok {
			return true
		}
	}
	return false
}

func lcEq[T comparable](what string, got, want T) error {
	if got != want {
		return fmt.Errorf("%s = %v, want %v", what, got, want)
	}
	return nil
}

func TestSystemdLifecycleMappings(t *testing.T) {
	for _, tc := range []struct {
		name  string
		unit  string
		want  []string // emitted lines, exactly
		none  []string // slinit keys that must not be emitted
		warn  []string // level, then substrings of one warning
		check func(d *ServiceDescription) error
	}{
		// Exit status lists.
		{name: "prevent", unit: "RestartPreventExitStatus=1 SIGUSR1 TEMPFAIL",
			want: []string{"normal-exit = 1 SIGUSR1 75"},
			check: func(d *ServiceDescription) error {
				if !slices.Equal(d.NormalExitCodes, []int{1, 75}) || !slices.Equal(d.NormalExitSignals, []syscall.Signal{syscall.SIGUSR1}) {
					return fmt.Errorf("normal-exit = %v %v", d.NormalExitCodes, d.NormalExitSignals)
				}
				return nil
			}},
		{name: "prevent keeps 0", unit: "RestartPreventExitStatus=0", want: []string{"normal-exit = 0"}},
		{name: "success", unit: "SuccessExitStatus=0 143 INVALIDARGUMENT TERM",
			want: []string{"success-exit-status = 143 2 SIGTERM"}, none: []string{"normal-exit"},
			check: func(d *ServiceDescription) error {
				if !slices.Equal(d.SuccessExitCodes, []int{143, 2}) || !slices.Equal(d.SuccessExitSignals, []syscall.Signal{syscall.SIGTERM}) {
					return fmt.Errorf("success-exit-status = %v %v", d.SuccessExitCodes, d.SuccessExitSignals)
				}
				return nil
			}},
		{name: "success 0 only", unit: "SuccessExitStatus=SUCCESS", none: []string{"normal-exit", "success-exit-status"}},
		{name: "success reset", unit: "SuccessExitStatus=1\nSuccessExitStatus=\nSuccessExitStatus=2",
			want: []string{"success-exit-status = 2"}},
		{name: "success and prevent kept apart", unit: "SuccessExitStatus=1\nRestartPreventExitStatus=5",
			want: []string{"normal-exit = 5", "success-exit-status = 1"}},
		{name: "bad words dropped, rest kept", unit: "SuccessExitStatus=3 BOGUS 300 sigterm",
			want: []string{"success-exit-status = 3"}, warn: []string{"WARN", "BOGUS", "left out"}},
		{name: "realtime signal", unit: "SuccessExitStatus=RTMIN+2",
			none: []string{"normal-exit", "success-exit-status"}, warn: []string{"WARN", "realtime", "success-exit-status cannot name"}},
		{name: "force", unit: "RestartForceExitStatus=7 SIGHUP",
			want: []string{"restart-force-exit-status = 7 SIGHUP"},
			check: func(d *ServiceDescription) error {
				if !slices.Equal(d.RestartForceExitCodes, []int{7}) || !slices.Equal(d.RestartForceExitSignals, []syscall.Signal{syscall.SIGHUP}) {
					return fmt.Errorf("restart-force-exit-status = %v %v", d.RestartForceExitCodes, d.RestartForceExitSignals)
				}
				return nil
			}},
		{name: "force, realtime signal", unit: "RestartForceExitStatus=7 RTMIN+2",
			want: []string{"restart-force-exit-status = 7"}, warn: []string{"WARN", "realtime", "restart-force-exit-status cannot name"}},
		// systemd asks RestartPreventExitStatus= first, slinit the other.
		{name: "force and prevent", unit: "RestartForceExitStatus=7 SIGHUP SIGKILL\nRestartPreventExitStatus=KILL 7",
			want: []string{"restart-force-exit-status = SIGHUP", "normal-exit = SIGKILL 7"}},
		{name: "force and prevent alike", unit: "RestartPreventExitStatus=SIGKILL\nRestartForceExitStatus=SIGKILL",
			want: []string{"normal-exit = SIGKILL"}, none: []string{"restart-force-exit-status"}},

		// Killing.
		{name: "kill-mode", unit: "KillMode=control-group", want: []string{"kill-mode = control-group"},
			check: func(d *ServiceDescription) error { return lcEq("KillMode", d.KillMode, service.KillModeControlGroup) }},
		{name: "kill-mode process", unit: "KillMode=process", want: []string{"kill-mode = process"},
			check: func(d *ServiceDescription) error { return lcEq("KillMode", d.KillMode, service.KillModeProcess) }},
		{name: "kill-mode none", unit: "KillMode=none", want: []string{"kill-mode = none"},
			warn: []string{"NOTE", "final-kill-signal"}},
		{name: "kill-mode bad", unit: "KillMode=all", none: []string{"kill-mode"}, warn: []string{"WARN", "KillMode=all ignored"}},
		{name: "final signal", unit: "FinalKillSignal=QUIT", want: []string{"final-kill-signal = SIGQUIT"},
			check: func(d *ServiceDescription) error { return lcEq("FinalKillSignal", d.FinalKillSignal, syscall.SIGQUIT) }},
		{name: "signal by number", unit: "FinalKillSignal=9", want: []string{"final-kill-signal = 9"}},
		{name: "realtime by name", unit: "RestartKillSignal=SIGRTMIN+1", want: []string{"restart-kill-signal = 35"},
			check: func(d *ServiceDescription) error {
				return lcEq("RestartKillSignal", d.RestartKillSignal, syscall.Signal(35))
			}},
		{name: "rtmax", unit: "RestartKillSignal=RTMAX-4", want: []string{"restart-kill-signal = 60"}},
		// systemd's names are case-sensitive; slinit's are not, so the
		// conv must refuse what systemd refuses.
		{name: "signal case", unit: "WatchdogSignal=sigusr1", none: []string{"watchdog-signal"}, warn: []string{"WARN", "WatchdogSignal"}},
		{name: "signal 0", unit: "WatchdogSignal=0", none: []string{"watchdog-signal"}, warn: []string{"WARN", "WatchdogSignal"}},
		{name: "watchdog signal", unit: "WatchdogSignal=SIGUSR2", want: []string{"watchdog-signal = SIGUSR2"},
			check: func(d *ServiceDescription) error { return lcEq("WatchdogSignal", d.WatchdogSignal, syscall.SIGUSR2) }},
		{name: "reload signal", unit: "ReloadSignal=SIGHUP\nReloadSignal=USR1", want: []string{"reload-signal = SIGUSR1"},
			check: func(d *ServiceDescription) error { return lcEq("ReloadSignal", d.ReloadSignal, syscall.SIGUSR1) }},
		{name: "no SIGKILL", unit: "SendSIGKILL=off", want: []string{"survive-final-kill-signal = yes"},
			warn: []string{"NOTE", "SendSIGKILL"},
			check: func(d *ServiceDescription) error {
				return lcEq("SurviveFinalKillSignal", d.SurviveFinalKillSignal, true)
			}},
		{name: "SIGKILL", unit: "SendSIGKILL=yes", want: []string{"survive-final-kill-signal = no"}},
		{name: "stop failure abort", unit: "TimeoutStopFailureMode=abort", want: []string{"timeout-stop-failure-mode = abort"},
			warn: []string{"NOTE", "timeout-abort-sec"},
			check: func(d *ServiceDescription) error {
				return lcEq("mode", d.TimeoutStopFailureMode, service.TimeoutFailureAbort)
			}},
		{name: "start failure kill", unit: "TimeoutStartFailureMode=kill", want: []string{"timeout-start-failure-mode = kill"},
			check: func(d *ServiceDescription) error {
				return lcEq("mode", d.TimeoutStartFailureMode, service.TimeoutFailureKill)
			}},
		{name: "exit type", unit: "ExitType=cgroup", want: []string{"exit-type = cgroup"},
			check: func(d *ServiceDescription) error { return lcEq("ExitType", d.ExitType, service.ExitTypeCgroup) }},
		{name: "oom", unit: "OOMPolicy=kill", want: []string{"oom-policy = kill"},
			check: func(d *ServiceDescription) error { return lcEq("OOMPolicy", d.OOMPolicy, service.OOMKill) }},
		{name: "oom case", unit: "OOMPolicy=Kill", none: []string{"oom-policy"}, warn: []string{"WARN", "OOMPolicy=Kill ignored"}},

		// Restart and rate limit.
		// systemd's on-abnormal and on-abort restart after an unclean
		// signal (and on-abnormal after a timeout or the watchdog), never
		// after an exit code; on-failure restarted after one too. The
		// NOTE says where slinit still differs: its clean signals, the
		// start timeout.
		{name: "restart on-abnormal", unit: "Restart=on-abnormal\nRestartPreventExitStatus=SIGUSR1",
			want: []string{"restart = on-failure"}, warn: []string{"NOTE", "Restart=on-abnormal", "normal-exit",
				"start timeout", "SIGPIPE", "SIGUSR1"},
			check: func(d *ServiceDescription) error {
				if len(d.NormalExitCodes) != 255 || d.NormalExitCodes[0] != 1 || d.NormalExitCodes[254] != 255 {
					return fmt.Errorf("normal-exit codes = %v, want 1-255", d.NormalExitCodes)
				}
				return lcEq("normal-exit signals", fmt.Sprint(d.NormalExitSignals), "[user defined signal 1]")
			}},
		{name: "restart on-abort", unit: "Restart=on-abort",
			want: []string{"restart = on-failure"}, warn: []string{"NOTE", "Restart=on-abort", "watchdog",
				"runtime-max-sec", "SIGPIPE"},
			check: func(d *ServiceDescription) error { return lcEq("normal-exit codes", len(d.NormalExitCodes), 255) }},
		{name: "restart on-abnormal then on-failure", unit: "Restart=on-abnormal\nRestart=on-failure",
			check: func(d *ServiceDescription) error { return lcEq("normal-exit codes", len(d.NormalExitCodes), 0) }},
		{name: "restart on-abnormal oneshot", unit: "Type=oneshot\nRestart=on-abnormal", none: []string{"normal-exit"}},
		// systemd's on-watchdog restarts after the watchdog only, never
		// after an exit code or a signal; on-failure with every exit
		// code and every signal slinit can name in normal-exit leaves the
		// watchdog's own restart, which normal-exit does not gate. It
		// was on-failure alone, which restarts after any failure.
		{name: "restart on-watchdog", unit: "Restart=on-watchdog",
			want: []string{"restart = on-failure"}, warn: []string{"NOTE", "Restart=on-watchdog", "watchdog",
				"runtime-max-sec", "realtime"},
			check: func(d *ServiceDescription) error {
				if len(d.NormalExitCodes) != 255 {
					return fmt.Errorf("normal-exit codes = %d, want 255", len(d.NormalExitCodes))
				}
				for _, sig := range []syscall.Signal{syscall.SIGSEGV, syscall.SIGABRT, syscall.SIGKILL, syscall.SIGTERM, syscall.SIGSYS} {
					if !slices.Contains(d.NormalExitSignals, sig) {
						return fmt.Errorf("normal-exit signals %v lack %v", d.NormalExitSignals, sig)
					}
				}
				return nil
			}},
		// systemd restarts after a status RestartForceExitStatus= lists
		// whatever Restart= says, and slinit's list wins over the
		// normal-exit on-watchdog is made of.
		{name: "restart on-watchdog with a forced signal", unit: "Restart=on-watchdog\nRestartForceExitStatus=SIGABRT 3",
			want: []string{"restart-force-exit-status = SIGABRT 3"}},
		{name: "restart on-watchdog forking", unit: "Type=forking\nPIDFile=/run/d.pid\nRestart=on-watchdog",
			want: []string{"restart = on-failure"}, none: []string{"normal-exit"},
			warn: []string{"NOTE", "Restart=on-watchdog", "Type=forking", "exit code"}},
		// A Type=forking daemon is not slinit's child: how it ended is
		// not known, so it comes back after an exit code as well, and
		// normal-exit could not change that.
		{name: "restart on-abnormal forking", unit: "Type=forking\nPIDFile=/run/d.pid\nRestart=on-abnormal",
			want: []string{"restart = on-failure"}, none: []string{"normal-exit"},
			warn: []string{"NOTE", "Restart=on-abnormal", "Type=forking", "exit code"}},
		{name: "restart on-abort forking", unit: "Type=forking\nPIDFile=/run/d.pid\nRestart=on-abort",
			want: []string{"restart = on-failure"}, none: []string{"normal-exit"},
			warn: []string{"NOTE", "Restart=on-abort", "Type=forking", "exit code"}},
		{name: "restart mode", unit: "RestartMode=direct", want: []string{"restart-mode = direct"},
			check: func(d *ServiceDescription) error {
				return lcEq("RestartMode", d.RestartMode, service.RestartModeDirect)
			}},
		{name: "restart mode debug", unit: "RestartMode=debug", want: []string{"restart-mode = normal"}, warn: []string{"NOTE", "debug"}},
		{name: "restart jitter", unit: "RestartRandomizedDelaySec=1min 500ms", want: []string{"restart-randomized-delay = 60.5"},
			check: func(d *ServiceDescription) error {
				return lcEq("RestartRandomizedDelay", d.RestartRandomizedDelay, 60500*time.Millisecond)
			}},
		{name: "restart jitter infinity", unit: "RestartRandomizedDelaySec=infinity", none: []string{"restart-randomized-delay"},
			warn: []string{"WARN", "RestartRandomizedDelaySec=infinity ignored"}},
		{name: "start limit", unit: "StartLimitBurst=5\nStartLimitInterval=1min 30s",
			want: []string{"restart-limit-count = 5", "restart-limit-interval = 90"}, warn: []string{"NOTE", "every start"},
			check: func(d *ServiceDescription) error {
				if err := lcEq("RestartLimitCount", d.RestartLimitCount, 5); err != nil {
					return err
				}
				return lcEq("RestartInterval", d.RestartInterval, 90*time.Second)
			}},
		{name: "start limit off", unit: "StartLimitBurst=0", want: []string{"restart-limit-count = 0"}},
		{name: "start limit forever", unit: "StartLimitInterval=infinity", want: []string{"restart-limit-interval = infinity"},
			check: func(d *ServiceDescription) error {
				return lcEq("RestartInterval", d.RestartInterval, maxConfigDuration)
			}},
		{name: "start limit bad", unit: "StartLimitBurst=-1", none: []string{"restart-limit-count"}, warn: []string{"WARN", "StartLimitBurst"}},

		// Actions.
		{name: "failure action", unit: "FailureAction=poweroff", want: []string{"failure-action = poweroff"},
			check: func(d *ServiceDescription) error {
				return lcEq("FailureAction", d.FailureAction, service.ActionPoweroff)
			}},
		{name: "forced action", unit: "FailureAction=reboot-force", want: []string{"failure-action = reboot"}, warn: []string{"NOTE", "reboot-force"}},
		{name: "kexec", unit: "StartLimitAction=kexec", want: []string{"start-limit-action = kexec"},
			check: func(d *ServiceDescription) error {
				return lcEq("StartLimitAction", d.StartLimitAction, service.ActionKexec)
			}},
		{name: "soft-reboot-force", unit: "FailureAction=soft-reboot-force", want: []string{"failure-action = soft-reboot"},
			warn: []string{"NOTE", "soft-reboot-force", "stops the services in order first"},
			check: func(d *ServiceDescription) error {
				return lcEq("FailureAction", d.FailureAction, service.ActionSoftReboot)
			}},
		{name: "exit-force", unit: "StartLimitAction=exit-force", want: []string{"start-limit-action = exit"}},
		{name: "action bad", unit: "FailureAction=", none: []string{"failure-action"}, warn: []string{"WARN", "FailureAction"}},
		{name: "reboot argument", unit: "RebootArgument=a$b %n", want: []string{"reboot-argument = a$$b lc.service"},
			check: func(d *ServiceDescription) error { return lcEq("RebootArgument", d.RebootArgument, "a$b lc.service") }},

		// Runtime limit.
		{name: "runtime max", unit: "RuntimeMaxSec=1d", want: []string{"runtime-max-sec = 86400s"}, warn: []string{"NOTE", "timed out", "restart= applies"},
			check: func(d *ServiceDescription) error { return lcEq("RuntimeMaxSec", d.RuntimeMaxSec, 24*time.Hour) }},
		{name: "runtime max fraction", unit: "RuntimeMaxSec=500ms", want: []string{"runtime-max-sec = 0.5s"}},
		{name: "runtime max reset", unit: "RuntimeMaxSec=10\nRuntimeMaxSec=infinity", none: []string{"runtime-max-sec"},
			check: func(d *ServiceDescription) error { return lcEq("RuntimeMaxSec", d.RuntimeMaxSec, time.Duration(0)) }},
		{name: "runtime max 0", unit: "RuntimeMaxSec=0", none: []string{"runtime-max-sec"}, warn: []string{"WARN", "RuntimeMaxSec=0 ignored"}},
		{name: "runtime max huge", unit: "RuntimeMaxSec=500y", none: []string{"runtime-max-sec"}},
		{name: "runtime extra", unit: "RuntimeRandomizedExtraSec=5min", want: []string{"runtime-randomized-extra = 300"},
			check: func(d *ServiceDescription) error {
				return lcEq("RuntimeRandomizedExtra", d.RuntimeRandomizedExtra, 5*time.Minute)
			}},

		// Process setup.
		{name: "sigpipe", unit: "IgnoreSIGPIPE=off", want: []string{"ignore-sigpipe = no"},
			check: func(d *ServiceDescription) error {
				if d.IgnoreSIGPIPE == nil || *d.IgnoreSIGPIPE {
					return fmt.Errorf("IgnoreSIGPIPE = %v, want explicit no", d.IgnoreSIGPIPE)
				}
				return nil
			}},
		{name: "sigpipe bad", unit: "IgnoreSIGPIPE=maybe", none: []string{"ignore-sigpipe"}, warn: []string{"WARN", "IgnoreSIGPIPE=maybe"}},
		{name: "guess", unit: "GuessMainPID=y", want: []string{"guess-main-pid = yes"},
			check: func(d *ServiceDescription) error { return lcEq("GuessMainPID", d.GuessMainPID, true) }},
		{name: "notify access", unit: "NotifyAccess=all", want: []string{"notify-access = all"},
			check: func(d *ServiceDescription) error {
				return lcEq("NotifyAccess", d.NotifyAccess, service.NotifyAccessAll)
			}},
		{name: "bus name", unit: "Type=dbus\nBusName=org.example.%N", want: []string{"bus-name = org.example.lc"}, warn: []string{"NOTE", "system bus"},
			check: func(d *ServiceDescription) error { return lcEq("BusName", d.BusName, "org.example.lc") }},
		{name: "bus name empty", unit: "BusName=org.example.A\nBusName=\nType=dbus", want: []string{"bus-name = org.example.A"},
			warn: []string{"WARN", "BusName="}},
		{name: "fd store", unit: "FileDescriptorStoreMax=16\nFileDescriptorStorePreserve=restart",
			want: []string{"file-descriptor-store-max = 16", "file-descriptor-store-preserve = no"},
			check: func(d *ServiceDescription) error {
				if err := lcEq("FileDescriptorStoreMax", d.FileDescriptorStoreMax, 16); err != nil {
					return err
				}
				return lcEq("FileDescriptorStorePreserve", d.FileDescriptorStorePreserve, "no")
			}},
		{name: "fd store yes", unit: "FileDescriptorStorePreserve=on", want: []string{"file-descriptor-store-preserve = yes"}},
		{name: "fd store no", unit: "FileDescriptorStorePreserve=no", want: []string{"file-descriptor-store-preserve = no"},
			warn: []string{"NOTE", "every stop"}},
		{name: "fd store on-success", unit: "FileDescriptorStorePreserve=on-success", want: []string{"file-descriptor-store-preserve = on-success"}},
		{name: "fd store bad", unit: "FileDescriptorStoreMax=lots", none: []string{"file-descriptor-store-max"}, warn: []string{"WARN", "FileDescriptorStoreMax"}},

		// ExecCondition.
		{name: "condition", unit: "ExecCondition=/usr/bin/test -f \"/etc/a b\"",
			want: []string{`exec-condition = '/usr/bin/test' '-f' '/etc/a b'`}, warn: []string{"NOTE", "exit 255"},
			check: func(d *ServiceDescription) error {
				if len(d.Predicates) != 1 || d.Predicates[0].Kind != service.PredExecCondition ||
					d.Predicates[0].Param != `'/usr/bin/test' '-f' '/etc/a b'` {
					return fmt.Errorf("predicates = %+v", d.Predicates)
				}
				return nil
			}},
		{name: "conditions accumulate", unit: "ExecCondition=/bin/a\nExecCondition=+/bin/b ; /bin/c \"it's\"",
			want: []string{"exec-condition = '/bin/a'", "exec-condition = +'/bin/b'", `exec-condition = '/bin/c' 'it'\''s'`},
			check: func(d *ServiceDescription) error {
				if len(d.Predicates) != 3 || !d.Predicates[1].Privileged || d.Predicates[0].Privileged {
					return fmt.Errorf("predicates = %+v", d.Predicates)
				}
				return nil
			}},
		{name: "condition reset", unit: "ExecCondition=/bin/a\nExecCondition=\nExecCondition=/bin/b",
			want:  []string{"exec-condition = '/bin/b'"},
			check: func(d *ServiceDescription) error { return lcEq("predicates", len(d.Predicates), 1) }},
		{name: "condition dash", unit: "ExecCondition=-/bin/false",
			want: []string{`exec-condition = '/bin/sh' '-c' '"$@" || :' 'sh' '/bin/false'`}},
		{name: "condition dollar", unit: "ExecCondition=/bin/echo $$x",
			want:  []string{"exec-condition = '/bin/echo' '$$x'"},
			check: func(d *ServiceDescription) error { return lcEq("param", d.Predicates[0].Param, "'/bin/echo' '$x'") }},

		// systemd expands a condition's variables from the unit's
		// environment, EnvironmentFile= included, when it runs it
		// (selinux-check-proper-disable.service); slinit expanded them
		// at load from its own, so "$SELINUX" was empty.
		{name: "condition variable", unit: "EnvironmentFile=/etc/x\nExecCondition=test \"$SEL\" = disabled",
			want: []string{`exec-condition = set -f; 'test' $$SEL '=' 'disabled'`}, warn: []string{"NOTE", "environment, env-file"},
			check: func(d *ServiceDescription) error {
				return lcEq("param", d.Predicates[0].Param, `set -f; 'test' $SEL '=' 'disabled'`)
			}},
		{name: "condition braced variable", unit: "ExecCondition=/bin/test \"${A}x\" = y",
			want: []string{`exec-condition = set -f; '/bin/test' "$${A}x" '=' 'y'`}},
		{name: "condition dash variable", unit: "ExecCondition=-/bin/test $A",
			want: []string{`exec-condition = set -f; '/bin/test' $$A || :`}},

		// RemainAfterExit= and WatchdogSec=.
		{name: "remain", unit: "RemainAfterExit=yes", want: []string{"remain-after-exit = yes", "slice = system.slice"},
			warn: []string{"NOTE", "SIGPIPE ended"}},
		{name: "remain, kill mode", unit: "RemainAfterExit=yes\nKillMode=process",
			want: []string{"remain-after-exit = yes"}, none: []string{"slice"}},
		{name: "remain oneshot", unit: "RemainAfterExit=yes\nType=oneshot", none: []string{"remain-after-exit", "slice"}},
		// rc-local.service, which slinit did not start.
		{name: "remain forking, no main process", unit: "Type=forking\nGuessMainPID=no\nRemainAfterExit=yes",
			want: []string{"remain-after-exit = yes", "guess-main-pid = no", "slice = system.slice"}},
		{name: "remain forking", unit: "Type=forking\nRemainAfterExit=yes",
			want: []string{"remain-after-exit = yes", "guess-main-pid = yes"}, warn: []string{"NOTE", "also after a crash"}},
		{name: "remain forking, restart", unit: "Type=forking\nPIDFile=/run/x.pid\nRemainAfterExit=yes\nRestart=on-failure",
			want: []string{"remain-after-exit = yes"}, warn: []string{"NOTE", "cannot tell how a daemon ended"}},
		{name: "remain bad", unit: "RemainAfterExit=perhaps", warn: []string{"WARN", "RemainAfterExit=perhaps ignored"}},
		{name: "watchdog", unit: "WatchdogSec=30s", none: []string{"watchdog-timeout"}, warn: []string{"NOTE", "WATCHDOG=1"}},

		// Gaps.
		{name: "abort sec", unit: "TimeoutAbortSec=30", none: []string{"timeout-abort-sec"},
			warn: []string{"NOTE", "TimeoutAbortSec=30 has no slinit equivalent"}},
		{name: "steps", unit: "RestartSteps=5\nRestartMaxDelaySec=1min",
			want: []string{"restart-steps = 5", "restart-delay-cap = 60", "restart-delay = 0.1"},
			none: []string{"restart-max-delay", "restart-delay-step"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			emitted, warns, desc := lcConvert(t, tc.unit)
			for _, w := range tc.want {
				if !slices.Contains(emitted, w) {
					t.Errorf("%q not emitted:\n%s", w, strings.Join(emitted, "\n"))
				}
			}
			for _, k := range tc.none {
				for _, l := range emitted {
					if strings.HasPrefix(l, k+" =") {
						t.Errorf("%q emitted", l)
					}
				}
			}
			if len(tc.warn) > 0 && !lcWarned(warns, tc.warn[0], tc.warn[1:]...) {
				t.Errorf("no %s with %q among %+v", tc.warn[0], tc.warn[1:], warns)
			}
			if tc.check != nil {
				if err := tc.check(desc); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// A value that only restates systemd's default, or turns the directive
// off, needs no word.
func TestSystemdLifecycleQuietDefaults(t *testing.T) {
	for _, unit := range []string{
		"RemainAfterExit=no", "WatchdogSec=0", "WatchdogSec=infinity", "SendSIGHUP=no",
		"PermissionsStartOnly=false", "RestartSteps=0", "KillMode=control-group", "BusPolicy=talk org.x",
		"SysVStartPriority=5", "TimeoutCleanSec=10",
		"RemainAfterExit=yes\nType=forking\nGuessMainPID=no\nKillMode=process", // no daemon to follow
		"RemainAfterExit=yes\nKillMode=process\nSuccessExitStatus=SIGHUP SIGINT SIGTERM SIGPIPE",
	} {
		_, warns, _ := lcConvert(t, unit)
		for _, w := range warns {
			if strings.Contains(w.Msg, strings.SplitN(unit, "=", 2)[0]) {
				t.Errorf("%s: %s %s", unit, w.Level, w.Msg)
			}
		}
	}
}

// Every lifecycle directive reaches the registry, not the bespoke switch:
// WatchdogSec= and FileDescriptorStoreMax= had cases that only said "map
// it by hand".
func TestSystemdLifecycleRegistered(t *testing.T) {
	for _, k := range []string{"WatchdogSec", "FileDescriptorStoreMax", "KillMode", "SuccessExitStatus", "RemainAfterExit"} {
		if _, ok := sdServiceRules[k]; !ok {
			t.Errorf("%s has no rule", k)
		}
	}
	_, warns, _ := lcConvert(t, "FileDescriptorStoreMax=4")
	if lcWarned(warns, "NOTE", "review manually") {
		t.Error("FileDescriptorStoreMax= still reaches its bespoke case")
	}
}

// The tables are systemd's: spot-check them against the numbers in
// src/shared/exit-status.h and signal-util.c.
func TestSystemdLifecycleTables(t *testing.T) {
	for name, code := range map[string]int{"CHDIR": 200, "STDERR": 222, "PAM": 224, "RUNTIME_DIRECTORY": 233,
		"CHOWN": 235, "MEMORY_THP": 246, "EXCEPTION": 255, "CONFIG": 78, "NOTRUNNING": 7} {
		if lcExitStatusNames[name] != code {
			t.Errorf("%s = %d, want %d", name, lcExitStatusNames[name], code)
		}
	}
	// Every name the conv emits is one slinit's parser takes.
	for n := range lcSignalNames {
		if _, err := parseSignal("SIG" + n); err != nil {
			t.Errorf("slinit does not know SIG%s: %v", n, err)
		}
	}
	for in, want := range map[string]string{"RTMIN": "34", "RTMAX": "64", "SIGRTMIN+30": "64", "RTMAX-30": "34", "64": "64"} {
		if got, err := lcSignalFrom(in); err != nil || got != want {
			t.Errorf("%s → %q, %v; want %s", in, got, err, want)
		}
	}
	for _, in := range []string{"RTMIN+31", "RTMIN-1", "RTMAX+1", "65", "TERM ", "Term"} {
		if got, err := lcSignalFrom(in); err == nil {
			t.Errorf("%q → %q, want an error", in, got)
		}
	}
}

// The two exit status lists are kept apart, each in its own setting: an
// empty assignment of one resets that one only.
func TestSystemdExitListsOrder(t *testing.T) {
	sdOrders(t, "RestartPreventExitStatus=42\nRestartPreventExitStatus=", "SuccessExitStatus=143", func(t *testing.T, r sdOrderResult) {
		sdWant(t, r, "success-exit-status", "143")
		if got := exLines(r.out, "normal-exit"); len(got) != 0 {
			t.Errorf("%s: normal-exit = %q after its reset", r.how, got)
		}
	})
	sdOrders(t, "SuccessExitStatus=143\nSuccessExitStatus=", "RestartPreventExitStatus=42", func(t *testing.T, r sdOrderResult) {
		sdWant(t, r, "normal-exit", "42")
		if got := exLines(r.out, "success-exit-status"); len(got) != 0 {
			t.Errorf("%s: success-exit-status = %q after its reset", r.how, got)
		}
	})
	sdOrders(t, "SuccessExitStatus=143 SIGTERM", "RestartPreventExitStatus=143 7", func(t *testing.T, r sdOrderResult) {
		sdWant(t, r, "normal-exit", "143 7")
		sdWant(t, r, "success-exit-status", "143 SIGTERM")
	})
}

// SuccessExitStatus= is carried whole now: no note says it falls short,
// beside an action or a restart setting or not.
func TestSystemdSuccessExitStatusCarried(t *testing.T) {
	for _, other := range []string{"FailureAction=reboot", "Restart=always", "Restart=on-failure", "SuccessAction=poweroff"} {
		sdOrders(t, "SuccessExitStatus=143", other, func(t *testing.T, r sdOrderResult) {
			sdWant(t, r, "success-exit-status", "143")
			if exHas(r.warns, "NOTE", "SuccessExitStatus=") || exHas(r.warns, "WARN", "SuccessExitStatus=") {
				t.Errorf("%s: SuccessExitStatus= still reported short: %v", r.how, r.warns)
			}
		})
	}
}

// RuntimeMaxSec= is ignored on a oneshot in systemd, wherever Type= is;
// with Restart= it is carried, as runtime-max-sec now fails the run.
func TestSystemdRuntimeMaxOrder(t *testing.T) {
	sdOrders(t, "RuntimeMaxSec=1d", "Type=oneshot", func(t *testing.T, r sdOrderResult) {
		sdWant(t, r, "runtime-max-sec")
		sdWarn(t, r, "NOTE", "RuntimeMaxSec=1d", "Type=oneshot")
	})
	sdOrders(t, "RuntimeMaxSec=1d", "Restart=always", func(t *testing.T, r sdOrderResult) {
		sdWant(t, r, "runtime-max-sec", "86400s")
	})
}

// BusName= gates readiness in slinit, so only Type=dbus carries it.
func TestSystemdBusNameOrder(t *testing.T) {
	sdOrders(t, "BusName=org.example.Ord", "Type=dbus", func(t *testing.T, r sdOrderResult) {
		sdWant(t, r, "bus-name", "org.example.Ord")
		if r.desc.BusName != "org.example.Ord" {
			t.Errorf("%s: BusName = %q", r.how, r.desc.BusName)
		}
	})
	sdOrders(t, "BusName=org.example.Ord", "Type=notify", func(t *testing.T, r sdOrderResult) {
		sdWant(t, r, "bus-name")
		sdWarn(t, r, "NOTE", "BusName=org.example.Ord", "not carried")
		if r.desc.BusName != "" {
			t.Errorf("%s: BusName = %q", r.how, r.desc.BusName)
		}
	})
}

// RestartForceExitStatus=0 is kept: slinit's IsForceRestartExit takes
// it. A oneshot that succeeded is not restarted, in slinit as in systemd;
// one that failed is in systemd alone, which is a WARN.
func TestSystemdRestartForceZero(t *testing.T) {
	emitted, _, desc := lcConvert(t, "RestartForceExitStatus=0 3")
	if !slices.Contains(emitted, "restart-force-exit-status = 0 3") || !slices.Equal(desc.RestartForceExitCodes, []int{0, 3}) {
		t.Errorf("emitted %q, parsed %v", emitted, desc.RestartForceExitCodes)
	}
	sdOrders(t, "RestartForceExitStatus=0 3", "Type=oneshot", func(t *testing.T, r sdOrderResult) {
		sdWarn(t, r, "WARN", "RestartForceExitStatus=", "oneshot", "slinit does not")
	})
	if _, warns, _ := lcConvert(t, "Type=oneshot\nRestartForceExitStatus=0"); lcWarned(warns, "WARN", "RestartForceExitStatus") {
		t.Errorf("RestartForceExitStatus=0 on a oneshot, which restarts nothing: %v", warns)
	}
}

// A Type=forking unit with no PIDFile= has its main process guessed, as
// GuessMainPID= is on by default; it was converted to a service that could
// not start. A PIDFile= or a GuessMainPID=no stands.
func TestSystemdForkingWithoutPIDFile(t *testing.T) {
	for _, tc := range []struct {
		unit        string
		guess, warn bool
	}{
		{"Type=forking", true, false},
		{"Type=forking\nGuessMainPID=yes", true, false},
		{"Type=forking\nGuessMainPID=no", false, true},
		{"Type=forking\nPIDFile=/run/d.pid", false, false},
		{"Type=forking\nPIDFile=/run/d.pid\nGuessMainPID=no", false, false},
		{"Type=simple", false, false},
	} {
		emitted, warns, desc := lcConvert(t, tc.unit)
		if desc.GuessMainPID != tc.guess {
			t.Errorf("%q: guess-main-pid = %v, want %v (emitted %q)", tc.unit, desc.GuessMainPID, tc.guess, emitted)
		}
		if got := lcWarned(warns, "WARN", "GuessMainPID"); got != tc.warn {
			t.Errorf("%q: warned %v, want %v: %v", tc.unit, got, tc.warn, warns)
		}
	}
}

// What is read from the service's own cgroup needs one: such a unit gets
// the slice systemd puts it in, unless it names one or does not need it.
func TestSystemdLifetimeSlice(t *testing.T) {
	for _, tc := range []struct{ unit, slice string }{
		{"Type=forking", "system.slice"},
		{"Type=forking\nPIDFile=/run/d.pid", ""},
		{"Type=forking\nGuessMainPID=no", ""},
		{"Type=forking\nSlice=own.slice", "own.slice"},
		{"ExitType=cgroup", "system.slice"},
		{"ExitType=cgroup\nSlice=own.slice", "own.slice"},
		{"ExitType=main", ""},
		{"Type=simple", ""},
	} {
		_, warns, desc := lcConvert(t, tc.unit)
		if desc.Slice != tc.slice {
			t.Errorf("%q: slice = %q, want %q", tc.unit, desc.Slice, tc.slice)
		}
		if got, want := lcWarned(warns, "NOTE", "slice = system.slice"), tc.slice == "system.slice"; got != want {
			t.Errorf("%q: slice noted %v, want %v: %v", tc.unit, got, want, warns)
		}
	}
}

// An empty signal assignment resets it; exit as an action gets a note.
func TestSystemdLifecycleNits(t *testing.T) {
	for _, k := range []string{"FinalKillSignal", "RestartKillSignal", "WatchdogSignal"} {
		emitted, warns, _ := lcConvert(t, k+"=SIGQUIT\n"+k+"=")
		for _, l := range emitted {
			if strings.Contains(l, "-signal = ") {
				t.Errorf("%s= did not reset: %q", k, l)
			}
		}
		if lcWarned(warns, "WARN", k) {
			t.Errorf("%s=: %v", k, warns)
		}
	}
	if _, warns, _ := lcConvert(t, "FailureAction=exit"); !lcWarned(warns, "NOTE", "powers off", "PID 1") {
		t.Errorf("FailureAction=exit: %v", warns)
	}
}

func TestSystemdSendSIGHUP(t *testing.T) {
	for val, want := range map[string]bool{"yes": true, "true": true, "no": false} {
		emitted, warns, desc := lcConvert(t, "SendSIGHUP="+val)
		if desc.SendSIGHUP != want {
			t.Errorf("SendSIGHUP=%s: send-sighup %v, want %v (emitted %q)", val, desc.SendSIGHUP, want, emitted)
		}
		for _, w := range warns {
			if strings.Contains(w.Msg, "SendSIGHUP") {
				t.Errorf("SendSIGHUP=%s warned: %v", val, w)
			}
		}
	}
}

func TestSystemdRestartSteps(t *testing.T) {
	for _, tc := range []struct {
		lines        string
		steps        int
		delay, cap   time.Duration
		warnContains string
	}{
		{lines: "RestartSec=1\nRestartSteps=5\nRestartMaxDelaySec=1min", steps: 5, delay: time.Second, cap: time.Minute},
		// In either order, in a drop-in or not: decided once the unit is read.
		{lines: "RestartMaxDelaySec=30s\nRestartSteps=3\nRestartSec=2", steps: 3, delay: 2 * time.Second, cap: 30 * time.Second},
		// No RestartSec=: systemd's 100ms.
		{lines: "RestartSteps=4\nRestartMaxDelaySec=10", steps: 4, delay: 100 * time.Millisecond, cap: 10 * time.Second},
		{lines: "RestartSteps=4", warnContains: "without RestartMaxDelaySec"},
		{lines: "RestartMaxDelaySec=10", warnContains: "without RestartSteps"},
		{lines: "RestartSteps=4\nRestartMaxDelaySec=infinity", warnContains: "without RestartMaxDelaySec"},
		// Below RestartSec=: RestartSec= drops to it and there is no curve.
		{lines: "RestartSec=20\nRestartSteps=4\nRestartMaxDelaySec=5", delay: 5 * time.Second, warnContains: "not above RestartSec"},
		{lines: "RestartSec=0\nRestartSteps=4\nRestartMaxDelaySec=5", warnContains: "RestartSec=0"},
		{lines: "RestartSteps=lots\nRestartMaxDelaySec=5", warnContains: "not 0 to 3000"},
	} {
		_, warns, desc := lcConvert(t, tc.lines)
		if desc.RestartSteps != tc.steps || (tc.delay != 0 && desc.RestartDelay != tc.delay) || (tc.cap != 0 && desc.RestartDelayCap != tc.cap) {
			t.Errorf("%q: steps %d delay %v cap %v, want %d %v %v", tc.lines, desc.RestartSteps, desc.RestartDelay, desc.RestartDelayCap, tc.steps, tc.delay, tc.cap)
		}
		if tc.warnContains != "" {
			found := false
			for _, w := range warns {
				found = found || strings.Contains(w.Msg, tc.warnContains)
			}
			if !found {
				t.Errorf("%q: no warning containing %q in %v", tc.lines, tc.warnContains, warns)
			}
		}
	}
}

func TestSystemdStability(t *testing.T) {
	for _, tc := range []struct {
		lines        string
		sec          time.Duration // -1: not set
		max          int
		warnContains string
	}{
		{lines: "Restart=always", sec: -1, max: -1},
		{lines: "StabilitySec=1min 30s\nRestartMaxConsecutive=2", sec: 90 * time.Second, max: 2},
		{lines: "StabilitySec=500ms", sec: 500 * time.Millisecond, max: -1},
		{lines: "StabilitySec=0\nRestartMaxConsecutive=0", sec: 0, max: 0},
		{lines: "StabilitySec=infinity\nRestartMaxConsecutive=infinity", sec: 1<<62 - 1, max: -1},
		// Empty: the default again.
		{lines: "StabilitySec=5\nStabilitySec=\nRestartMaxConsecutive=3\nRestartMaxConsecutive=", sec: -1, max: -1},
		// One that is not valid leaves the one before.
		{lines: "StabilitySec=5\nStabilitySec=soon", sec: 5 * time.Second, max: -1, warnContains: "StabilitySec=soon is no time span"},
		{lines: "RestartMaxConsecutive=3\nRestartMaxConsecutive=-1", sec: -1, max: 3, warnContains: "RestartMaxConsecutive=-1 is no number"},
		{lines: "Type=oneshot\nStabilitySec=5", sec: -1, max: -1, warnContains: "no effect on Type=oneshot"},
		{lines: "Type=oneshot\nRestartMaxConsecutive=5", sec: -1, max: -1, warnContains: "RestartMaxConsecutive= not carried"},
	} {
		_, warns, desc := lcConvert(t, tc.lines)
		sec := time.Duration(-1)
		if desc.Stability != nil {
			sec = *desc.Stability
		}
		if sec != tc.sec || desc.RestartMaxConsecutive != tc.max {
			t.Errorf("%q: stability %v, max %d; want %v, %d", tc.lines, sec, desc.RestartMaxConsecutive, tc.sec, tc.max)
		}
		found := false
		for _, w := range warns {
			found = found || strings.Contains(w.Msg, "Stability") || strings.Contains(w.Msg, "MaxConsecutive")
			if tc.warnContains != "" && strings.Contains(w.Msg, tc.warnContains) {
				tc.warnContains = ""
			}
		}
		if tc.warnContains != "" || (found && !strings.Contains(tc.lines, "=soon") && !strings.Contains(tc.lines, "=-1") && !strings.Contains(tc.lines, "oneshot")) {
			t.Errorf("%q: warnings %v, missing %q", tc.lines, warns, tc.warnContains)
		}
	}
}

func TestSystemdOneshotRestart(t *testing.T) {
	for _, order := range []string{"Type=oneshot\nRestart=on-failure", "Restart=on-failure\nType=oneshot"} {
		_, warns, desc := lcConvert(t, order)
		if desc.AutoRestart != service.RestartNever || !lcWarned(warns, "WARN", "not carried") {
			t.Errorf("%q: restart %v, warnings %v", order, desc.AutoRestart, warns)
		}
	}
	for _, v := range []string{"always", "on-success"} {
		p := writeUnit(t, t.TempDir(), "o.service", "[Service]\nType=oneshot\nExecStart=/bin/true\nRestart="+v+"\n")
		if _, _, err := ConvertSystemdUnit(p); err == nil || !strings.Contains(err.Error(), "not allowed for Type=oneshot") {
			t.Errorf("Restart=%s on a oneshot: err %v, want refused", v, err)
		}
	}
}

// Several ExecStartPre= lines run in turn from one pre-start-command, as
// systemd runs them: each must succeed unless "-", a failure stops the
// rest, and a lone $VAR that is empty is no argument.
func TestSystemdExecStartPreFolded(t *testing.T) {
	run := func(t *testing.T, lines string) (string, error, []SystemdWarning) {
		t.Helper()
		f := filepath.Join(t.TempDir(), "out")
		_, warns, desc := lcConvert(t, strings.ReplaceAll(lines, "OUT", f))
		if len(desc.PreStartCommand) == 0 {
			t.Fatalf("no pre-start-command: %v", warns)
		}
		err := exec.Command(desc.PreStartCommand[0], desc.PreStartCommand[1:]...).Run()
		b, _ := os.ReadFile(f)
		return string(b), err, warns
	}
	out, err, warns := run(t, "ExecStartPre=/bin/sh -c 'echo a >> OUT'\nExecStartPre=-/bin/false\nExecStartPre=/bin/sh -c 'echo b >> OUT'")
	if out != "a\nb\n" || err != nil || !lcWarned(warns, "NOTE", "3 ExecStartPre= lines run in turn") {
		t.Errorf("folded: out %q err %v warns %v", out, err, warns)
	}
	out, err, _ = run(t, "ExecStartPre=/bin/sh -c 'echo a >> OUT'\nExecStartPre=/bin/false\nExecStartPre=/bin/sh -c 'echo b >> OUT'")
	if out != "a\n" || err == nil {
		t.Errorf("a failing step: out %q err %v, want the rest skipped and a failure", out, err)
	}
	out, _, _ = run(t, "ExecStartPre=/bin/true\nExecStartPre=/bin/sh -c 'echo $$# > OUT' sh $SLINIT_TEST_UNSET_VAR")
	if strings.TrimSpace(out) != "0" {
		t.Errorf("an empty lone $VAR became %s argument(s), want 0", strings.TrimSpace(out))
	}
	_, warns, _ = lcConvert(t, "ExecStartPre=/bin/a\nExecStartPre=+/bin/b")
	if !lcWarned(warns, "WARN", "with and without") {
		t.Errorf("mixed +: %v", warns)
	}
}

// Several ExecStop= lines run in turn from one stop-command, as systemd
// runs them: a failure stops the rest unless the line has "-". slinit
// kept the last only. A kill of $MAINPID stays the term-signal, which
// slinit sends after the stop-command.
func TestSystemdExecStopFolded(t *testing.T) {
	run := func(t *testing.T, lines string) (string, error, []SystemdWarning, *ServiceDescription) {
		t.Helper()
		f := filepath.Join(t.TempDir(), "out")
		_, warns, desc := lcConvert(t, strings.ReplaceAll(lines, "OUT", f))
		if len(desc.StopCommand) == 0 {
			t.Fatalf("no stop-command: %v", warns)
		}
		err := exec.Command(desc.StopCommand[0], desc.StopCommand[1:]...).Run()
		b, _ := os.ReadFile(f)
		return string(b), err, warns, desc
	}
	out, err, warns, _ := run(t, "ExecStop=/bin/sh -c 'echo a >> OUT'\nExecStop=-/bin/false\nExecStop=/bin/sh -c 'echo b >> OUT'")
	if out != "a\nb\n" || err != nil || !lcWarned(warns, "NOTE", "3 ExecStop= lines run in turn") {
		t.Errorf("folded: out %q err %v warns %v", out, err, warns)
	}
	if lcWarned(warns, "WARN", "multiple ExecStop") {
		t.Errorf("still warned that lines were dropped: %v", warns)
	}
	// systemd gives each line TimeoutStopSec=; slinit one stop-timeout
	// for the whole fold.
	if !lcWarned(warns, "NOTE", "one stop-timeout") {
		t.Errorf("no note that one stop-timeout covers the fold: %v", warns)
	}
	out, err, _, _ = run(t, "ExecStop=/bin/sh -c 'echo a >> OUT'\nExecStop=/bin/false\nExecStop=/bin/sh -c 'echo b >> OUT'")
	if out != "a\n" || err == nil {
		t.Errorf("a failing step: out %q err %v, want the rest skipped and a failure", out, err)
	}
	// An empty ExecStop= resets the list.
	out, _, _, _ = run(t, "ExecStop=/bin/sh -c 'echo a >> OUT'\nExecStop=\nExecStop=/bin/sh -c 'echo b >> OUT'")
	if out != "b\n" {
		t.Errorf("after a reset: out %q, want only the line after it", out)
	}
	// The kill of $MAINPID is still the term-signal; the rest is the
	// stop-command, not folded with it.
	_, warns, desc := lcConvert(t, "ExecStop=/bin/a\nExecStop=/bin/kill -s INT $MAINPID")
	if strings.Join(desc.StopCommand, " ") != "/bin/a" || desc.TermSignal != syscall.SIGINT {
		t.Errorf("command and kill: stop-command %q term-signal %v (%v)", desc.StopCommand, desc.TermSignal, warns)
	}
	if lcWarned(warns, "NOTE", "after the stop-command") {
		t.Errorf("a kill after every command keeps systemd's order, and was noted: %v", warns)
	}
	// In the middle: systemd sends it before /bin/b, slinit after.
	_, warns, desc = lcConvert(t, "ExecStop=/bin/a\nExecStop=/bin/kill -s INT $MAINPID\nExecStop=/bin/b")
	if desc.TermSignal != syscall.SIGINT || !lcWarned(warns, "NOTE", "comes before ExecStop=/bin/b", "after the stop-command") {
		t.Errorf("kill in the middle: term-signal %v, warns %v", desc.TermSignal, warns)
	}
	// systemd sends it before the lines after it; slinit after them all.
	_, warns, desc = lcConvert(t, "ExecStop=/bin/kill -s INT $MAINPID\nExecStop=/bin/a")
	if strings.Join(desc.StopCommand, " ") != "/bin/a" || !lcWarned(warns, "NOTE", "after the stop-command") {
		t.Errorf("kill first: stop-command %q, warns %v", desc.StopCommand, warns)
	}
	// A fold refused keeps the last line, as a single stop-command
	// always has.
	_, warns, desc = lcConvert(t, "ExecStop=/bin/a\nExecStop=+/bin/b")
	if !lcWarned(warns, "WARN", "with and without", "keeping the last") || strings.Join(desc.StopCommand, " ") != "/bin/b" ||
		!desc.Privileged.Stop {
		t.Errorf("mixed +: stop-command %q priv %v, warns %v", desc.StopCommand, desc.Privileged.Stop, warns)
	}
	_, warns, desc = lcConvert(t, "ExecStop=/bin/a $PPID\nExecStop=/bin/b")
	if !lcWarned(warns, "WARN", "keeping the last") || strings.Join(desc.StopCommand, " ") != "/bin/b" {
		t.Errorf("a shell variable: stop-command %q, warns %v", desc.StopCommand, warns)
	}
}

// A oneshot's ExecStart= lines run in turn; a long-running service
// keeps the last, with a warning, whatever the order of Type=.
func TestSystemdOneshotExecStartsFolded(t *testing.T) {
	p := writeUnit(t, t.TempDir(), "o.service", "[Service]\nExecStart=/bin/a\nExecStart=-/bin/b\nType=oneshot\n")
	desc, err := SystemdUnitToServiceDescription(p, "o")
	if err != nil {
		t.Fatal(err)
	}
	if want := "/bin/sh|-c|set -f; '/bin/a' && { '/bin/b' || :; }"; strings.Join(desc.Command, "|") != want {
		t.Errorf("oneshot command %q, want %q", desc.Command, want)
	}
	_, warns, desc2 := lcConvert(t, "ExecStart=/bin/second")
	if strings.Join(desc2.Command, " ") != "/bin/second" || !lcWarned(warns, "WARN", "multiple ExecStart") {
		t.Errorf("simple: %q %v", desc2.Command, warns)
	}
}

// An Exec line's variables are expanded from the service's environment
// when it runs, with systemd's rules: a lone $VAR split into words (none
// when empty), ${VAR} one argument, $$ a literal $.
func TestSystemdExecVarsAtRunTime(t *testing.T) {
	_, warns, desc := lcConvert(t, `ExecStart=/bin/sh -c 'printf "[%%s]" "$@" > "$0"' $OUT $OPTS ${ONE} lit$$x "q\"b"`)
	argv := desc.Command
	if len(argv) != 3 || argv[0] != "/bin/sh" || !strings.HasPrefix(argv[2], "set -f; exec ") {
		t.Fatalf("command %q", argv)
	}
	if !lcWarned(warns, "NOTE", "expanded from the service's environment") {
		t.Errorf("no note: %v", warns)
	}
	run := func(env ...string) string {
		out := filepath.Join(t.TempDir(), "out")
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Env = append([]string{"OUT=" + out}, env...)
		if err := cmd.Run(); err != nil {
			t.Fatalf("run: %v", err)
		}
		b, _ := os.ReadFile(out)
		return string(b)
	}
	if got := run("OPTS=-a -b", "ONE=x y"); got != `[-a][-b][x y][lit$x][q"b]` {
		t.Errorf("got %s", got)
	}
	if got := run("ONE="); got != `[][lit$x][q"b]` {
		t.Errorf("unset OPTS, empty ONE: got %s", got)
	}
}

// An ExecReload= using $MAINPID other than as kill's target becomes a
// reload-command that expands it when it runs (slinit sets it there).
func TestSystemdExecReloadMainPIDAtRunTime(t *testing.T) {
	_, warns, desc := lcConvert(t, "ExecReload=/usr/bin/ctl reload --pid $MAINPID")
	got := runtimeArgv(t, desc.ReloadCommand, "MAINPID=4242")
	if strings.Join(got, " ") != "/usr/bin/ctl reload --pid 4242" {
		t.Errorf("reload-command runs as %q (%v)", got, warns)
	}
}

// NoNewPrivileges= and StandardInput=tty both set options members: one
// options line holds both, since options = replaces.
func TestSystemdOptionsMembersTogether(t *testing.T) {
	_, _, desc := lcConvert(t, "NoNewPrivileges=yes\nStandardInput=tty\nTTYPath=/dev/tty2")
	if !desc.Flags.UnmaskIntr || !desc.NoNewPrivs {
		t.Errorf("unmask-intr %v, no-new-privs %v", desc.Flags.UnmaskIntr, desc.NoNewPrivs)
	}
}

// What the run-time path does not do: glob a value (systemd never
// does), read a variable the shell sets itself, or lose an "@" argv[0].
func TestSystemdExecRunTimeLimits(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "afile"), nil, 0o644)
	_, _, desc := lcConvert(t, `ExecStart=/bin/sh -c 'printf "[%%s]" "$@" > "$0"' $OUT $OPTS`)
	out := filepath.Join(dir, "out")
	cmd := exec.Command(desc.Command[0], desc.Command[1:]...)
	cmd.Dir = dir
	cmd.Env = []string{"OUT=" + out, "OPTS=*"}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(out); string(b) != "[*]" {
		t.Errorf("OPTS=* became %s: globbed", b)
	}
	_, warns, desc := lcConvert(t, "ExecStart=/usr/bin/x $PPID")
	if strings.HasPrefix(strings.Join(desc.Command, " "), "/bin/sh") || !lcWarned(warns, "WARN", "$PPID") {
		t.Errorf("$PPID went the run-time way: %q %v", desc.Command, warns)
	}
	_, _, desc = lcConvert(t, "ExecStart=@/usr/bin/x myname $OPTS")
	if desc.Argv0 != "myname" || desc.Command[0] != "/usr/bin/x" {
		t.Errorf("@ argv[0] lost: argv0 %q command %q", desc.Argv0, desc.Command)
	}
}

// PrivateDevices= with RootDirectory= loads: the private /dev is
// dropped with a warning, where the pair used to make a file the loader
// refuses.
func TestSystemdPrivateDevicesWithRootDirectory(t *testing.T) {
	_, warns, desc := lcConvert(t, "RootDirectory=/srv/jail\nPrivateDevices=yes")
	if desc.PrivateDevices || desc.Chroot != "/srv/jail" || !lcWarned(warns, "WARN", "PrivateDevices= with RootDirectory") {
		t.Errorf("private-devices %v chroot %q warns %v", desc.PrivateDevices, desc.Chroot, warns)
	}
	// The capability half stays: no mknod, no raw I/O in the jail.
	got := strings.ToLower(desc.CapabilityBoundingSet)
	if got == "" || strings.Contains(got, "cap_mknod") || strings.Contains(got, "cap_sys_rawio") || !strings.Contains(got, "cap_net_admin") {
		t.Errorf("bounding set %q", got)
	}
}

// Folded hooks: a line with "@" is folded with the rest, losing only
// its name; one naming a shell-set variable keeps the first line with
// a warning saying so, not a fold reading the shell's own value.
func TestSystemdFoldArgv0AndShellVars(t *testing.T) {
	_, warns, desc := lcConvert(t, "ExecStart=/bin/x\nExecStartPre=/bin/a\nExecStartPre=/bin/b\nExecStartPre=@/bin/c cname")
	got := strings.Join(desc.PreStartCommand, "|")
	if !strings.Contains(got, "'/bin/a' && '/bin/b' && '/bin/c'") || !lcWarned(warns, "WARN", "not the name") {
		t.Errorf("fold with @: %q %v", got, warns)
	}
	_, warns, desc = lcConvert(t, "ExecStart=/bin/x\nExecStartPre=/bin/a $PWD\nExecStartPre=/bin/b")
	if strings.Join(desc.PreStartCommand, "|") == "" || strings.HasPrefix(desc.PreStartCommand[0], "/bin/sh") ||
		!lcWarned(warns, "WARN", "shell sets itself") {
		t.Errorf("fold with $PWD: %q %v", desc.PreStartCommand, warns)
	}
}

// ExecStart=- on a long-running process: no end of it is a failure.
func TestSystemdExecStartIgnoreFailureProcess(t *testing.T) {
	_, warns, desc := lcConvert(t, "ExecStart=\nExecStart=-/sbin/agetty tty1\nRestart=on-failure")
	if !lcWarned(warns, "NOTE", "failure-conditions = none") || desc.FailureConditions.Primary != service.FailNever {
		t.Errorf("failure-conditions %+v warns %v", desc.FailureConditions, warns)
	}
}

// KillMode=process is carried whole on a process service (since 4.15.0
// kill-mode = process signals the main process alone); on another type
// slinit does not act on kill-mode, and says so, wherever Type= is.
func TestSystemdKillModeNotes(t *testing.T) {
	_, warns, _ := lcConvert(t, "KillMode=process")
	if lcWarned(warns, "NOTE", "KillMode=") {
		t.Errorf("a note for KillMode=process on a process service: %v", warns)
	}
	sdOrders(t, "KillMode=mixed", "Type=oneshot", func(t *testing.T, r sdOrderResult) {
		sdWant(t, r, "kill-mode", "mixed")
		sdWarn(t, r, "NOTE", "KillMode=mixed", "type = process only", "scripted")
	})
	_, warns, _ = lcConvert(t, "KillMode=none")
	if !lcWarned(warns, "NOTE", "KillMode=none", "final-kill-signal") {
		t.Errorf("KillMode=none lost its note: %v", warns)
	}
}

// An empty RestartForceExitStatus= resets the list, signals included.
func TestSystemdForcedSignalReset(t *testing.T) {
	_, warns, desc := lcConvert(t, "Restart=on-watchdog\nRestartForceExitStatus=SIGABRT\nRestartForceExitStatus=")
	if len(desc.RestartForceExitSignals) != 0 || lcWarned(warns, "WARN", "RestartForceExitStatus") {
		t.Errorf("signals %v after the reset, warnings %v", desc.RestartForceExitSignals, warns)
	}
}

// restart does not cover a failed start, and a unit whose start can fail
// after the exec is told so, in either order of the lines.
func TestLifecycleStartRetryNote(t *testing.T) {
	const part = "does not try again a start"
	for _, typ := range []string{"notify", "notify-reload", "forking", "exec", "dbus", "simple", "idle", "oneshot", ""} {
		for _, restart := range []string{"always", "on-failure", "on-abnormal", "on-abort", "on-success", "on-watchdog", "no", ""} {
			lines := []string{}
			if typ != "" {
				lines = append(lines, "Type="+typ)
			}
			if typ == "dbus" {
				lines = append(lines, "BusName=org.example.Lc")
			}
			if restart != "" {
				lines = append(lines, "Restart="+restart)
			}
			if typ == "oneshot" && (restart == "always" || restart == "on-success") {
				continue // refused
			}
			want := slices.Contains([]string{"notify", "notify-reload", "forking", "exec", "dbus"}, typ) &&
				slices.Contains([]string{"always", "on-failure", "on-abnormal", "on-abort"}, restart)
			_, warns, _ := lcConvert(t, strings.Join(lines, "\n"))
			if got := lcWarned(warns, "NOTE", part); got != want {
				t.Errorf("Type=%s Restart=%s: noted %v, want %v (%v)", typ, restart, got, want, warns)
			}
			if lcWarned(warns, "WARN", part) {
				t.Errorf("Type=%s Restart=%s: a warning, want a note", typ, restart)
			}
			// What systemd does is said as the unit's other note about
			// on-abnormal and on-abort says it: no retry after an exit code.
			does := map[string]string{"on-abnormal": "; systemd does after an unclean signal or a timeout",
				"on-abort": "; systemd does after an unclean signal"}[restart]
			if does == "" {
				does = "; systemd applies Restart= to it too"
			}
			if want && !slices.ContainsFunc(warns, func(w SystemdWarning) bool {
				return strings.Contains(w.Msg, part) && strings.HasSuffix(w.Msg, does) &&
					strings.Contains(w.Msg, "but for want of processes, memory or file descriptors")
			}) {
				t.Errorf("Type=%s Restart=%s: want a note with the exception for a shortage that ends %q: %v", typ, restart, does, warns)
			}
			slices.Reverse(lines)
			if _, warns, _ = lcConvert(t, strings.Join(lines, "\n")); lcWarned(warns, "NOTE", part) != want {
				t.Errorf("Type=%s Restart=%s, lines reversed: noted %v, want %v", typ, restart, !want, want)
			}
		}
	}
	// A BusName= alone makes the type dbus.
	if _, warns, _ := lcConvert(t, "BusName=org.example.Lc\nRestart=always"); !lcWarned(warns, "NOTE", part) {
		t.Errorf("no Type=, with a BusName=: %v", warns)
	}
}
