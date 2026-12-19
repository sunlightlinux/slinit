package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/envfile"
	"github.com/sunlightlinux/slinit/pkg/hostname"
	"golang.org/x/sys/unix"
)

// Paths the specifiers read; variables for the tests.
var (
	machineIDPath = "/etc/machine-id"
	bootIDPath    = "/proc/sys/kernel/random/boot_id"
	osReleasePath = []string{"/etc/os-release", "/usr/lib/os-release"}
)

// expandSpecifiers resolves the %-specifiers sysusers.d(5) allows, the
// system and temporary-directory ones of systemd's
// system_and_tmp_specifier_table: %a %A %b %B %H %l %m %M %o %T %v %V
// %w %W and %%. An unknown specifier, or one whose value does not exist
// (no machine ID yet), fails the line, as there.
func expandSpecifiers(s string) (string, error) {
	if !strings.Contains(s, "%") {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			b.WriteByte(s[i])
			continue
		}
		i++
		if i >= len(s) {
			return "", errors.New("a lone % at the end")
		}
		v, err := specifier(s[i])
		if err != nil {
			return "", err
		}
		b.WriteString(v)
	}
	return b.String(), nil
}

func specifier(c byte) (string, error) {
	switch c {
	case '%':
		return "%", nil
	case 'a':
		return hostname.Architecture(), nil
	case 'b', 'm':
		path := bootIDPath
		if c == 'm' {
			path = machineIDPath
		}
		b, err := readSmall(path)
		if err != nil {
			return "", fmt.Errorf("specifier %%%c: %w", c, err)
		}
		id := strings.ReplaceAll(strings.TrimSpace(string(b)), "-", "")
		if len(id) != 32 {
			return "", fmt.Errorf("specifier %%%c: %s is not a 128-bit id", c, path)
		}
		return id, nil
	case 'H':
		return os.Hostname()
	case 'l':
		h, err := os.Hostname()
		h, _, _ = strings.Cut(h, ".")
		return h, err
	case 'v':
		var u unix.Utsname
		if err := unix.Uname(&u); err != nil {
			return "", err
		}
		return unix.ByteSliceToString(u.Release[:]), nil
	case 'o':
		return osRelease("ID"), nil
	case 'w':
		return osRelease("VERSION_ID"), nil
	case 'W':
		return osRelease("VARIANT_ID"), nil
	case 'B':
		return osRelease("BUILD_ID"), nil
	case 'M':
		return osRelease("IMAGE_ID"), nil
	case 'A':
		return osRelease("IMAGE_VERSION"), nil
	case 'T':
		return "/tmp", nil
	case 'V':
		return "/var/tmp", nil
	}
	return "", fmt.Errorf("unknown specifier %%%c", c)
}

// readSmall reads at most 64 KiB of a file: the files here are tiny and
// a hostile one must not be read whole.
func readSmall(path string) ([]byte, error) {
	f, err := openFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 64<<10))
}

// osRelease is one os-release field, unquoted; "" when absent.
func osRelease(key string) string {
	for _, p := range osReleasePath {
		b, err := readSmall(p)
		if err != nil {
			continue
		}
		return envfile.Map(b)[key]
	}
	return ""
}
