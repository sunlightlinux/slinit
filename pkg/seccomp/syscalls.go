package seccomp

import (
	"runtime"
	"sort"
)

// sysent is one syscall of a table: its name (lowercase, as systemd,
// strace and the man pages spell it) and its number.
type sysent struct {
	name string
	nr   int
}

// target is the architecture a filter is compiled for. calls is its
// syscall table; absent names the syscalls that another architecture's
// table has and this one's has not. Both are generated, sorted by name, by
// tools/seccompgroups (zsyscalls.go).
type target struct {
	arch   string // canonical name (ResolveArch)
	calls  []sysent
	absent []string
}

// native is the architecture this binary runs on. A variable only so that
// the tests can compile, and run in their BPF interpreter, the filters of
// an architecture they do not run on; nothing else sets it.
var native = nativeTarget()

// nativeTarget picks the tables for the running architecture. GOARCH is a
// constant, so the linker drops the others. An architecture without a
// table knows no syscall and none to be absent: the parser refuses every
// name and the filter compilers every rule, so the runner fails the start
// rather than run a service without the protection it asked for.
func nativeTarget() target {
	switch runtime.GOARCH {
	case "amd64":
		return target{"x86-64", syscallsX86_64[:], absentX86_64[:]}
	case "arm64":
		return target{"arm64", syscallsARM64[:], absentARM64[:]}
	case "riscv64":
		return target{"riscv64", syscallsRISCV64[:], absentRISCV64[:]}
	case "386":
		return target{arch: "x86"}
	default:
		return target{arch: runtime.GOARCH}
	}
}

// SyscallNumber returns the native syscall number for name. The bool is
// false when the architecture has no such syscall, or no table.
func SyscallNumber(name string) (int, bool) {
	i := sort.Search(len(native.calls), func(i int) bool { return native.calls[i].name >= name })
	if i < len(native.calls) && native.calls[i].name == name {
		return native.calls[i].nr, true
	}
	return 0, false
}

// syscallAbsent reports a syscall that exists on another architecture
// slinit has a table for but not on this one (open and fork on arm64). It
// cannot be called here, so an allow-list, a deny-list and a filter rule
// may name it and need nothing done for it, as under systemd: one service
// description then works on all of them.
func syscallAbsent(name string) bool {
	i := sort.SearchStrings(native.absent, name)
	return i < len(native.absent) && native.absent[i] == name
}

// KnownSyscall reports whether a filter may name the syscall: the native
// architecture has it, or it is known to be absent there. Any other name
// is a mistake, or a call too new for the table, and must be refused: a
// deny-list would let it through.
func KnownSyscall(name string) bool {
	_, ok := SyscallNumber(name)
	return ok || syscallAbsent(name)
}
