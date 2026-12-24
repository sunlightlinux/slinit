//go:build amd64

package service

import (
	"os"
	"strings"
	"testing"
)

// On the CPU running the test, leaf 0 read in the order the detection
// reads it is the vendor the kernel shows: the register order is right.
func TestCVMVendorOrderOnThisCPU(t *testing.T) {
	_, b, c, d := cpuid(0, 0)
	v := cpuidSig(b, d, c)
	data, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		t.Skip(err)
	}
	want := ""
	for line := range strings.Lines(string(data)) {
		if k, val, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "vendor_id" {
			want = strings.TrimSpace(val)
			break
		}
	}
	if want == "" {
		t.Skip("no vendor_id in /proc/cpuinfo")
	}
	if strings.TrimSpace(v) != want {
		t.Fatalf("vendor %q, /proc/cpuinfo says %q", v, want)
	}
	t.Logf("vendor %s, cvm %s", v, DetectConfidentialVirtualization())
}
