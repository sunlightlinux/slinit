//go:build linux

package seccomp

import (
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

// The filters of every architecture with a table, compiled for it and run
// in the BPF interpreter: the numbers, the audit architecture and the
// calls an architecture lacks differ, and only one of the three can be
// tried on the kernel of the machine the tests run on.

// The flag bits the suid rules look at come from the build's own x/sys;
// O_DIRECTORY, inside O_TMPFILE, differs between arm64 and the others.
// Both lines compile only where the two bits are the ones tested here.
const (
	_ = uint(oCreatOrTmpfile - 0x400040)
	_ = uint(0x400040 - oCreatOrTmpfile)
)

// foreignABI is a 32-bit ABI the kernel of an architecture also takes
// calls through, by AUDIT_ARCH_ value.
var foreignABI = map[string]uint32{
	"x86-64":  unix.AUDIT_ARCH_I386,
	"arm64":   unix.AUDIT_ARCH_ARM,
	"riscv64": unix.AUDIT_ARCH_RISCV32,
}

func TestAuditArch(t *testing.T) {
	for arch, want := range map[string]uint32{
		"x86-64": unix.AUDIT_ARCH_X86_64, "arm64": unix.AUDIT_ARCH_AARCH64, "riscv64": unix.AUDIT_ARCH_RISCV64,
		"x86": unix.AUDIT_ARCH_I386, "arm": unix.AUDIT_ARCH_ARM,
	} {
		if got := archNumber(arch); got != want {
			t.Errorf("%s: %#x, want %#x", arch, got, want)
		}
	}
	if auditArchRISCV32 != unix.AUDIT_ARCH_RISCV32 {
		t.Errorf("riscv32: %#x, want %#x", auditArchRISCV32, unix.AUDIT_ARCH_RISCV32)
	}
	eachArch(t, func(t *testing.T) {
		if got, err := ResolveArch("native"); err != nil || got != native.arch {
			t.Errorf(`ResolveArch("native") = %q, %v`, got, err)
		}
	})
}

// mustCompile returns the program build makes.
func mustCompile(t *testing.T) func(prog []unix.SockFilter, err error) []unix.SockFilter {
	return func(prog []unix.SockFilter, err error) []unix.SockFilter {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		assertValidBPF(t, native.arch, prog)
		return prog
	}
}

func compileList(t *testing.T, items []string, archs []string, def Action) []unix.SockFilter {
	t.Helper()
	f, err := Build(items, ModeAllow, archs, def, nil)
	if err != nil {
		t.Fatal(err)
	}
	return mustCompile(t)(Compile(f))
}

// Every group, as an allow-list and as a deny-list, compiles everywhere
// and answers for each syscall of the architecture as the list says.
func TestGroupsByArch(t *testing.T) {
	eachArch(t, func(t *testing.T) {
		def, _ := ExpandGroup("@default")
		for group, members := range syscallGroups {
			allow := compileList(t, []string{group}, nil, eperm)
			deny := compileList(t, []string{"~" + group}, nil, eperm)
			for _, c := range native.calls {
				in := slices.Contains(members, c.name)
				want := eperm
				if in || slices.Contains(def, c.name) {
					want = ActionAllow
				}
				if got := runBPF(t, allow, c.nr); got != want {
					t.Errorf("%s: %s answers %#x, want %#x", group, c.name, got, want)
				}
				want = ActionAllow
				if in {
					want = eperm
				}
				if got := runBPF(t, deny, c.nr); got != want {
					t.Errorf("~%s: %s answers %#x, want %#x", group, c.name, got, want)
				}
			}
		}
	})
}

// systemd's @default holds the two riscv calls, made by the dynamic loader
// and by libc: without them no riscv64 program starts under an allow-list.
func TestDefaultHasRISCVCalls(t *testing.T) {
	onArch(t, "riscv64")
	prog := compileList(t, []string{"read"}, nil, 0)
	for _, nr := range []int{258, 259} {
		if got := runBPF(t, prog, nr); got != ActionAllow {
			t.Errorf("call %d is refused (%#x)", nr, got)
		}
	}
	if got := runBPF(t, prog, 244); got != ErrnoAction(unix.ENOSYS) {
		t.Errorf("244, no syscall, answers %#x", got)
	}
}

// A call another architecture has may be named on any; it changes nothing
// for the others. One that none has is refused.
func TestAbsentCallsInLists(t *testing.T) {
	for _, arch := range []string{"arm64", "riscv64"} {
		onArch(t, arch)
		allow := compileList(t, []string{"open", "stat", "openat"}, nil, eperm)
		deny := compileList(t, []string{"~fork", "poll", "unlinkat"}, nil, eperm)
		for _, c := range native.calls {
			wantAllow, wantDeny := eperm, ActionAllow
			if d, _ := ExpandGroup("@default"); c.name == "openat" || slices.Contains(d, c.name) {
				wantAllow = ActionAllow
			}
			if c.name == "unlinkat" {
				wantDeny = eperm
			}
			if got := runBPF(t, allow, c.nr); got != wantAllow {
				t.Errorf("%s allow-list: %s answers %#x, want %#x", arch, c.name, got, wantAllow)
			}
			if got := runBPF(t, deny, c.nr); got != wantDeny {
				t.Errorf("%s deny-list: %s answers %#x, want %#x", arch, c.name, got, wantDeny)
			}
		}
		if f, err := Build(nil, ModeAllow, nil, 0, []string{"open", "openat"}); err != nil {
			t.Errorf("%s: open in the log list: %v", arch, err)
		} else if prog := mustCompile(t)(CompileLog(f)); runBPF(t, prog, 56) != ActionLog || runBPF(t, prog, 57) != ActionAllow {
			t.Errorf("%s: the log list does not log openat alone", arch)
		}
	}
	eachArch(t, func(t *testing.T) {
		for _, l := range [][]string{{"opne"}, {"~opne"}, {"read", "opne"}} {
			if _, err := Build(l, ModeAllow, nil, 0, nil); err == nil {
				t.Errorf("%q is accepted", l)
			}
		}
		if _, err := Build(nil, ModeAllow, nil, 0, []string{"opne"}); err == nil {
			t.Error("a misspelt name is accepted in the log list")
		}
	})
}

// A list that names only calls this architecture lacks is still a list: a
// call through a listed 32-bit ABI, which has them, stays refused, and an
// allow-list does not turn into "allow everything".
func TestListOfAbsentCallsOnly(t *testing.T) {
	onArch(t, "arm64")
	deny := compileList(t, []string{"~open"}, []string{"native", "arm"}, eperm)
	if got := runBPFArch(t, deny, auditArchARM, 5 /* open */); got != eperm {
		t.Errorf("~open: 32-bit open answers %#x, want EPERM", got)
	}
	if got := runBPF(t, deny, nrOf(t, "openat")); got != ActionAllow {
		t.Errorf("~open: openat answers %#x, want allow", got)
	}
	prog := mustCompile(t)(Compile(&Filter{Mode: ModeAllow, Syscalls: []string{"open"}, DefaultAction: eperm}))
	if got := runBPF(t, prog, nrOf(t, "openat")); got != eperm {
		t.Errorf("an allow-list of open alone answers %#x to openat, want EPERM", got)
	}
}

// Without a syscall table nothing may be compiled away: every name is
// refused and every filter fails.
func TestNoTableFailsClosed(t *testing.T) {
	defer func(old target) { native = old }(native)
	native = target{arch: "s390x"}
	if _, err := Build([]string{"~open"}, ModeAllow, nil, 0, nil); err == nil {
		t.Error("a syscall name is accepted without a table")
	}
	if f, err := Build([]string{"~@mount"}, ModeAllow, nil, 0, nil); err == nil {
		if _, err := Compile(f); err == nil {
			t.Error("a group compiles without a table")
		}
	}
	for name, build := range restrictFilters {
		if _, err := build(); err == nil {
			t.Errorf("%s compiles without a table", name)
		}
	}
}

var restrictFilters = map[string]func() ([]unix.SockFilter, error){
	"realtime":         CompileRestrictRealtime,
	"personality":      func() ([]unix.SockFilter, error) { return CompileLockPersonality(0) },
	"namespaces":       func() ([]unix.SockFilter, error) { return CompileRestrictNamespaces(0) },
	"namespaces-user":  func() ([]unix.SockFilter, error) { return CompileRestrictNamespaces(unix.CLONE_NEWUSER) },
	"suidsgid":         CompileRestrictSUIDSGID,
	"file-systems":     CompileRestrictFileSystems,
	"address-families": func() ([]unix.SockFilter, error) { return CompileRestrictAddressFamilies([]int{unix.AF_UNIX}) },
}

// restrictCases are calls and the answers they get on each architecture
// that has them. A call listed as absent there must have no number.
var restrictCases = []struct {
	filter string
	call   string
	args   []uint64
	want   Action
}{
	{"realtime", "sched_setscheduler", []uint64{0, unix.SCHED_FIFO}, errEPERM},
	{"realtime", "sched_setscheduler", []uint64{0, unix.SCHED_RR | 0x40000000}, errEPERM},
	{"realtime", "sched_setscheduler", []uint64{0, 1<<32 | unix.SCHED_FIFO}, errEPERM},
	{"realtime", "sched_setscheduler", []uint64{0, unix.SCHED_BATCH}, ActionAllow},
	{"realtime", "sched_setattr", nil, errEPERM},
	{"personality", "personality", []uint64{0x0008}, errEPERM},
	{"personality", "personality", []uint64{0xffffffff}, ActionAllow},
	{"personality", "personality", []uint64{0}, ActionAllow},
	{"namespaces", "clone3", nil, errENOSYS},
	{"namespaces", "setns", []uint64{3, unix.CLONE_NEWNET}, errEPERM},
	{"namespaces", "unshare", []uint64{unix.CLONE_NEWUSER}, errEPERM},
	{"namespaces", "unshare", []uint64{unix.CLONE_FILES}, ActionAllow},
	{"namespaces", "unshare", []uint64{0x00100000}, errEPERM},
	// clone(flags, stack, parent_tid, ...): the flags come first with
	// CONFIG_CLONE_BACKWARDS (arm64, riscv64) and without (x86-64), which
	// only swaps the last two arguments.
	{"namespaces", "clone", []uint64{unix.CLONE_NEWUSER | 17, 0, 0, 0, 0}, errEPERM},
	{"namespaces", "clone", []uint64{unix.CLONE_VM | unix.CLONE_THREAD, unix.CLONE_NEWUSER, 0, unix.CLONE_NEWUSER, unix.CLONE_NEWUSER}, ActionAllow},
	{"namespaces", "open_tree", []uint64{0, 0, 1}, errEPERM},
	{"namespaces", "open_tree", []uint64{0, 0, 0}, ActionAllow},
	{"namespaces", "fsmount", nil, errEPERM},
	{"namespaces-user", "clone", []uint64{unix.CLONE_NEWUSER}, ActionAllow},
	{"namespaces-user", "clone", []uint64{unix.CLONE_NEWNET}, errEPERM},
	{"namespaces-user", "setns", []uint64{3, 0}, errEPERM},
	{"namespaces-user", "setns", []uint64{3, unix.CLONE_NEWUSER}, ActionAllow},
	{"suidsgid", "chmod", []uint64{0, 0o4755}, errEPERM},
	{"suidsgid", "fchmod", []uint64{3, 0o2755}, errEPERM},
	{"suidsgid", "fchmod", []uint64{3, 0o1755}, ActionAllow},
	{"suidsgid", "fchmodat", []uint64{0, 0, 0o4755}, errEPERM},
	{"suidsgid", "fchmodat2", []uint64{0, 0, 0o2755, 0}, errEPERM},
	{"suidsgid", "mkdir", []uint64{0, 0o2755}, errEPERM},
	{"suidsgid", "mkdirat", []uint64{0, 0, 0o2755}, errEPERM},
	{"suidsgid", "mknod", []uint64{0, 0o104755}, errEPERM},
	{"suidsgid", "mknodat", []uint64{0, 0, 0o104755}, errEPERM},
	{"suidsgid", "creat", []uint64{0, 0o4755}, errEPERM},
	{"suidsgid", "open", []uint64{0, unix.O_CREAT, 0o4755}, errEPERM},
	{"suidsgid", "openat", []uint64{0, 0, unix.O_CREAT, 0o4755}, errEPERM},
	{"suidsgid", "openat", []uint64{0, 0, 0x400000, 0o4755}, errEPERM}, // __O_TMPFILE
	{"suidsgid", "openat", []uint64{0, 0, 0, 0o4755}, ActionAllow},
	{"suidsgid", "openat", []uint64{0, 0, unix.O_CREAT, 0o755}, ActionAllow},
	// O_DIRECTORY and O_NOFOLLOW of arm64: no file is made.
	{"suidsgid", "openat", []uint64{0, 0, 0x4000 | 0x8000, 0o4755}, ActionAllow},
	{"suidsgid", "openat2", nil, errENOSYS},
	{"file-systems", "mount", nil, errEPERM},
	{"file-systems", "umount2", nil, errEPERM},
	{"file-systems", "move_mount", nil, errEPERM},
	{"file-systems", "pivot_root", nil, errEPERM},
	{"address-families", "socket", []uint64{unix.AF_UNIX}, ActionAllow},
	{"address-families", "socket", []uint64{unix.AF_INET}, errEAFNOSUPPORT},
	{"address-families", "socket", []uint64{1<<32 | unix.AF_INET}, errEAFNOSUPPORT},
	{"address-families", "socketpair", []uint64{unix.AF_INET}, ActionAllow},
}

func TestRestrictFiltersByArch(t *testing.T) {
	absent := []string{"chmod", "mkdir", "mknod", "creat", "open"}
	eachArch(t, func(t *testing.T) {
		progs := map[string][]unix.SockFilter{}
		for name, build := range restrictFilters {
			progs[name] = mustCompile(t)(build())
		}
		for _, c := range restrictCases {
			if native.arch != "x86-64" && slices.Contains(absent, c.call) {
				if !syscallAbsent(c.call) {
					t.Errorf("%s is not absent", c.call)
				}
				continue
			}
			if got := runBPF(t, progs[c.filter], nrOf(t, c.call), c.args...); got != c.want {
				t.Errorf("%s: %s(%#x) answers %#x, want %#x", c.filter, c.call, c.args, got, c.want)
			}
		}
	})
}

// A call through the 32-bit ABI of a 64-bit kernel, whose numbers mean
// other calls, must not reach the native branches, and neither may one
// that claims another 64-bit architecture.
func TestCompatABIIsRefused(t *testing.T) {
	eachArch(t, func(t *testing.T) {
		progs := map[string][]unix.SockFilter{
			"deny-list":  compileList(t, []string{"~@mount"}, nil, eperm),
			"allow-list": compileList(t, []string{"@known"}, nil, eperm),
			"arch only":  compileList(t, nil, []string{"native"}, 0),
		}
		for name, build := range restrictFilters {
			progs[name] = mustCompile(t)(build())
		}
		foreign := []uint32{foreignABI[native.arch], native32BE(native.arch)}
		for _, tg := range testTargets {
			if tg.arch != native.arch {
				foreign = append(foreign, archNumber(tg.arch))
			}
		}
		for name, prog := range progs {
			for _, arch := range foreign {
				for nr := uint32(0); nr < 480; nr++ {
					if got := runBPFArch(t, prog, arch, nr); got != ActionKill {
						t.Fatalf("%s: call %d through ABI %#x answers %#x, want a kill", name, nr, arch, got)
					}
				}
			}
		}
	})
}

// native32BE is the audit value of arch without its little-endian bit.
func native32BE(arch string) uint32 { return archNumber(arch) &^ 0x40000000 }

// The x32 test belongs to x86-64: elsewhere such a number is no call at
// all, and a deny-list lets it through to the kernel's ENOSYS.
func TestX32CheckIsX86Only(t *testing.T) {
	eachArch(t, func(t *testing.T) {
		want := ActionAllow
		if native.arch == "x86-64" {
			want = ActionKill
		}
		if got := runBPF(t, compileList(t, []string{"~@mount"}, nil, eperm), x32SyscallBit|1); got != want {
			t.Errorf("answers %#x, want %#x", got, want)
		}
	})
}

// memory-deny-write-execute refuses shmat(SHM_EXEC) through the native ABI
// and, on arm64 and riscv64, through the 32-bit one, and limits nothing
// else.
func TestDenyExecutableShmCompat(t *testing.T) {
	eachArch(t, func(t *testing.T) {
		prog := CompileDenyExecutableShm()
		assertValidBPF(t, "shm", prog)
		type key struct{ arch, nr uint32 }
		refused := map[key]bool{{archNumber(native.arch), uint32(nrOf(t, "shmat"))}: true}
		switch native.arch {
		case "arm64":
			refused[key{unix.AUDIT_ARCH_ARM, 305}] = true
		case "riscv64":
			refused[key{unix.AUDIT_ARCH_RISCV32, 196}] = true
		}
		for _, arch := range []uint32{archNumber(native.arch), foreignABI[native.arch], 0x80000016} {
			for nr := uint32(0); nr < 480; nr++ {
				want := ActionAllow
				if refused[key{arch, nr}] {
					want = eperm
				}
				if got := runBPFArch(t, prog, arch, nr, 1, 0, 0o100000); got != want {
					t.Errorf("ABI %#x call %d with SHM_EXEC answers %#x, want %#x", arch, nr, got, want)
				}
				if got := runBPFArch(t, prog, arch, nr, 1, 0, 0o10000); got != ActionAllow {
					t.Errorf("ABI %#x call %d with SHM_RDONLY answers %#x, want allow", arch, nr, got)
				}
			}
		}
	})
}

// An io_uring operation is refused through the calls the architecture has:
// openat through openat on arm64, which has no open.
func TestIOUringOpsDeniedByArch(t *testing.T) {
	op, ok := IOUringOpNumber("openat")
	if !ok {
		t.Fatal("no openat operation")
	}
	eachArch(t, func(t *testing.T) {
		for list, want := range map[string]bool{"~openat": true, "~@file-system": true, "~@swap": false, "@file-system": false, "@network-io": true} {
			f, err := Build([]string{list}, ModeAllow, nil, eperm, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := IOUringOpsDeniedBy(f)[op]; got != want {
				t.Errorf("%s: openat operation refused: %v, want %v", list, got, want)
			}
		}
	})
}
