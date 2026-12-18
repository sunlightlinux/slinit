package service

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// The values from systemd's src/fundamental/confidential-virt.h, written
// out rather than taken from the code under test, so a wrong constant
// there fails here.
const (
	sdCpuidFeatureHypervisr = 1 << 31
	sdCpuidHighestExtended  = 0x80000000
	sdCpuidAMDEncryptedMem  = 0x8000001f
	sdCpuidIntelTDX         = 0x21
	sdCpuidHyperVVendor     = 0x40000000
	sdCpuidHyperVFeatures   = 0x40000003
	sdCpuidHyperVIsolation  = 0x4000000c
	sdHyperVCPUManagement   = 1 << 12
	sdHyperVIsolationSNP    = 2
	sdHyperVIsolationTDX    = 3
	sdHyperVIsolation       = 1 << 22
	sdEaxSEV                = 1 << 1
	sdMsrAMD64SEV           = 0xc0010131
	sdMsrSEVSNP             = 1 << 2
	sdMsrSEVES              = 1 << 1
	sdMsrSEV                = 1 << 0
)

// fakeCPU answers CPUID leaves from a table; a leaf it lacks answers as
// a real CPU answers an unsupported one: with the highest basic leaf's
// data (here, zeros).
type fakeCPU map[uint32][4]uint32

func (f fakeCPU) cpuid(eax, ecx uint32) (a, b, c, d uint32) {
	if ecx != 0 {
		// Every leaf the detection reads is subleaf 0, as systemd's.
		return 0, 0, 0, 0
	}
	r := f[eax]
	return r[0], r[1], r[2], r[3]
}

func regs(s string) (uint32, uint32, uint32) {
	b := []byte(s)
	return binary.LittleEndian.Uint32(b[0:]), binary.LittleEndian.Uint32(b[4:]), binary.LittleEndian.Uint32(b[8:])
}

// vendor is leaf 0 for "GenuineIntel"/"AuthenticAMD": EBX, EDX, ECX.
func vendor(s string) [4]uint32 {
	b, d, c := regs(s)
	return [4]uint32{0x21, b, c, d}
}

func hypervisorBit() [4]uint32 { return [4]uint32{0, 0, sdCpuidFeatureHypervisr, 0} }

func hyperV(iso uint32, feat uint32) fakeCPU {
	b, c, d := regs("Microsoft Hv")
	return fakeCPU{
		sdCpuidHyperVVendor:    {0x4000000c, b, c, d},
		sdCpuidHyperVFeatures:  {0, feat, 0, 0},
		sdCpuidHyperVIsolation: {0, iso, 0, 0},
	}
}

func merge(ms ...fakeCPU) fakeCPU {
	out := fakeCPU{}
	for _, m := range ms {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func TestDetectCVM(t *testing.T) {
	amd := fakeCPU{0: vendor("AuthenticAMD"), 1: hypervisorBit(), sdCpuidHighestExtended: {sdCpuidAMDEncryptedMem, 0, 0, 0}}
	intel := fakeCPU{0: vendor("GenuineIntel"), 1: hypervisorBit()}
	// The string runs EBX, EDX, ECX: the first four bytes in EBX, the
	// second in EDX, the last in ECX.
	tdx1, tdx2, tdx3 := regs("IntelTDX    ")
	noMSR := func(uint32) (uint64, error) { return 0, errors.New("no msr module") }
	msrVal := func(v uint64) func(uint32) (uint64, error) {
		return func(i uint32) (uint64, error) {
			if i != sdMsrAMD64SEV {
				t.Errorf("read MSR %#x", i)
			}
			return v, nil
		}
	}
	cases := []struct {
		name string
		cpu  fakeCPU
		msr  func(uint32) (uint64, error)
		want string
	}{
		{"bare metal AMD with SEV", merge(amd, fakeCPU{1: {}, sdCpuidAMDEncryptedMem: {sdEaxSEV, 0, 0, 0}}), msrVal(sdMsrSEVSNP | sdMsrSEVES | sdMsrSEV), "none"},
		{"AMD guest without SEV", amd, noMSR, "none"},
		{"AMD guest, no 0x8000001f leaf", merge(amd, fakeCPU{sdCpuidHighestExtended: {0x8000001e, 0, 0, 0}, sdCpuidAMDEncryptedMem: {sdEaxSEV, 0, 0, 0}}), msrVal(sdMsrSEV), "none"},
		{"SEV", merge(amd, fakeCPU{sdCpuidAMDEncryptedMem: {sdEaxSEV, 0, 0, 0}}), msrVal(sdMsrSEV), "sev"},
		{"SEV-ES", merge(amd, fakeCPU{sdCpuidAMDEncryptedMem: {sdEaxSEV, 0, 0, 0}}), msrVal(sdMsrSEVES | sdMsrSEV), "sev-es"},
		{"SEV-SNP", merge(amd, fakeCPU{sdCpuidAMDEncryptedMem: {sdEaxSEV, 0, 0, 0}}), msrVal(sdMsrSEVSNP | sdMsrSEVES | sdMsrSEV), "sev-snp"},
		{"SEV advertised, MSR unreadable: sev, never none", merge(amd, fakeCPU{sdCpuidAMDEncryptedMem: {sdEaxSEV, 0, 0, 0}}), noMSR, "sev"},
		{"SEV advertised, MSR says none", merge(amd, fakeCPU{sdCpuidAMDEncryptedMem: {sdEaxSEV, 0, 0, 0}}), msrVal(0), "none"},
		{"Azure SEV-SNP via Hyper-V", merge(amd, hyperV(sdHyperVIsolationSNP, sdHyperVIsolation)), noMSR, "sev-snp"},
		{"Hyper-V isolation of the other type", merge(amd, hyperV(sdHyperVIsolationTDX, sdHyperVIsolation)), noMSR, "none"},
		{"Hyper-V root partition", merge(amd, hyperV(sdHyperVIsolationSNP, sdHyperVIsolation|sdHyperVCPUManagement)), noMSR, "none"},
		{"Hyper-V not isolated", merge(amd, hyperV(sdHyperVIsolationSNP, 0)), noMSR, "none"},
		{"TDX", merge(intel, fakeCPU{sdCpuidIntelTDX: {0, tdx1, tdx3, tdx2}}), noMSR, "tdx"},
		{"TDX signature in the wrong register order", merge(intel, fakeCPU{sdCpuidIntelTDX: {0, tdx1, tdx2, tdx3}}), noMSR, "none"},
		{"Intel guest", intel, noMSR, "none"},
		{"Azure TDX via Hyper-V", merge(intel, hyperV(sdHyperVIsolationTDX, sdHyperVIsolation)), noMSR, "tdx"},
		{"other vendor", fakeCPU{0: vendor("HygonGenuine"), 1: hypervisorBit()}, noMSR, "none"},
	}
	for _, c := range cases {
		got := detectCVM(cvmProbe{arch: "amd64", cpuid: c.cpu.cpuid, msr: c.msr, sevStatus: noSysfs})
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// 386: systemd's detection is x86-64 only.
	sev := merge(amd, fakeCPU{sdCpuidAMDEncryptedMem: {sdEaxSEV, 0, 0, 0}})
	if got := detectCVM(cvmProbe{arch: "386", cpuid: sev.cpuid, msr: noMSR, sevStatus: noSysfs}); got != "none" {
		t.Errorf("386: %q", got)
	}
}

func noSysfs() (uint64, error) { return 0, os.ErrNotExist }

// The kernel's sev_status file answers before the register, which needs
// root and the msr module; a file that makes no sense does not.
func TestDetectCVMSEVStatusFile(t *testing.T) {
	cpu := fakeCPU{0: vendor("AuthenticAMD"), 1: hypervisorBit(),
		sdCpuidHighestExtended: {sdCpuidAMDEncryptedMem, 0, 0, 0}, sdCpuidAMDEncryptedMem: {sdEaxSEV, 0, 0, 0}}
	path := filepath.Join(t.TempDir(), "sev_status")
	for _, c := range []struct {
		file string
		msr  uint64
		want string
	}{
		{"7\n", 0, "sev-snp"},
		{"0x3\n", 0, "sev-es"},
		{"11\n", 0, "sev"}, // hex: 0x11, not eleven (0b1011, SEV-ES)
		{"0\n", sdMsrSEV, "none"},
		{"", sdMsrSEVES | sdMsrSEV, "sev-es"},
		{"what\n", sdMsrSEV, "sev"},
	} {
		if err := os.WriteFile(path, []byte(c.file), 0o644); err != nil {
			t.Fatal(err)
		}
		got := detectCVM(cvmProbe{arch: "amd64", cpuid: cpu.cpuid,
			msr:       func(uint32) (uint64, error) { return c.msr, nil },
			sevStatus: func() (uint64, error) { return readSEVStatus(path) }})
		if got != c.want {
			t.Errorf("sev_status %q, register %#x: %q, want %q", c.file, c.msr, got, c.want)
		}
	}
}

func TestDetectCVMFirmwareFiles(t *testing.T) {
	files := map[string]string{}
	p := cvmProbe{
		exists: func(path string) bool { _, ok := files[path]; return ok },
		firstByte: func(path string) (byte, bool) {
			v, ok := files[path]
			if !ok || v == "" {
				return 0, false
			}
			return v[0], true
		},
	}
	p.arch = "s390x"
	if got := detectCVM(p); got != "none" {
		t.Errorf("s390x without the file: %q", got)
	}
	files["/sys/firmware/uv/prot_virt_guest"] = "0\n"
	if got := detectCVM(p); got != "none" {
		t.Errorf("s390x prot_virt_guest=0: %q", got)
	}
	files["/sys/firmware/uv/prot_virt_guest"] = "1\n"
	if got := detectCVM(p); got != "protvirt" {
		t.Errorf("s390x prot_virt_guest=1: %q", got)
	}
	p.arch = "arm64"
	if got := detectCVM(p); got != "none" {
		t.Errorf("arm64 without CCA: %q", got)
	}
	files["/sys/devices/platform/arm-cca-dev"] = ""
	if got := detectCVM(p); got != "cca" {
		t.Errorf("arm64 arm-cca-dev: %q", got)
	}
	p.arch = "riscv64"
	if got := detectCVM(p); got != "none" {
		t.Errorf("riscv64: %q", got)
	}
}

func TestConfidentialVirtualizationIDs(t *testing.T) {
	ids := ConfidentialVirtualizationIDs()
	want := []string{"none", "sev", "sev-es", "sev-snp", "tdx", "protvirt", "cca"}
	if len(ids) != len(want) {
		t.Fatalf("%v", ids)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("%v, want %v", ids, want)
		}
	}
	ids[0] = "changed"
	if ConfidentialVirtualizationIDs()[0] != "none" {
		t.Error("the list is shared with callers")
	}
}
