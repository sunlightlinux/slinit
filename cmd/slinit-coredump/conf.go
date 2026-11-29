package main

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// coredump.conf, systemd's format: an INI file whose [Coredump] section
// holds the settings. A machine moving off systemd already has one, so
// /etc/systemd/coredump.conf is read when slinit's own file is absent.
// Drop-in directories (coredump.conf.d) are not read.
var configPaths = []string{
	"/etc/slinit/coredump.conf",
	"/etc/systemd/coredump.conf",
}

// autoSize marks MaxUse= and KeepFree= as unset: their defaults depend on
// the size of the file system, which is only known at vacuum time.
const autoSize = math.MaxUint64

// sizeMax is systemd's PROCESS_SIZE_MAX, which is also its default
// ExternalSizeMax=: 32G on 64-bit, 1G on 32-bit.
var sizeMax = func() uint64 {
	if strconv.IntSize == 32 {
		return 1 << 30
	}
	return 32 << 30
}()

type coreConfig struct {
	// Storage is "none" or "external". systemd's "journal" puts the core
	// in the journal, which slinit's cannot hold; it is read as
	// "external", with a warning.
	Storage         string
	ProcessSizeMax  uint64
	ExternalSizeMax uint64
	MaxUse          uint64
	KeepFree        uint64

	// Warnings is what was wrong with the file. Parsing never fails: a
	// bad line must not cost the crash its record.
	Warnings []string
}

func defaultConfig() coreConfig {
	return coreConfig{
		Storage:         "external",
		ProcessSizeMax:  sizeMax,
		ExternalSizeMax: sizeMax,
		MaxUse:          autoSize,
		KeepFree:        autoSize,
	}
}

// loadConfig reads the first config file that exists; none means the
// defaults.
func loadConfig() coreConfig {
	cfg := defaultConfig()
	for _, path := range configPaths {
		b, err := readBounded(path, 64<<10)
		if err != nil {
			if !os.IsNotExist(err) {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: %v", path, err))
			}
			continue
		}
		cfg.parse(string(b), path)
		break
	}
	return cfg
}

// parse reads the [Coredump] section. Keys this helper does not implement
// (Compress=, JournalSizeMax=, EnterNamespace=) are ignored silently, as
// unknown keys are: a systemd file carries them and is still valid here.
func (c *coreConfig) parse(text, path string) {
	inSection := false
	for n, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			inSection = line == "[Coredump]"
			continue
		}
		if !inSection {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		where := fmt.Sprintf("%s:%d", path, n+1)
		switch key {
		case "Storage":
			switch value {
			case "none", "external":
				c.Storage = value
			case "journal":
				c.Storage = "external"
				c.warn("%s: Storage=journal is not supported, storing the core externally", where)
			default:
				c.warn("%s: Storage=%q is not none, external or journal; keeping %s", where, value, c.Storage)
			}
		case "ProcessSizeMax":
			c.ProcessSizeMax = c.size(value, key, where, c.ProcessSizeMax, true)
		case "ExternalSizeMax":
			c.ExternalSizeMax = c.size(value, key, where, c.ExternalSizeMax, true)
		case "MaxUse":
			c.MaxUse = c.size(value, key, where, c.MaxUse, false)
		case "KeepFree":
			c.KeepFree = c.size(value, key, where, c.KeepFree, false)
		}
	}
}

// size reads a systemd size. "infinity" is accepted only by the two
// *SizeMax= keys, as in systemd; an empty value restores the default.
func (c *coreConfig) size(value, key, where string, cur uint64, infinity bool) uint64 {
	if value == "" {
		d := defaultConfig()
		switch key {
		case "ProcessSizeMax":
			return d.ProcessSizeMax
		case "ExternalSizeMax":
			return d.ExternalSizeMax
		}
		return autoSize
	}
	if infinity && value == "infinity" {
		return math.MaxUint64
	}
	v, err := config.SystemdSize(value)
	if err != nil {
		c.warn("%s: %s=: %v; keeping the previous value", where, key, err)
		return cur
	}
	return v
}

func (c *coreConfig) warn(format string, args ...any) {
	c.Warnings = append(c.Warnings, fmt.Sprintf(format, args...))
}
