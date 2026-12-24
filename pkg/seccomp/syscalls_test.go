package seccomp

import (
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"testing"
)

// testTargets is every architecture with a syscall table.
var testTargets = []target{
	{"x86-64", syscallsX86_64[:], absentX86_64[:]},
	{"arm64", syscallsARM64[:], absentARM64[:]},
	{"riscv64", syscallsRISCV64[:], absentRISCV64[:]},
}

// eachArch runs f once per architecture with a table, compiling for it as
// if slinit ran there.
func eachArch(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	defer func(old target) { native = old }(native)
	for _, tg := range testTargets {
		native = tg
		t.Run(tg.arch, f)
	}
}

// onArch compiles for arch until the test ends.
func onArch(t *testing.T, arch string) {
	t.Helper()
	i := slices.IndexFunc(testTargets, func(tg target) bool { return tg.arch == arch })
	if i < 0 {
		t.Fatalf("no table for %s", arch)
	}
	old := native
	t.Cleanup(func() { native = old })
	native = testTargets[i]
}

// The lookups are binary searches, so an unsorted table would lose names;
// a name in both lists, or a number held twice, is a wrong table.
func TestSyscallTablesAreSound(t *testing.T) {
	names := map[string]bool{}
	for _, tg := range testTargets {
		for _, c := range tg.calls {
			names[c.name] = true
		}
	}
	eachArch(t, func(t *testing.T) {
		byNr := map[int]string{}
		for _, c := range native.calls {
			if nr, ok := SyscallNumber(c.name); !ok || nr != c.nr {
				t.Errorf("SyscallNumber(%q) = %d, %v; the table says %d", c.name, nr, ok, c.nr)
			}
			if syscallAbsent(c.name) {
				t.Errorf("%s is in the table and listed as absent", c.name)
			}
			if other, dup := byNr[c.nr]; dup {
				t.Errorf("%s and %s are both %d", other, c.name, c.nr)
			}
			byNr[c.nr] = c.name
		}
		for n := range names {
			if !KnownSyscall(n) {
				t.Errorf("%s exists on another architecture but is unknown here", n)
			}
		}
		for _, n := range []string{"", "no_such_syscall", "arch_specific_syscall", "~open", "@default"} {
			if KnownSyscall(n) {
				t.Errorf("%q is taken for a syscall", n)
			}
		}
	})
}

// Numbers whose change would be a kernel ABI break, from the kernel's
// arch/x86/entry/syscalls/syscall_64.tbl, scripts/syscall.tbl and
// arch/riscv/include/uapi/asm/unistd.h; -1 is a call the architecture
// does not have.
func TestSyscallNumbersByArch(t *testing.T) {
	want := map[string][3]int{ // x86-64, arm64, riscv64
		"openat":             {257, 56, 56},
		"open":               {2, -1, -1},
		"fork":               {57, -1, -1},
		"chmod":              {90, -1, -1},
		"poll":               {7, -1, -1},
		"_sysctl":            {156, -1, -1},
		"renameat":           {264, 38, -1},
		"renameat2":          {316, 276, 276},
		"newfstatat":         {262, 79, 79},
		"mmap":               {9, 222, 222},
		"clone":              {56, 220, 220},
		"socket":             {41, 198, 198},
		"execve":             {59, 221, 221},
		"personality":        {135, 92, 92},
		"kexec_file_load":    {320, 294, 294},
		"clone3":             {435, 435, 435},
		"file_getattr":       {468, 468, 468}, // @file-system; x/sys lacked these two
		"file_setattr":       {469, 469, 469},
		"riscv_hwprobe":      {-1, -1, 258},
		"riscv_flush_icache": {-1, -1, 259},
	}
	for i, tg := range testTargets {
		onArch(t, tg.arch)
		for name, nrs := range want {
			nr, ok := SyscallNumber(name)
			if !ok {
				nr = -1
			}
			if nr != nrs[i] {
				t.Errorf("%s: %s = %d, want %d", tg.arch, name, nr, nrs[i])
			}
			if !ok && !syscallAbsent(name) {
				t.Errorf("%s: %s is unknown rather than absent", tg.arch, name)
			}
		}
	}
}

// The running architecture must get its own table: another's would filter
// the wrong calls.
func TestNativeTarget(t *testing.T) {
	want := map[string]string{"amd64": "x86-64", "arm64": "arm64", "riscv64": "riscv64"}[runtime.GOARCH]
	if want == "" {
		t.Skip("no table for " + runtime.GOARCH)
	}
	i := slices.IndexFunc(testTargets, func(tg target) bool { return tg.arch == want })
	if native.arch != want || !slices.Equal(native.calls, testTargets[i].calls) || !slices.Equal(native.absent, testTargets[i].absent) {
		t.Errorf("GOARCH %s compiles for %s, or with another architecture's table", runtime.GOARCH, native.arch)
	}
	if archNumber(native.arch) == 0 {
		t.Errorf("no AUDIT_ARCH_ value for %s", native.arch)
	}
}

// file_getattr and file_setattr (468, 469) are in systemd's @file-system,
// but golang.org/x/sys did not name them, so the generator cut them from
// every group: ~@file-system let both through.
func TestFileSystemGroupDeniesFileAttr(t *testing.T) {
	eachArch(t, func(t *testing.T) {
		f, err := Build([]string{"~@file-system"}, ModeAllow, nil, ActionKill, nil)
		if err != nil {
			t.Fatal(err)
		}
		for name, nr := range map[string]int{"file_getattr": 468, "file_setattr": 469} {
			if !slices.Contains(f.SortedSyscallNumbers(), nr) {
				t.Errorf("~@file-system does not deny %s (%d)", name, nr)
			}
		}
	})
}

// Every number in the tables must be the kernel's: x86-64's own header on
// an x86-64 host, and asm-generic/unistd.h, which arm64 and riscv64 number
// their calls by, on any.
func TestSyscallNumbersMatchKernelHeader(t *testing.T) {
	plain := regexp.MustCompile(`(?m)^#define __NR(3264)?_([a-z0-9_]+) (\d+)$`)
	alias := regexp.MustCompile(`(?m)^#define __NR_([a-z0-9_]+) __NR3264_([a-z0-9_]+)$`)
	eachArch(t, func(t *testing.T) {
		file := "/usr/include/asm-generic/unistd.h"
		if native.arch == "x86-64" {
			file = "/usr/include/asm/unistd_64.h"
			if runtime.GOARCH != "amd64" {
				t.Skip("the header is another architecture's")
			}
		}
		hdr, err := os.ReadFile(file)
		if err != nil {
			t.Skip("no kernel header to compare with")
		}
		nrs, wide := map[string]int{}, map[string]int{}
		for _, m := range plain.FindAllSubmatch(hdr, -1) {
			n, _ := strconv.Atoi(string(m[3]))
			if len(m[1]) > 0 {
				wide[string(m[2])] = n
			} else {
				nrs[string(m[2])] = n
			}
		}
		for _, m := range alias.FindAllSubmatch(hdr, -1) {
			nrs[string(m[1])] = wide[string(m[2])]
		}
		compared := 0
		for name, want := range nrs {
			if got, ok := SyscallNumber(name); ok {
				compared++
				if got != want {
					t.Errorf("%s = %d in the table, %d in the kernel header", name, got, want)
				}
			}
		}
		if compared < 280 {
			t.Errorf("only %d numbers compared with %s", compared, file)
		}
	})
}
