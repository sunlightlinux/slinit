package main

import (
	"fmt"

	"github.com/sunlightlinux/slinit/pkg/seccomp"
	"golang.org/x/sys/unix"
)

// seccompSpec captures the seccomp flags parsed by main(). Empty Filter
// and empty LogFilter together mean "no seccomp" — compileSeccomp
// returns none in that case so the runner does not touch
// PR_SET_NO_NEW_PRIVS or the seccomp syscall unnecessarily.
type seccompSpec struct {
	filter    []string
	archs     []string
	errorAct  string
	logFilter []string
}

func (s seccompSpec) active() bool {
	return len(s.filter) > 0 || len(s.logFilter) > 0 ||
		s.errorAct != "" || len(s.archs) > 0
}

// The filters go in with PR_SET_NO_NEW_PRIVS set (required for a non-root
// install). The install must happen after every other privileged operation the
// runner does (mount setup, mempolicy, mlockall) because PR_SET_NO_NEW_PRIVS
// suppresses setuid effects on any subsequent execve. The AppArmor
// onexec transition still works because the kernel applies the profile
// to the *exec call*, not the prctl that preceded it.
//
// compileSeccomp builds those programs, in install order; none without a
// filter.
func compileSeccomp(s seccompSpec) ([][]unix.SockFilter, error) {
	if !s.active() {
		return nil, nil
	}
	defAction, err := seccomp.ParseAction(s.errorAct)
	if err != nil {
		return nil, fmt.Errorf("seccomp action: %w", err)
	}
	filter, err := seccomp.Build(s.filter, seccomp.ModeAllow, s.archs, defAction, s.logFilter)
	if err != nil {
		return nil, fmt.Errorf("seccomp build: %w", err)
	}
	prog, err := seccomp.Compile(filter)
	if err != nil {
		return nil, fmt.Errorf("seccomp compile: %w", err)
	}
	// system-call-log is a filter of its own, as under systemd, so the
	// kernel's most-restrictive rule keeps a logged call refused when
	// the main filter refuses it. It goes in first: the main filter may
	// refuse seccomp(2) itself.
	if len(filter.LogSyscalls) > 0 {
		logProg, err := seccomp.CompileLog(filter)
		if err != nil {
			return nil, fmt.Errorf("seccomp log compile: %w", err)
		}
		return [][]unix.SockFilter{logProg, prog}, nil
	}
	return [][]unix.SockFilter{prog}, nil
}

// installSeccomp installs what compileSeccomp built. A service with late
// limits has it done by lateExec instead.
func installSeccomp(progs [][]unix.SockFilter) error {
	if len(progs) == 0 {
		return nil
	}
	if err := seccomp.EnsureNoNewPrivs(); err != nil {
		return fmt.Errorf("seccomp prerequisite: %w", err)
	}
	for _, p := range progs {
		if err := seccomp.Install(p); err != nil {
			return fmt.Errorf("seccomp install: %w", err)
		}
	}
	return nil
}
