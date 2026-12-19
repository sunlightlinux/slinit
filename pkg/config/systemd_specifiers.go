package config

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/hostname"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/unitname"
)

// nameSpecifier is the value of %P, %I, %j, %J and %f, from the unit's name
// and, for an instance of a template, the instance: %I is the instance
// unescaped and %f the path it is the escaped form of (specifier_filename),
// which an instance that escapes no path has none of.
func nameSpecifier(name string, c byte) (string, bool) {
	unescape := func(s string) string {
		var b strings.Builder
		for i := 0; i < len(s); i++ {
			switch {
			case s[i] == '-':
				b.WriteByte('/')
			case s[i] == '\\' && i+3 < len(s) && s[i+1] == 'x' && unhex(s[i+2]) >= 0 && unhex(s[i+3]) >= 0:
				b.WriteByte(byte(unhex(s[i+2])<<4 | unhex(s[i+3])))
				i += 3
			default:
				b.WriteByte(s[i])
			}
		}
		return b.String()
	}
	name, instance, isInstance := cutInstance(name)
	last := name[strings.LastIndexByte(name, '-')+1:]
	switch c {
	case 'I':
		v, err := unitname.Unescape(instance)
		return v, err == nil
	case 'P':
		return unescape(name), true
	case 'j':
		return last, true
	case 'J':
		return unescape(last), true
	case 'f':
		if isInstance {
			p, err := unitname.PathUnescape(instance)
			return p, err == nil
		}
		return "/" + strings.TrimPrefix(unescape(name), "/"), true
	}
	return "", false
}

// fixedSpecifier is the value of a specifier that is the same on every
// host, for the system instance: what the system manager itself is and
// where things are (src/core/unit-printf.c). User= does not change %u
// and the like, in systemd either.
func fixedSpecifier(cfg *SystemdConfig, c byte) (string, bool) {
	switch c {
	case 'h':
		return "/root", true
	case 'u', 'g':
		return "root", true
	case 'U', 'G':
		return "0", true
	case 's':
		return "/bin/sh", true
	case 'D':
		return "/usr/share", true
	case 'd':
		return process.CredentialsDir(cfg.svcName), true
	}
	return "", false
}

// hostSpecifier is the value of a specifier that depends on the host, on
// this boot or on where the unit is, for a unit that is loaded rather than converted to a
// file: such a file may be used elsewhere, and after a reboot. "" with
// ok is one os-release does not set, which systemd makes empty too; !ok
// is one that cannot be told.
func hostSpecifier(cfg *SystemdConfig, c byte) (string, bool) {
	osRelease := func(key string) (string, bool) {
		for _, p := range osReleasePaths {
			if m, err := hostname.ParseOSRelease(p); err == nil {
				return m[key], true
			}
		}
		return "", false
	}
	id128 := func(path string) (string, bool) {
		b, err := os.ReadFile(path)
		id := strings.ReplaceAll(strings.TrimSpace(string(b)), "-", "")
		return id, err == nil && len(id) == 32
	}
	switch c {
	case 'y':
		return cfg.unitPath, true
	case 'Y':
		return filepath.Dir(cfg.unitPath), true
	case 'H', 'l', 'q':
		h, err := os.Hostname()
		if err != nil || h == "" || h == "(none)" || h == "localhost" {
			// Early in the boot, before anything has set the name.
			if s := hostname.ReadStatic(); s != "" {
				h, err = s, nil
			}
		}
		short, _, _ := strings.Cut(h, ".")
		switch c {
		case 'l':
			h = short
		case 'q':
			h = short
			if mi, err := hostname.LoadMachineInfo(); err == nil && mi.Get("PRETTY_HOSTNAME") != "" {
				h = mi.Get("PRETTY_HOSTNAME")
			}
		}
		return h, err == nil && h != ""
	case 'm':
		return id128(hostname.MachineIDPath)
	case 'b':
		return id128(hostname.BootIDPath)
	case 'a':
		return hostname.Architecture(), true
	case 'o':
		return osRelease("ID")
	case 'w':
		return osRelease("VERSION_ID")
	case 'W':
		return osRelease("VARIANT_ID")
	case 'B':
		return osRelease("BUILD_ID")
	case 'M':
		return osRelease("IMAGE_ID")
	case 'A':
		return osRelease("IMAGE_VERSION")
	}
	return "", false
}

var osReleasePaths = []string{"/etc/os-release", "/usr/lib/os-release"}

// tmpSpecifier is %T or %V: $TMPDIR, $TEMP or $TMP of the manager when it
// is a directory, else /tmp and /var/tmp. A file converted for later use
// does not take them from whoever runs the converter.
func tmpSpecifier(live bool, c byte) (string, bool) {
	if c != 'T' && c != 'V' {
		return "", false
	}
	if live {
		for _, e := range []string{"TMPDIR", "TEMP", "TMP"} {
			v := os.Getenv(e)
			if fi, err := os.Stat(v); filepath.IsAbs(v) && err == nil && fi.IsDir() {
				return filepath.Clean(v), true
			}
		}
	}
	if c == 'V' {
		return "/var/tmp", true
	}
	return "/tmp", true
}
