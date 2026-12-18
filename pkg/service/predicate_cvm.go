package service

import (
	"encoding/binary"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// Confidential virtualization, systemd's detect_confidential_virtualization
// (src/basic/confidential-virt.c): behind systemd-detect-virt --cvm and
// ConditionSecurity=cvm. A wrong "none" is the dangerous answer: a guest
// that is confidential and thinks it is not would trust what the
// hypervisor hands it. So where the CPU says SEV but SEV_STATUS
// cannot be read, the answer is "sev", as systemd's.

// cvmIDs are systemd's confidential_virtualization_table, in its order.
var cvmIDs = []string{"none", "sev", "sev-es", "sev-snp", "tdx", "protvirt", "cca"}

// ConfidentialVirtualizationIDs lists them, "none" first, as
// systemd-detect-virt --list-cvm prints them.
func ConfidentialVirtualizationIDs() []string { return append([]string(nil), cvmIDs...) }

// cvmProbe is what the detection reads; tests replace every part.
type cvmProbe struct {
	arch string
	// cpuid is the instruction (nil where there is none).
	cpuid func(eax, ecx uint32) (a, b, c, d uint32)
	// msr reads a model-specific register of CPU 0.
	msr func(index uint32) (uint64, error)
	// sevStatus reads the same SEV_STATUS from sysfs.
	sevStatus func() (uint64, error)
	// exists and firstByte read the firmware's files (s390x, arm64).
	exists    func(path string) bool
	firstByte func(path string) (byte, bool)
}

var (
	cvmOnce   sync.Once
	cvmResult string
)

// DetectConfidentialVirtualization is the id of the confidential
// virtualization the system runs in, or "none". It is cached: the
// answer cannot change while the system runs.
func DetectConfidentialVirtualization() string {
	cvmOnce.Do(func() { cvmResult = detectCVM(hostCVMProbe()) })
	return cvmResult
}

func hostCVMProbe() cvmProbe {
	return cvmProbe{
		arch:  runtime.GOARCH,
		cpuid: cvmCPUID,
		msr:   readMSR,
		sevStatus: func() (uint64, error) {
			return readSEVStatus(hostPath("/sys/devices/system/cpu/sev/sev_status"))
		},
		exists: hostExists,
		firstByte: func(p string) (byte, bool) {
			b, err := os.ReadFile(hostPath(p))
			if err != nil || len(b) == 0 {
				return 0, false
			}
			return b[0], true
		},
	}
}

// readMSR is systemd's msr(): an 8-byte pread of /dev/cpu/0/msr at the
// register's index (root, and the msr module loaded).
func readMSR(index uint32) (uint64, error) {
	f, err := os.Open("/dev/cpu/0/msr")
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var b [8]byte
	if _, err := f.ReadAt(b[:], int64(index)); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(b[:]), nil
}

// readSEVStatus reads the kernel's sev_status file, a number in hex.
func readSEVStatus(path string) (uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(string(b)), "0x"), 16, 64)
}

const (
	cpuidProcessorInfo    = 0x1
	cpuidHighestExtended  = 0x80000000
	cpuidAMDEncryptedMem  = 0x8000001f
	cpuidIntelTDX         = 0x21
	cpuidHyperVVendor     = 0x40000000
	cpuidHyperVFeatures   = 0x40000003
	cpuidHyperVIsolation  = 0x4000000c
	cpuidHyperVMin        = 0x40000005
	cpuidHyperVMax        = 0x4000ffff
	cpuidFeatureHypervisr = 1 << 31
	hyperVCPUManagement   = 1 << 12 // root partition
	hyperVIsolation       = 1 << 22 // confidential VM partition
	hyperVIsolationMask   = 0xf
	hyperVIsolationSNP    = 2
	hyperVIsolationTDX    = 3
	eaxSEV                = 1 << 1
	msrAMD64SEV           = 0xc0010131
	msrSEV                = 1 << 0
	msrSEVES              = 1 << 1
	msrSEVSNP             = 1 << 2
)

func detectCVM(p cvmProbe) string {
	switch p.arch {
	case "amd64":
		// systemd's is x86_64 only, not i386.
		if p.cpuid != nil {
			return detectCVMx86(p)
		}
	case "s390x":
		if b, ok := p.firstByte("/sys/firmware/uv/prot_virt_guest"); ok && b == '1' {
			return "protvirt"
		}
	case "arm64":
		if p.exists("/sys/firmware/cca/realm_guest") || p.exists("/sys/devices/platform/arm-cca-dev") {
			return "cca"
		}
	}
	return "none"
}

// cpuidSig is a 12-byte signature from three registers.
func cpuidSig(r1, r2, r3 uint32) string {
	var b [12]byte
	binary.LittleEndian.PutUint32(b[0:], r1)
	binary.LittleEndian.PutUint32(b[4:], r2)
	binary.LittleEndian.PutUint32(b[8:], r3)
	return string(b[:])
}

func detectCVMx86(p cvmProbe) string {
	// Bare metal: nothing to look for.
	if _, _, ecx, _ := p.cpuid(cpuidProcessorInfo, 0); ecx&cpuidFeatureHypervisr == 0 {
		return "none"
	}
	// The vendor: EBX, EDX, ECX ("swapped", as leaf 0 orders it).
	_, b, c, d := p.cpuid(0, 0)
	switch cpuidSig(b, d, c) {
	case "AuthenticAMD":
		return detectSEV(p)
	case "GenuineIntel":
		return detectTDX(p)
	}
	return "none"
}

func detectSEV(p cvmProbe) string {
	if max, _, _, _ := p.cpuid(cpuidHighestExtended, 0); max < cpuidAMDEncryptedMem {
		return "none"
	}
	if eax, _, _, _ := p.cpuid(cpuidAMDEncryptedMem, 0); eax&eaxSEV == 0 {
		// Azure hides this leaf from its SEV-SNP guests; Hyper-V's
		// isolation leaves tell instead.
		if hyperVIsolated(p, hyperVIsolationSNP) {
			return "sev-snp"
		}
		return "none"
	}
	// The kernel's own file first (Linux 7.4): it needs neither root nor
	// the msr module. Not every SEV guest has it.
	v, err := p.sevStatus()
	if err != nil {
		v, err = p.msr(msrAMD64SEV)
	}
	if err != nil {
		// SEV advertised, the mode unreadable (no msr module): plain
		// SEV, never "none".
		return "sev"
	}
	// SNP implies ES implies SEV: the strongest first.
	switch {
	case v&msrSEVSNP != 0:
		return "sev-snp"
	case v&msrSEVES != 0:
		return "sev-es"
	case v&msrSEV != 0:
		return "sev"
	}
	return "none"
}

func detectTDX(p cvmProbe) string {
	// An unsupported leaf returns the highest basic leaf's data rather
	// than faulting, so the signature check alone is enough.
	_, b, c, d := p.cpuid(cpuidIntelTDX, 0)
	if cpuidSig(b, d, c) == "IntelTDX    " {
		return "tdx"
	}
	if hyperVIsolated(p, hyperVIsolationTDX) {
		return "tdx"
	}
	return "none"
}

// hyperVIsolated is systemd's detect_hyperv_cvm: a Hyper-V guest
// partition that is isolated, of the given type.
func hyperVIsolated(p cvmProbe, typ uint32) bool {
	max, b, c, d := p.cpuid(cpuidHyperVVendor, 0)
	if max < cpuidHyperVMin || max > cpuidHyperVMax {
		return false
	}
	if cpuidSig(b, c, d) != "Microsoft Hv" {
		return false
	}
	_, feat, _, _ := p.cpuid(cpuidHyperVFeatures, 0)
	if feat&hyperVIsolation == 0 || feat&hyperVCPUManagement != 0 {
		return false
	}
	_, iso, _, _ := p.cpuid(cpuidHyperVIsolation, 0)
	return iso&hyperVIsolationMask == typ
}
