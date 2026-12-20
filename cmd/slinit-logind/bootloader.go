package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// Reboot into the boot loader's menu, or into one of its entries, once.
//
// systemd-boot reads two one-shot EFI variables at the next boot:
// LoaderConfigTimeoutOneShot (show the menu for this long) and
// LoaderEntryOneShot (boot this entry), and publishes the entries it
// found in LoaderEntries and what it supports in LoaderFeatures. Plasma's
// logout screen offers "Restart → <entry>" from BootLoaderEntries, and
// systemctl reboot --boot-loader-menu / --boot-loader-entry use the same
// calls. They were missing. As in systemd, they answer "na" unless the
// boot loader announced support — GRUB announces none, so on a GRUB
// machine nothing changes.

const (
	loaderGUID                = "4a67b082-0a4c-41cf-b6c7-440b29bb8c4f"
	loaderFeatureTimeoutOnce  = uint64(1) << 1 // EFI_LOADER_FEATURE_CONFIG_TIMEOUT_ONE_SHOT
	loaderFeatureEntryOnce    = uint64(1) << 3 // EFI_LOADER_FEATURE_ENTRY_ONESHOT
	bootLoaderMenuAction      = "org.freedesktop.login1.set-reboot-to-boot-loader-menu"
	bootLoaderEntryAction     = "org.freedesktop.login1.set-reboot-to-boot-loader-entry"
	loaderTimeoutOneShotVar   = "LoaderConfigTimeoutOneShot"
	loaderEntryOneShotVar     = "LoaderEntryOneShot"
	loaderEntriesVar          = "LoaderEntries"
	loaderFeaturesVar         = "LoaderFeatures"
	maxLoaderVariableSize     = 64 << 10
	maxBootLoaderEntryNameLen = 255
)

func loaderVarPath(name string) string {
	return filepath.Join(efivarsDir, name+"-"+loaderGUID)
}

// readLoaderVar reads a boot loader variable's data, without the four
// bytes of attributes efivarfs puts first.
func readLoaderVar(name string) ([]byte, error) {
	f, err := os.Open(loaderVarPath(name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b := make([]byte, maxLoaderVariableSize+4)
	n, err := f.Read(b)
	if err != nil {
		return nil, err
	}
	if n < 4 {
		return nil, fmt.Errorf("%s: %d bytes", name, n)
	}
	return b[4:n], nil
}

// loaderFeatures is what the boot loader announced; 0 when it announced
// nothing, which is every loader but systemd-boot.
func loaderFeatures() uint64 {
	b, err := readLoaderVar(loaderFeaturesVar)
	if err != nil || len(b) != 8 {
		return 0
	}
	return binary.LittleEndian.Uint64(b)
}

// utf16Strings decodes NUL-terminated UTF-16LE strings, the shape of the
// loader's string variables (one string) and of LoaderEntries (a list).
func utf16Strings(b []byte) []string {
	var out []string
	var cur []uint16
	for i := 0; i+1 < len(b); i += 2 {
		c := binary.LittleEndian.Uint16(b[i:])
		if c == 0 {
			out = append(out, string(utf16.Decode(cur)))
			cur = cur[:0]
			continue
		}
		cur = append(cur, c)
	}
	if len(cur) > 0 {
		out = append(out, string(utf16.Decode(cur)))
	}
	return out
}

// encodeUTF16 is a NUL-terminated UTF-16LE string, as systemd's
// efi_set_variable_string writes one.
func encodeUTF16(s string) []byte {
	u := append(utf16.Encode([]rune(s)), 0)
	b := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
	return b
}

// bootLoaderEntries lists the entries the boot loader found at boot.
func bootLoaderEntries() []string {
	b, err := readLoaderVar(loaderEntriesVar)
	if err != nil {
		return []string{}
	}
	out := []string{}
	for _, e := range utf16Strings(b) {
		if e != "" {
			out = append(out, e)
		}
	}
	return out
}

// writeLoaderVar writes, or with data nil deletes, a boot loader
// variable, the immutable flag lifted around it.
func writeLoaderVar(name string, data []byte) error {
	path := loaderVarPath(name)
	restore := liftImmutable(path)
	defer restore()
	if data == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	buf := make([]byte, 4+len(data))
	binary.LittleEndian.PutUint32(buf, efiVariableNVBSRT)
	copy(buf[4:], data)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|unix.O_NOCTTY, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(buf)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// rebootToBootLoaderMenu is the RebootToBootLoaderMenu property: the
// requested menu timeout in microseconds, UINT64_MAX for none.
func rebootToBootLoaderMenu() uint64 {
	b, err := readLoaderVar(loaderTimeoutOneShotVar)
	if err != nil {
		return infinity
	}
	s := utf16Strings(b)
	if len(s) == 0 {
		return infinity
	}
	secs, err := strconv.ParseUint(strings.TrimSpace(s[0]), 10, 64)
	if err != nil || secs > infinity/1_000_000 {
		return infinity
	}
	return secs * 1_000_000
}

func rebootToBootLoaderEntry() string {
	b, err := readLoaderVar(loaderEntryOneShotVar)
	if err != nil {
		return ""
	}
	if s := utf16Strings(b); len(s) > 0 {
		return s[0]
	}
	return ""
}

// validBootLoaderEntryName is systemd's efi_loader_entry_name_valid.
func validBootLoaderEntryName(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > maxBootLoaderEntryNameLen {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '+', c == '-', c == '_', c == '.', c == '@':
		default:
			return false
		}
	}
	return true
}

func (m *manager) CanRebootToBootLoaderMenu(sender dbus.Sender) (string, *dbus.Error) {
	if loaderFeatures()&loaderFeatureTimeoutOnce == 0 {
		return "na", nil
	}
	return m.canAction(sender, bootLoaderMenuAction), nil
}

// SetRebootToBootLoaderMenu asks for the menu for timeout microseconds
// at the next boot (second granularity, rounded up, as systemd), or with
// UINT64_MAX withdraws the request.
func (m *manager) SetRebootToBootLoaderMenu(sender dbus.Sender, msg dbus.Message, timeout uint64) *dbus.Error {
	if loaderFeatures()&loaderFeatureTimeoutOnce == 0 {
		return dbus.NewError("org.freedesktop.DBus.Error.NotSupported",
			[]any{"Boot loader does not support boot into boot loader menu."})
	}
	if err := m.authorizeAction(sender, bootLoaderMenuAction, "SetRebootToBootLoaderMenu", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	var data []byte
	if timeout != infinity {
		data = encodeUTF16(strconv.FormatUint((timeout+999_999)/1_000_000, 10))
	}
	if err := writeLoaderVar(loaderTimeoutOneShotVar, data); err != nil {
		return dbus.NewError("org.freedesktop.DBus.Error.Failed",
			[]any{fmt.Sprintf("Cannot set the boot loader menu timeout: %v", err)})
	}
	return nil
}

func (m *manager) CanRebootToBootLoaderEntry(sender dbus.Sender) (string, *dbus.Error) {
	if loaderFeatures()&loaderFeatureEntryOnce == 0 {
		return "na", nil
	}
	return m.canAction(sender, bootLoaderEntryAction), nil
}

// SetRebootToBootLoaderEntry asks for one entry at the next boot, an
// entry the boot loader listed, or with "" withdraws the request.
func (m *manager) SetRebootToBootLoaderEntry(sender dbus.Sender, msg dbus.Message, entry string) *dbus.Error {
	if loaderFeatures()&loaderFeatureEntryOnce == 0 {
		return dbus.NewError("org.freedesktop.DBus.Error.NotSupported",
			[]any{"Loader does not support boot into boot loader entry."})
	}
	if err := m.authorizeAction(sender, bootLoaderEntryAction, "SetRebootToBootLoaderEntry", dbusservice.MayPrompt(msg, false)); err != nil {
		return err
	}
	if entry != "" {
		if !validBootLoaderEntryName(entry) {
			return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
				[]any{fmt.Sprintf("Boot loader entry name '%s' is not valid, refusing.", entry)})
		}
		known := false
		for _, e := range bootLoaderEntries() {
			if e == entry {
				known = true
				break
			}
		}
		if !known {
			return dbus.NewError("org.freedesktop.DBus.Error.NotSupported",
				[]any{fmt.Sprintf("Boot loader entry '%s' is not known.", entry)})
		}
	}
	var data []byte
	if entry != "" {
		data = encodeUTF16(entry)
	}
	if err := writeLoaderVar(loaderEntryOneShotVar, data); err != nil {
		return dbus.NewError("org.freedesktop.DBus.Error.Failed",
			[]any{fmt.Sprintf("Cannot set the boot loader entry: %v", err)})
	}
	return nil
}
