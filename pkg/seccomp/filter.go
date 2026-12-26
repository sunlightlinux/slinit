package seccomp

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Mode controls how the syscall list is interpreted.
type Mode uint8

const (
	// ModeAllow: listed syscalls are ALLOWed, everything else takes the
	// default action (KILL_PROCESS unless errno is set). systemd's
	// default for SystemCallFilter=.
	ModeAllow Mode = iota

	// ModeDeny: listed syscalls take the default action, everything
	// else is ALLOWed. Matches systemd's SystemCallFilter=~ form.
	ModeDeny
)

// Action is the seccomp action to take when a syscall matches the
// "non-allowed" side of the filter (the default action). Allowed
// syscalls always return SECCOMP_RET_ALLOW.
type Action uint32

const (
	// ActionKill returns SECCOMP_RET_KILL_PROCESS — the standard
	// default.  Linux >= 4.14 supports SECCOMP_RET_KILL_PROCESS; on
	// older kernels SECCOMP_RET_KILL_THREAD has the same effect for
	// single-threaded children before exec.
	ActionKill Action = 0x80000000

	// ActionAllow returns SECCOMP_RET_ALLOW (only used internally for
	// the per-syscall ALLOW branch — not a valid default).
	ActionAllow Action = 0x7fff0000

	// actionErrnoBase is the SECCOMP_RET_ERRNO action; the low 16 bits
	// hold the errno value.
	actionErrnoBase Action = 0x00050000

	// ActionLog returns SECCOMP_RET_LOG; the call still executes but
	// is logged via the audit subsystem. Used as a non-blocking
	// inspection default.
	ActionLog Action = 0x7ffc0000

	// ActionTrap returns SECCOMP_RET_TRAP — the kernel raises SIGSYS
	// on the calling task. Useful for debugging filters.
	ActionTrap Action = 0x00030000
)

// ErrnoAction returns SECCOMP_RET_ERRNO with errno e: the call fails with
// e and the process carries on. This is what systemd's Restrict*/Protect*
// filters answer, so a program that probes for a feature and copes
// without it keeps running.
func ErrnoAction(e unix.Errno) Action {
	return actionErrnoBase | Action(uint32(e)&0xffff)
}

// ParseAction interprets a user-facing string ("kill" | "log" | errno
// name | numeric errno) into an Action value. Empty string returns
// ActionKill (the default).
func ParseAction(s string) (Action, error) {
	s = strings.TrimSpace(s)
	switch strings.ToLower(s) {
	case "", "kill", "kill-process", "kill_process":
		return ActionKill, nil
	case "log":
		return ActionLog, nil
	case "trap":
		return ActionTrap, nil
	}
	// Allow common errno names and numeric forms. The kernel masks the
	// errno to the low 16 bits; we refuse > 4095 to keep typos visible.
	if n, ok := errnoByName(s); ok {
		return actionErrnoBase | Action(n&0xffff), nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 || n > 4095 {
		return 0, fmt.Errorf("unknown action %q (expected kill|log|trap|errno-name|errno-number)", s)
	}
	return actionErrnoBase | Action(n&0xffff), nil
}

// errnoByName maps an errno name to its value. Every name the kernel
// defines is accepted, as systemd's SystemCallErrorNumber= accepts them
// all; a unit asking for EAFNOSUPPORT must not fail to load here.
func errnoByName(s string) (int, bool) {
	name := strings.ToUpper(strings.TrimSpace(s))
	if name == "" { // what ErrnoName says of a number that has no name
		return 0, false
	}
	// Names that share a number with another: ErrnoName returns only one
	// of each pair.
	switch name {
	case "EWOULDBLOCK":
		return int(unix.EAGAIN), true
	case "EDEADLOCK":
		return int(unix.EDEADLK), true
	case "EOPNOTSUPP", "ENOTSUP":
		return int(unix.EOPNOTSUPP), true
	}
	for e := 1; e < 4096; e++ {
		if unix.ErrnoName(unix.Errno(e)) == name {
			return e, true
		}
	}
	return 0, false
}

// Filter is a fully-resolved seccomp specification ready to compile to
// BPF and install. All group expansion and validation has already
// happened — every Syscalls entry is a syscall of this arch, or one known
// to be absent from it, which gets no branch in the program.
type Filter struct {
	Mode          Mode
	Syscalls      []string
	Archs         []string // canonical arch names; empty means "current arch only"
	DefaultAction Action   // action for the non-allowed side
	LogSyscalls   []string // syscalls logged with SECCOMP_RET_LOG by CompileLog's filter (orthogonal to Mode)

	// Refusals are the syscalls refused with an action of their own
	// (uname:EPERM) instead of DefaultAction. In ModeDeny they are in
	// Syscalls too; in ModeAllow they are not, so Syscalls stays the
	// list of what is allowed.
	Refusals map[string]Action
}

// SplitItemAction splits a filter item written NAME:ACTION, the action
// being an errno name, a number from 0 to 4095, or kill, as systemd's
// SystemCallFilter= has it. has is false for a plain NAME. An errno of 0
// makes the call do nothing and look like it succeeded.
func SplitItemAction(item string) (name string, act Action, has bool, err error) {
	name, word, has := strings.Cut(item, ":")
	if !has {
		return item, 0, false, nil
	}
	if word == "kill" {
		return name, ActionKill, true, nil
	}
	if n, ok := errnoByName(word); ok {
		return name, ErrnoAction(unix.Errno(n)), true, nil
	}
	n, err := strconv.ParseUint(word, 10, 16)
	if err != nil || n > 4095 {
		return "", 0, true, fmt.Errorf("seccomp: %q: want NAME:kill, NAME:ERRNO or NAME:0..4095", item)
	}
	return name, ErrnoAction(unix.Errno(n)), true, nil
}

// Build converts a user-facing spec into a validated Filter. items is
// the post-parse list of syscall names and @group tokens, optionally
// prefixed with `~` to switch into deny mode. Unknown syscall names
// fail with a descriptive error.
//
// Recognised item forms:
//   - "name"      — syscall name
//   - "@group"    — predefined group (see groups.go)
//   - "name:ERRNO", "@group:ERRNO", ":kill" — refused with that action
//     instead of def, in an allow-list too, which it takes the call out
//     of; of several items naming one syscall the last counts
//   - "~..."      — only legal as the very first item; flips Mode
//   - "" or " "   — silently skipped (config helpers may emit them)
//
// The expansion is deterministic and order-preserving; the BPF builder
// later sorts and dedupes so wire-format diffs stay stable.
func Build(items []string, mode Mode, archs []string, def Action, logList []string) (*Filter, error) {
	seen := make(map[string]struct{})
	var out []string
	type item struct {
		name string
		act  Action
		has  bool
	}
	var own []item // every item, for the ones with an action of their own
	refusals := false
	for i, it := range items {
		it = strings.TrimSpace(it)
		if it == "" {
			continue
		}
		if strings.HasPrefix(it, "~") {
			if i != 0 {
				return nil, fmt.Errorf("seccomp: ~ prefix only allowed on first item, got %q at position %d", it, i)
			}
			mode = ModeDeny
			it = strings.TrimPrefix(it, "~")
			if it == "" {
				continue
			}
		}
		name, act, has, err := SplitItemAction(it)
		if err != nil {
			return nil, err
		}
		own = append(own, item{name, act, has})
		refusals = refusals || has
		if err := appendItem(name, seen, &out); err != nil {
			return nil, err
		}
	}
	// An allowlist always admits @default — execve, exit, the time and
	// sleep calls — as systemd's does (load-fragment.c adds it with the
	// first allowlist entry). Without it a filter installed before the
	// service's execve killed the service at that execve: a list such as
	// "@network-io @file-system" started and died with SIGSYS at once.
	if mode == ModeAllow && len(out) > 0 {
		if err := appendItem("@default", seen, &out); err != nil {
			return nil, err
		}
	}
	var refused map[string]Action
	if refusals {
		refused = map[string]Action{}
		for _, o := range own {
			names := []string{o.name}
			if strings.HasPrefix(o.name, "@") {
				names = syscallGroups[o.name]
			}
			for _, n := range names {
				if o.has {
					refused[n] = o.act
				} else {
					delete(refused, n)
				}
			}
		}
		if mode == ModeAllow {
			out = slices.DeleteFunc(out, func(n string) bool { _, no := refused[n]; return no })
		}
	}
	for _, it := range logList {
		// LogSyscalls are validated the same way but stored separately
		// so the compiler can emit a distinct ret-log branch for them.
		if it == "" {
			continue
		}
		if !KnownSyscall(it) {
			if expansion, gOK := syscallGroups[it]; gOK {
				_ = expansion // expand below
			} else {
				return nil, fmt.Errorf("seccomp: log entry %q is not a known syscall or group", it)
			}
		}
	}
	// Normalise the LogSyscalls list separately: groups expand, names
	// stay. They compile to a filter of their own (CompileLog), so a
	// logged syscall is still allowed or refused by the main filter.
	logOut, err := expandList(logList)
	if err != nil {
		return nil, fmt.Errorf("seccomp: log list: %w", err)
	}

	canonArchs := make([]string, 0, len(archs))
	for _, a := range archs {
		canon, err := ResolveArch(a)
		if err != nil {
			return nil, err
		}
		if archNumber(canon) == 0 {
			return nil, fmt.Errorf("seccomp: arch %q has no AUDIT_ARCH_* constant on this build", canon)
		}
		canonArchs = append(canonArchs, canon)
	}

	return &Filter{
		Mode:          mode,
		Syscalls:      out,
		Archs:         canonArchs,
		DefaultAction: def,
		LogSyscalls:   logOut,
		Refusals:      refused,
	}, nil
}

func appendItem(it string, seen map[string]struct{}, out *[]string) error {
	if strings.HasPrefix(it, "@") {
		expansion, ok := syscallGroups[it]
		if !ok {
			return fmt.Errorf("seccomp: unknown group %q", it)
		}
		for _, name := range expansion {
			if _, dup := seen[name]; dup {
				continue
			}
			seen[name] = struct{}{}
			*out = append(*out, name)
		}
		return nil
	}
	if !KnownSyscall(it) {
		return fmt.Errorf("seccomp: unknown syscall %q", it)
	}
	if _, dup := seen[it]; dup {
		return nil
	}
	seen[it] = struct{}{}
	*out = append(*out, it)
	return nil
}

// expandList expands @group tokens but otherwise treats entries as raw
// syscall names; unknown items fail.
func expandList(items []string) ([]string, error) {
	seen := make(map[string]struct{})
	var out []string
	for _, it := range items {
		it = strings.TrimSpace(it)
		if it == "" {
			continue
		}
		if strings.HasPrefix(it, "@") {
			expansion, ok := syscallGroups[it]
			if !ok {
				return nil, fmt.Errorf("unknown group %q", it)
			}
			for _, name := range expansion {
				if _, dup := seen[name]; dup {
					continue
				}
				seen[name] = struct{}{}
				out = append(out, name)
			}
			continue
		}
		if !KnownSyscall(it) {
			return nil, fmt.Errorf("unknown syscall %q", it)
		}
		if _, dup := seen[it]; dup {
			continue
		}
		seen[it] = struct{}{}
		out = append(out, it)
	}
	return out, nil
}

// SortedSyscallNumbers returns the syscall numbers from f.Syscalls in
// ascending order with duplicates removed. Sorted output keeps the
// generated BPF deterministic across runs, which matters for testing
// and audit trails.
func (f *Filter) SortedSyscallNumbers() []int {
	seen := make(map[int]struct{}, len(f.Syscalls))
	var out []int
	for _, name := range f.Syscalls {
		n, ok := SyscallNumber(name)
		if !ok {
			continue
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

type refusal struct {
	nr  int
	act Action
}

// sortedRefusals returns f.Refusals by syscall number, without the calls
// this arch lacks.
func (f *Filter) sortedRefusals() []refusal {
	var out []refusal
	for name, act := range f.Refusals {
		if n, ok := SyscallNumber(name); ok {
			out = append(out, refusal{n, act})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].nr < out[j].nr })
	return out
}

// SortedLogNumbers returns log-only syscall numbers in ascending order.
func (f *Filter) SortedLogNumbers() []int {
	seen := make(map[int]struct{}, len(f.LogSyscalls))
	var out []int
	for _, name := range f.LogSyscalls {
		n, ok := SyscallNumber(name)
		if !ok {
			continue
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}
