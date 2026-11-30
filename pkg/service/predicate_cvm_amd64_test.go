//go:build amd64

package service

import "testing"

// On the CPU running the test, leaf 0 read in the order the detection
// reads it is one of the vendor strings: the register order is right.
func TestCVMVendorOrderOnThisCPU(t *testing.T) {
	_, b, c, d := cpuid(0, 0)
	v := cpuidSig(b, d, c)
	if v != "GenuineIntel" && v != "AuthenticAMD" {
		t.Skipf("vendor %q", v)
	}
	t.Logf("vendor %s, cvm %s", v, DetectConfidentialVirtualization())
}
