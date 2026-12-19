package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// coredump.conf, systemd's format: an INI file whose [Coredump] section
// holds the settings. A machine moving off systemd already has one, so
// /etc/systemd/coredump.conf is read when slinit's own file is absent.
// The coredump.conf.d directories of both families are read after it, as
// systemd reads them: *.conf files by name, a file of a directory
// further down the list hiding one of the same name before it, an empty
// file or a link to /dev/null hiding it for good, each overriding what
// came before.
var configPaths = []string{
	"/etc/slinit/coredump.conf",
	"/etc/systemd/coredump.conf",
}

// dropinDirs is in ascending order of precedence; slinit's own directory
// outranks systemd's at each level, as the main files do.
var dropinDirs = []string{
	"/usr/lib/systemd/coredump.conf.d",
	"/usr/lib/slinit/coredump.conf.d",
	"/run/systemd/coredump.conf.d",
	"/run/slinit/coredump.conf.d",
	"/etc/systemd/coredump.conf.d",
	"/etc/slinit/coredump.conf.d",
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
	for _, path := range dropinFiles(dropinDirs, &cfg) {
		b, err := readBounded(path, 64<<10)
		if err != nil {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: %v", path, err))
			continue
		}
		cfg.parse(string(b), path)
	}
	return cfg
}

// dropinFiles lists the *.conf files of dirs (ascending precedence) in
// the order they apply: by name, the last directory's file for a name.
// One that is empty or a link to /dev/null masks the name and is left
// out. A directory that cannot be read is skipped, one that is not
// there silently.
func dropinFiles(dirs []string, cfg *coreConfig) []string {
	byName := map[string]string{}
	for _, dir := range dirs {
		ents, err := os.ReadDir(dir)
		if err != nil {
			if !os.IsNotExist(err) {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("%s: %v", dir, err))
			}
			continue
		}
		for _, e := range ents {
			if !strings.HasSuffix(e.Name(), ".conf") {
				continue
			}
			p := filepath.Join(dir, e.Name())
			if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
				byName[e.Name()] = "" // a mask, a dangling link or a directory
				continue
			}
			byName[e.Name()] = p
		}
	}
	names := make([]string, 0, len(byName))
	for n, p := range byName {
		if p != "" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = byName[n]
	}
	return out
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
