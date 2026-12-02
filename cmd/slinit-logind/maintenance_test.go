package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// DesignatedMaintenanceTime= is read, reported, and decides when a
// shutdown "at the next maintenance window" runs.
func TestDesignatedMaintenanceTime(t *testing.T) {
	cfg := writeConf(t, "[Login]\nDesignatedMaintenanceTime=*-*-* 03:00\n")
	if cfg.MaintenanceTime != "*-*-* 03:00" || cfg.maintenanceCalendar == nil {
		t.Fatalf("not read: %q %v", cfg.MaintenanceTime, cfg.maintenanceCalendar)
	}
	bad := writeConf(t, "[Login]\nDesignatedMaintenanceTime=whenever\n")
	if bad.maintenanceCalendar != nil || len(bad.Warnings) == 0 {
		t.Errorf("a bad expression was taken: %+v", bad.Warnings)
	}
	reset := writeConf(t, "[Login]\nDesignatedMaintenanceTime=daily\nDesignatedMaintenanceTime=\n")
	if reset.maintenanceCalendar != nil || reset.MaintenanceTime != "" {
		t.Errorf("an empty assignment did not reset it")
	}

	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	if got, err := nextMaintenanceWindow(nil, now); err != nil || !got.Equal(now.Add(time.Minute)) {
		t.Errorf("without a window: %v %v, want a minute on", got, err)
	}
	next, err := nextMaintenanceWindow(cfg.maintenanceCalendar, now)
	if err != nil || next.Hour() != 3 || next.Day() != 3 {
		t.Errorf("with a 03:00 window at 10:00: %v %v, want tomorrow 03:00", next, err)
	}
	past, _ := service.ParseCalendar("2001-01-01 00:00")
	if _, err := nextMaintenanceWindow(past, now); err == nil || !strings.HasSuffix(err.Name, "DesignatedMaintenanceTimeNotScheduled") {
		t.Errorf("a window in the past: %v", err)
	}
}
