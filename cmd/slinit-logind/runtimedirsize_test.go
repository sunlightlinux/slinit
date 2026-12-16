package main

import (
	"os"
	"testing"
)

func TestRuntimeDirConfigParse(t *testing.T) {
	ps := uint64(os.Getpagesize())
	for in, want := range map[string]uint64{
		"2M":    2 << 20,
		"1.5G":  3 << 29,
		"1000":  ps, // page-aligned up
		"10%":   runtimeDirectorySize(),
		"100%":  physicalMemoryScale(10000),
		"12.5%": physicalMemoryScale(1250),
	} {
		c := defaultButtonConfig()
		c.parse("[Login]\nRuntimeDirectorySize="+in+"\n", "t")
		if c.RuntimeDirectorySize != want || len(c.Warnings) != 0 {
			t.Errorf("RuntimeDirectorySize=%s: %d, warnings %v; want %d", in, c.RuntimeDirectorySize, c.Warnings, want)
		}
	}
	// Refused, the previous value kept: zero (a tmpfs of size 0 has no
	// limit), negatives, a percentage over 100, garbage, overflow.
	for _, in := range []string{"0", "0%", "-1M", "101%", "lots", "16E", "18446744073709551615"} {
		c := defaultButtonConfig()
		c.parse("[Login]\nRuntimeDirectorySize=2M\nRuntimeDirectorySize="+in+"\n", "t")
		if c.RuntimeDirectorySize != 2<<20 || len(c.Warnings) != 1 {
			t.Errorf("RuntimeDirectorySize=%q: %d, warnings %v; want 2M kept and one warning", in, c.RuntimeDirectorySize, c.Warnings)
		}
	}

	// Empty is the default again, for both.
	c := defaultButtonConfig()
	c.parse("[Login]\nRuntimeDirectorySize=2M\nRuntimeDirectorySize=\n"+
		"RuntimeDirectoryInodesMax=7\nRuntimeDirectoryInodesMax=\n", "t")
	if c.RuntimeDirectorySize != 0 || c.runtimeDirInodesSet || len(c.Warnings) != 0 {
		t.Errorf("emptied: size %d, inodes set %v, warnings %v; want both unset",
			c.RuntimeDirectorySize, c.runtimeDirInodesSet, c.Warnings)
	}

	c = defaultButtonConfig()
	c.parse("[Login]\nRuntimeDirectoryInodesMax=64K\n", "t")
	if !c.runtimeDirInodesSet || c.RuntimeDirectoryInodesMax != 64<<10 {
		t.Errorf("RuntimeDirectoryInodesMax=64K: %d", c.RuntimeDirectoryInodesMax)
	}
	c.parse("[Login]\nRuntimeDirectoryInodesMax=0\n", "t")
	if !c.runtimeDirInodesSet || c.RuntimeDirectoryInodesMax != 0 {
		t.Error("RuntimeDirectoryInodesMax=0 not taken")
	}
	c = defaultButtonConfig()
	c.parse("[Login]\nRuntimeDirectoryInodesMax=-5\nRuntimeDirectoryInodesMax=many\n", "t")
	if c.runtimeDirInodesSet || len(c.Warnings) != 2 {
		t.Errorf("bad inode counts taken: set=%v warnings %v", c.runtimeDirInodesSet, c.Warnings)
	}
}

// Unset, the limits are systemd's: 10% of RAM, one inode per 4 KiB of
// the size in force (rounded up), a configured one included.
func TestRuntimeDirLimits(t *testing.T) {
	m := &manager{inhibitors: newInhibitRegistry()}
	def := runtimeDirectorySize()
	size, inodes := m.runtimeDirLimits()
	if size != def || inodes != (def+4095)/4096 {
		t.Errorf("defaults %d/%d, want %d/%d", size, inodes, def, (def+4095)/4096)
	}
	cfg := defaultButtonConfig()
	cfg.parse("[Login]\nRuntimeDirectorySize=8M\n", "t")
	m.buttons = cfg
	if size, inodes = m.runtimeDirLimits(); size != 8<<20 || inodes != 2048 {
		t.Errorf("RuntimeDirectorySize=8M: %d/%d", size, inodes)
	}
	cfg.parse("[Login]\nRuntimeDirectoryInodesMax=100\n", "t")
	m.buttons = cfg
	p := &managerProperties{m: m}
	for name, want := range map[string]uint64{"RuntimeDirectorySize": 8 << 20, "RuntimeDirectoryInodesMax": 100} {
		v, err := p.Get("", name)
		if err != nil || v.Value().(uint64) != want {
			t.Errorf("%s = %v, %v; want %d", name, v, err, want)
		}
	}
}

// The scale never yields 0, which a tmpfs reads as no limit.
func TestPhysicalMemoryScaleFloor(t *testing.T) {
	if got := physicalMemoryScale(0); got != uint64(os.Getpagesize()) {
		t.Errorf("physicalMemoryScale(0) = %d, want one page", got)
	}
}
