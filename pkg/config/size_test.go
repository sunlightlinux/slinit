package config

import "testing"

func TestSystemdPermyriad(t *testing.T) {
	for in, want := range map[string]int{"10%": 1000, "12.5%": 1250, "100%": 10000, "5‰": 50, "7‱": 7, "0%": 0} {
		if got, ok, err := SystemdPermyriad(in); !ok || err != nil || got != want {
			t.Errorf("SystemdPermyriad(%q) = %d, %v, %v; want %d", in, got, ok, err, want)
		}
	}
	if _, ok, _ := SystemdPermyriad("512M"); ok {
		t.Error("a size read as a percentage")
	}
	for _, in := range []string{"101%", "-5%", "x%", "1.234%", "99999999999%"} {
		if got, ok, err := SystemdPermyriad(in); !ok || err == nil {
			t.Errorf("SystemdPermyriad(%q) = %d, %v, %v; want refused", in, got, ok, err)
		}
	}
}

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
