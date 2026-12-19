package main

import (
	"errors"
	"io/fs"
	"os"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
	"github.com/sunlightlinux/slinit/pkg/snapshot"
)

// saveSoftRebootSnapshot writes what the next generation restores to path.
//
// Whatever is there already goes first. A snapshot is consumed by the
// generation that restores it, so one still there is one it could not read
// (written by a newer slinit, cut short). SoftReboot hands over whatever
// file it finds: had this write failed, as on a full /run, a slinit that
// can read the old one would have brought back pins, activations and
// variables from several soft reboots ago. With no file it boots fresh.
func saveSoftRebootSnapshot(path string, set *service.ServiceSet, logger *logging.Logger) {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		logger.Error("Soft-reboot snapshot: removing the previous one: %v", err)
	}
	snap := snapshot.Capture(set)
	if err := snapshot.Write(path, snap); err != nil {
		logger.Error("Soft-reboot snapshot write failed: %v", err)
		return
	}
	logger.Info("Soft-reboot snapshot saved to %s (%d service intents, %d global env vars)",
		path, len(snap.Services), len(snap.GlobalEnv))
}
