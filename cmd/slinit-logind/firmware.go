package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/polkit"
)

// Reboot into the firmware's setup screen.
//
// Plasma's logout screen and GNOME offer "Restart to UEFI setup" when
// CanRebootToFirmwareSetup says yes, and set it with
// SetRebootToFirmwareSetup before rebooting. The request is one bit in an
// EFI variable, EFI_OS_INDICATIONS_BOOT_TO_FW_UI in OsIndications, which
// the firmware reads and clears on the next boot; whether the firmware
// honours it at all is in OsIndicationsSupported. Both methods were
// missing, so the option was never offered.
//
// This is all systemd-logind does for it (efi_set_reboot_to_firmware),
// and it is done the same way: through efivarfs, the variable written
// whole, its immutable flag lifted for the write and put back after.

const (
	efiGlobalGUID       = "8be4df61-93ca-11d2-aa0d-00e098032b8c"
	osIndicationsFWUI   = uint64(1) // EFI_OS_INDICATIONS_BOOT_TO_FW_UI
	efiVariableNVBSRT   = uint32(0x7)
	firmwareSetupAction = "org.freedesktop.login1.set-reboot-to-firmware-setup"
	fsImmutableFL       = 0x10 // FS_IMMUTABLE_FL, linux/fs.h
)

// efivarsDir is efivarfs. A variable for the tests.
var efivarsDir = "/sys/firmware/efi/efivars"

func efiVarPath(name string) string {
	return filepath.Join(efivarsDir, name+"-"+efiGlobalGUID)
}

// readEFIUint64 reads a 64-bit EFI variable: efivarfs serves four bytes
// of attributes, then the data.
func readEFIUint64(name string) (uint64, error) {
	b, err := os.ReadFile(efiVarPath(name))
	if err != nil {
		return 0, err
	}
	if len(b) != 4+8 {
		return 0, fmt.Errorf("%s: %d bytes, want 12", name, len(b))
	}
	return binary.LittleEndian.Uint64(b[4:]), nil
}

// firmwareSetupSupported reports whether the firmware takes the request.
func firmwareSetupSupported() bool {
	v, err := readEFIUint64("OsIndicationsSupported")
	return err == nil && v&osIndicationsFWUI != 0
}

// rebootToFirmwareSetup reports whether the next boot is set to enter it.
func rebootToFirmwareSetup() bool {
	v, err := readEFIUint64("OsIndications")
	return err == nil && v&osIndicationsFWUI != 0
}

// setRebootToFirmwareSetup sets or clears the bit, keeping every other
// bit of OsIndications as it was. Nothing is written when the bit is
// already as asked: each write wears the firmware's flash.
func setRebootToFirmwareSetup(on bool) error {
	cur, err := readEFIUint64("OsIndications")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	want := cur &^ osIndicationsFWUI
	if on {
		want |= osIndicationsFWUI
	}
	if want == cur {
		// Already as asked, or nothing to clear in a variable that does
		// not exist: no write.
		return nil
	}

	path := efiVarPath("OsIndications")
	buf := make([]byte, 12)
	binary.LittleEndian.PutUint32(buf, efiVariableNVBSRT)
	binary.LittleEndian.PutUint64(buf[4:], want)

	// efivarfs marks most variables immutable so that a stray rm cannot
	// brick a machine; lift the flag for this write only.
	restore := liftImmutable(path)
	defer restore()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|unix.O_NOCTTY, 0o644)
	if err != nil {
		return err
	}
	// One write: efivarfs takes the attributes and the data together.
	_, werr := f.Write(buf)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// liftImmutable clears FS_IMMUTABLE_FL on path, if it is set, and
// returns what puts it back.
func liftImmutable(path string) func() {
	f, err := os.Open(path)
	if err != nil {
		return func() {}
	}
	defer f.Close()
	flags, err := unix.IoctlGetUint32(int(f.Fd()), unix.FS_IOC_GETFLAGS)
	if err != nil || flags&fsImmutableFL == 0 {
		return func() {}
	}
	if unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, int(flags&^fsImmutableFL)) != nil {
		return func() {}
	}
	return func() {
		if g, err := os.Open(path); err == nil {
			_ = unix.IoctlSetPointerInt(int(g.Fd()), unix.FS_IOC_SETFLAGS, int(flags))
			g.Close()
		}
	}
}

// actionActiveMay lists the actions whose polkit default lets the user of
// the active local session (allow_active=yes); the others are
// auth_admin_keep throughout, which without polkitd means root.
var actionActiveMay = map[string]bool{
	firmwareSetupAction:   true,
	rebootParameterAction: false,
	bootLoaderMenuAction:  true,
	bootLoaderEntryAction: true,
	setWallMessageAction:  false,
}

// authorizeAction decides a call guarded by one polkit action: root
// always; anyone else as polkitd says; and without polkitd on the bus,
// the action's default applied here, as authorizePower falls back to
// mayPower. Any other failure of polkitd's refuses.
func (m *manager) authorizeAction(sender dbus.Sender, action, what string) *dbus.Error {
	return m.authorizeActionInteractive(sender, action, what, false)
}

// authorizeActionInteractive is authorizeAction for a call whose header
// may allow an agent to prompt (interactive).
func (m *manager) authorizeActionInteractive(sender dbus.Sender, action, what string, interactive bool) *dbus.Error {
	uid, err := senderUID(m, sender)
	if err != nil {
		return errAccessDenied("%s: cannot identify the caller", what)
	}
	if uid == 0 {
		return nil
	}
	if m.polkit != nil {
		ok, challenge, err := m.polkit.Check(sender, action, nil, interactive)
		if err == nil {
			if ok {
				return nil
			}
			if challenge && !interactive {
				return polkit.ErrInteractiveAuthRequired(action)
			}
			return errAccessDenied("%s: access denied", what)
		}
		if !polkit.Absent(err) {
			m.dbgf("%s: refused uid %d, polkitd failed (%v)", what, uid, err)
			return errAccessDenied("%s: access denied, polkitd did not answer", what)
		}
		m.dbgf("%s: polkitd not there (%v), built-in rule decides", what, err)
	}
	if !actionActiveMay[action] {
		return errAccessDenied("%s: access denied", what)
	}
	if id, why := m.callerActiveLocalSession(sender, uid); id == "" {
		m.dbgf("%s: refused uid %d: %s", what, uid, why)
		return errAccessDenied("%s: access denied", what)
	}
	return nil
}

// canAction is authorizeAction's answer as a Can* method gives it.
func (m *manager) canAction(sender dbus.Sender, action string) string {
	uid, err := senderUID(m, sender)
	if err != nil {
		return "no"
	}
	if uid == 0 {
		return "yes"
	}
	if m.polkit != nil {
		ok, challenge, err := m.polkit.Check(sender, action, nil, false)
		switch {
		case err != nil && !polkit.Absent(err):
			return "no" // the call would be refused
		case err != nil:
		case ok:
			return "yes"
		case challenge:
			return "challenge"
		default:
			return "no"
		}
	}
	if actionActiveMay[action] {
		if id, _ := m.callerActiveLocalSession(sender, uid); id != "" {
			return "yes"
		}
	}
	return "no"
}

// CanRebootToFirmwareSetup is "na" where the firmware does not take the
// request (or the machine did not boot through EFI), and otherwise says
// whether the caller may set it.
func (m *manager) CanRebootToFirmwareSetup(sender dbus.Sender) (string, *dbus.Error) {
	if !firmwareSetupSupported() {
		return "na", nil
	}
	return m.canAction(sender, firmwareSetupAction), nil
}

func (m *manager) SetRebootToFirmwareSetup(sender dbus.Sender, enable bool) *dbus.Error {
	if !firmwareSetupSupported() {
		return dbus.NewError("org.freedesktop.DBus.Error.NotSupported",
			[]any{"Firmware does not support boot into firmware."})
	}
	if err := m.authorizeAction(sender, firmwareSetupAction, "SetRebootToFirmwareSetup"); err != nil {
		return err
	}
	if err := setRebootToFirmwareSetup(enable); err != nil {
		return dbus.NewError("org.freedesktop.DBus.Error.Failed",
			[]any{fmt.Sprintf("Cannot set boot into firmware: %v", err)})
	}
	return nil
}

// The reboot parameter: an argument handed to the kernel with the next
// reboot (LINUX_REBOOT_CMD_RESTART2), which some boot loaders and
// firmwares read — "recovery", "bootloader", a slot to boot. systemd
// keeps it in /run/systemd/reboot-param, where PID 1 reads it at the
// start of a reboot (pkg/shutdown), so `systemctl reboot ARG` habits and
// tools writing that file keep working.

const rebootParameterAction = "org.freedesktop.login1.set-reboot-parameter"

// rebootParamPath is the file. A variable for the tests.
var rebootParamPath = "/run/systemd/reboot-param"

func rebootParameter() string {
	b, err := os.ReadFile(rebootParamPath)
	if err != nil {
		return ""
	}
	return string(bytes.TrimSpace(b))
}

// CanRebootParameter: the kernel takes one on every architecture slinit
// runs on, so the answer is the caller's right to set it.
func (m *manager) CanRebootParameter(sender dbus.Sender) (string, *dbus.Error) {
	return m.canAction(sender, rebootParameterAction), nil
}

// SetRebootParameter sets the parameter, or clears it with "". systemd's
// rule for the value: printable, at most a page.
func (m *manager) SetRebootParameter(sender dbus.Sender, value string) *dbus.Error {
	if len(value) > 4095 || strings.IndexFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{"Invalid reboot parameter"})
	}
	if err := m.authorizeAction(sender, rebootParameterAction, "SetRebootParameter"); err != nil {
		return err
	}
	var err error
	if value == "" {
		err = os.Remove(rebootParamPath)
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	} else if err = os.MkdirAll(filepath.Dir(rebootParamPath), 0o755); err == nil {
		err = writeFileAtomic(rebootParamPath, []byte(value+"\n"), 0o644)
	}
	if err != nil {
		return dbus.NewError("org.freedesktop.DBus.Error.Failed",
			[]any{fmt.Sprintf("Cannot set the reboot parameter: %v", err)})
	}
	return nil
}
