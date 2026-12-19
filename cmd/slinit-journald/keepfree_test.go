package main

import (
	"testing"
	"time"
)

// --vacuum-keep-free reaches the vacuum options, and is off by default.
func TestVacuumOptionsKeepFree(t *testing.T) {
	o := vacuumOptions(100, 1<<30, time.Hour, 5<<20, []string{".journal"})
	if o.KeepFree != 5<<20 || o.MaxFiles != 100 || o.MaxTotalSize != 1<<30 || o.MaxAge != time.Hour {
		t.Errorf("%+v", o)
	}
	if o := vacuumOptions(1, 1, 1, 0, nil); o.KeepFree != 0 {
		t.Errorf("off by default: %+v", o)
	}
	if o := vacuumOptions(1, 1, 1, -3, nil); o.KeepFree != 0 {
		t.Errorf("negative must be off: %+v", o)
	}
}
