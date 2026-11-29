package main

import (
	"os"
	"path/filepath"
	"strings"
)

// "Docked", as systemd-logind means it (manager_is_docked_or_external_
// displays): a dock switch reads docked, or at least one external display
// is connected. A laptop driving a monitor with its lid shut is being
// used as a desktop, and HandleLidSwitchDocked= is what applies to it.
//
// The Docked property was always false, and the lid only consulted the
// dock switch, which few docks and no USB-C or HDMI monitor report. With
// HandleLidSwitch=suspend, closing the lid with a monitor attached
// suspended the machine under the person using it.

// drmClassDir lists the DRM connectors. A variable for the tests.
var drmClassDir = "/sys/class/drm"

// externalConnectors are the connector types systemd counts as external
// (a deny list of external types rather than an allow list of internal
// ones, so an unknown type never keeps a laptop from suspending).
var externalConnectors = []string{
	"VGA-", "DVI-I-", "DVI-D-", "DVI-A-", "Composite-", "SVIDEO-",
	"Component-", "DIN-", "DP-", "HDMI-A-", "HDMI-B-", "TV-",
}

// externalDisplays counts the enabled external connectors not reported
// "disconnected", as manager_count_external_displays does: a connector
// whose status reads anything else, "unknown" included, counts.
func externalDisplays() int {
	ents, err := os.ReadDir(drmClassDir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		// cardN-TYPE-M: a connector. cardN alone is the device.
		card, conn, ok := strings.Cut(e.Name(), "-")
		if !ok || !strings.HasPrefix(card, "card") {
			continue
		}
		external := false
		for _, p := range externalConnectors {
			if strings.HasPrefix(conn, p) {
				external = true
				break
			}
		}
		if !external {
			continue
		}
		dir := filepath.Join(drmClassDir, e.Name())
		if readAttr(filepath.Join(dir, "enabled")) != "enabled" {
			continue
		}
		if readAttr(filepath.Join(dir, "status")) != "disconnected" {
			n++
		}
	}
	return n
}

func readAttr(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// dockedOrExternalDisplays is the Docked property and the lid's notion
// of docked.
func dockedOrExternalDisplays() bool {
	return externalDisplays() > 0 || switchDocked()
}
