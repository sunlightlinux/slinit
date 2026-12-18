package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// "Docked", as systemd-logind means it (manager_is_docked): a dock switch
// reads docked, a device udev tagged "docked" is there, or at least one
// external display is connected. A laptop driving a monitor with its lid shut is being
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

// externalDisplays counts the external connectors as systemd's
// count_external_displays does: active is a display being driven (enabled
// and not reported "disconnected", "unknown" counting), attached one whose
// hotplug status reads "connected" — the one signal that survives the
// display being put to sleep.
func externalDisplays() (active, attached int) {
	ents, err := os.ReadDir(drmClassDir)
	if err != nil {
		return 0, 0
	}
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
		status := readAttr(filepath.Join(dir, "status"))
		if readAttr(filepath.Join(dir, "enabled")) == "enabled" && status != "" && status != "disconnected" {
			active++
		}
		if status == "connected" {
			attached++
		}
	}
	return active, attached
}

// inputClassDir and udevDataDir are where keyboards are found. Variables
// for the tests.
var (
	inputClassDir = "/sys/class/input"
	udevDataDir   = "/run/udev/data"
)

// externalKeyboard reports a keyboard that is not part of the chassis,
// which systemd asks of udev (ID_INPUT_KEYBOARD=1, ID_INTEGRATION=
// external). udev's ID_INTEGRATION is read where it was set; eudev sets
// none, so otherwise a keyboard on USB or Bluetooth counts as external —
// what systemd's 65-integration.rules decides for those buses. A
// keyboard is input_id's: every key from KEY_ESC to KEY_S.
func externalKeyboard() bool {
	ents, err := os.ReadDir(inputClassDir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), "input") {
			continue
		}
		dir := filepath.Join(inputClassDir, e.Name())
		if !hasKeyboardKeys(readAttr(filepath.Join(dir, "capabilities", "key"))) {
			continue
		}
		switch udevProperty(e.Name(), "ID_INTEGRATION") {
		case "external":
			return true
		case "internal":
			continue
		}
		switch readAttr(filepath.Join(dir, "id", "bustype")) {
		case "0005": // BUS_BLUETOOTH
			return true
		case "0003": // BUS_USB, unless the port says it is built in
			if usbRemovable(dir) != "fixed" {
				return true
			}
		}
	}
	return false
}

// usbRemovable is the "removable" attribute of the USB device an input
// device hangs off — "fixed" for a laptop's own keyboard on an internal
// hub, which systemd's integration rules call internal — or "" when
// there is none.
func usbRemovable(inputDir string) string {
	p, err := filepath.EvalSymlinks(filepath.Join(inputDir, "device"))
	if err != nil {
		return ""
	}
	// Up the device path to the nearest USB device: a few levels, never
	// past the root.
	for i := 0; i < 8 && p != "/" && p != "."; i++ {
		if v := readAttr(filepath.Join(p, "removable")); v != "" {
			return v
		}
		p = filepath.Dir(p)
	}
	return ""
}

// hasKeyboardKeys reads a capabilities/key bitmap — hex words, the
// lowest last — for keys 1 to 31, input_id's test for a keyboard.
func hasKeyboardKeys(caps string) bool {
	f := strings.Fields(caps)
	if len(f) == 0 {
		return false
	}
	low, err := strconv.ParseUint(f[len(f)-1], 16, 64)
	return err == nil && low&0xfffffffe == 0xfffffffe
}

// udevProperty reads one property of an input device from udev's
// database, "" when udev recorded none.
func udevProperty(sysname, key string) string {
	b, err := os.ReadFile(filepath.Join(udevDataDir, "+input:"+sysname))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "E:"+key+"="); ok {
			return v
		}
	}
	return ""
}

func readAttr(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// dockedOrExternalDisplays is the Docked property and the lid's notion
// of docked: systemd's manager_is_docked. A dock that udev knows is
// enough, with nothing plugged into it. A display being driven is
// enough; one plugged in but asleep (DPMS) counts only alongside an
// external keyboard, since a cable dangling from a laptop is too weak a
// sign — without the second signal a laptop on a desk suspended the
// moment its monitor blanked on an idle timer.
func dockedOrExternalDisplays() bool {
	return switchDocked() || displaysDocked()
}

// dockPresent reports whether a device carries the udev tag "docked"
// (TAG+="docked" in a rule for something built into a docking station),
// as systemd's manager_enumerate_docks does. A tag the device had once
// and has no longer does not count, nor one of a device that udev no
// longer lists.
func dockPresent() bool {
	ents, err := os.ReadDir(filepath.Join(udevRunDir, "tags", "docked"))
	if err != nil {
		return false
	}
	for _, e := range ents {
		db := readDeviceDB(e.Name())
		if db.found && (!db.hasTags || slices.Contains(db.current, "docked")) {
			return true
		}
	}
	return false
}

// displaysDocked is dockedOrExternalDisplays without the dock switch,
// which the button watcher follows from its own devices: sysfs and udev's
// database only, no input device opened.
func displaysDocked() bool {
	if dockPresent() {
		return true
	}
	active, attached := externalDisplays()
	return active > 0 || attached > 0 && externalKeyboard()
}
