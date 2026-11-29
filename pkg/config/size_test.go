package config

import "testing"

func TestSystemdSize(t *testing.T) {
	for in, want := range map[string]uint64{
		"512": 512, "4K": 4096, "1.5G": 3 << 29, "1G 512M": 3 << 29, "767M": 767 << 20,
	} {
		if got, err := SystemdSize(in); err != nil || got != want {
			t.Errorf("SystemdSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "lots", "-1", "1k", "16E"} {
		if got, err := SystemdSize(in); err == nil {
			t.Errorf("SystemdSize(%q) = %d, want refused", in, got)
		}
	}
}
