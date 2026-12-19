// timezones.go — enumerate + validate IANA timezones.
//
// Preferred source is /usr/share/zoneinfo/tzdata.zi, which names every
// zone and alias; fall back to zone1970.tab, to zone.tab, then
// to walking /usr/share/zoneinfo/ recursively as a last resort. The
// walk is scoped to files whose first four bytes are "TZif" — the
// tzfile(5) magic — so we do not surface pseudo-entries like
// leap-seconds.list or posixrules.

package timedate

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Overridable in tests.
var (
	ZoneinfoDir   = "/usr/share/zoneinfo"
	LocaltimePath = "/etc/localtime"
	TimezoneFile  = "/etc/timezone"
)

// ListTimezones returns the sorted, deduplicated list of IANA zone
// names available on the host. Empty result with err=nil means the
// zone directory exists but is genuinely empty (should never happen
// on a real host, but the tests rely on it being non-fatal).
//
// As systemd's get_timezones it prefers tzdata.zi, which has the aliases
// too: zone1970.tab leaves out every zone that has had another's time
// since 1970, Europe/Amsterdam and Europe/Stockholm among them. UTC, in
// neither table, is always listed.
func ListTimezones() ([]string, error) {
	zones, err := listTimezones()
	if err != nil {
		return nil, err
	}
	if i := sort.SearchStrings(zones, "UTC"); i == len(zones) || zones[i] != "UTC" {
		zones = slices.Insert(zones, i, "UTC")
	}
	return zones, nil
}

func listTimezones() ([]string, error) {
	if zones, ok := readTzdataZi(filepath.Join(ZoneinfoDir, "tzdata.zi")); ok {
		return zones, nil
	}
	if zones, ok := readZoneTab(filepath.Join(ZoneinfoDir, "zone1970.tab")); ok {
		return zones, nil
	}
	if zones, ok := readZoneTab(filepath.Join(ZoneinfoDir, "zone.tab")); ok {
		return zones, nil
	}
	return walkZoneinfo(ZoneinfoDir)
}

// readTzdataZi reads the zones and links of tzdata.zi, zic's compact
// source: "Z NAME ..." and "L TARGET NAME", the keywords at any length.
// What is not installed is left out.
func readTzdataZi(path string) ([]string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	var zones []string
	s := bufio.NewScanner(f)
	for s.Scan() {
		fs := strings.Fields(s.Text())
		name := ""
		switch {
		case len(fs) >= 2 && (fs[0] == "Z" || fs[0] == "Zone"):
			name = fs[1]
		case len(fs) >= 3 && (fs[0] == "L" || fs[0] == "Link"):
			name = fs[2]
		}
		if name != "" && ValidateZone(name) == nil {
			zones = append(zones, name)
		}
	}
	if s.Err() != nil || len(zones) == 0 {
		return nil, false
	}
	sort.Strings(zones)
	return slices.Compact(zones), true
}

// readZoneTab parses zone1970.tab / zone.tab. Both files have the
// same field layout for the zone name (column 3), differing only in
// whether column 1 is a single country code (zone.tab) or a
// comma-separated list (zone1970.tab). Returns (nil, false) if the
// file cannot be opened.
func readZoneTab(path string) ([]string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	seen := map[string]struct{}{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		zone := fields[2]
		// Defense-in-depth: an entry whose zone name would let a
		// downstream filepath.Join escape the zoneinfo tree, or one
		// with an embedded NUL that would truncate at a filesystem
		// boundary, gets dropped at enumeration time. ValidateZone
		// catches this again at set-timezone time, but a corrupted
		// zone.tab shouldn't even surface such names to callers
		// listing timezones. Caught by FuzzReadZoneTab.
		if strings.HasPrefix(zone, "/") || strings.Contains(zone, "..") ||
			strings.ContainsRune(zone, '\x00') {
			continue
		}
		seen[zone] = struct{}{}
	}
	if s.Err() != nil {
		return nil, false
	}
	out := make([]string, 0, len(seen))
	for z := range seen {
		out = append(out, z)
	}
	sort.Strings(out)
	return out, true
}

// walkZoneinfo is the fallback path for hosts without a zone*.tab
// index. Recognizes real tzfile(5) archives by their magic and
// strips the leading directory prefix to produce IANA-style names
// (e.g. Europe/Bucharest).
func walkZoneinfo(root string) ([]string, error) {
	var zones []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, werr error) error {
		if werr != nil {
			return nil
		}
		if info.IsDir() {
			// Skip the "posix" and "right" mirrors — they duplicate
			// the top-level zones under alternate leap-second regimes.
			base := filepath.Base(path)
			if path != root && (base == "posix" || base == "right") {
				return filepath.SkipDir
			}
			return nil
		}
		if !isTZif(path) {
			return nil
		}
		name := strings.TrimPrefix(path, root+string(os.PathSeparator))
		zones = append(zones, name)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(zones)
	return zones, nil
}

// isTZif returns true when the first four bytes of the file are the
// tzfile(5) magic. Fast rejection for symlinks, docs, and metadata.
func isTZif(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var head [4]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return false
	}
	return bytes.Equal(head[:], []byte("TZif"))
}

// ValidateZone confirms that ZONE names a file under ZoneinfoDir with
// the tzfile magic. Rejects path-escape attempts (../..) and absolute
// paths so a hostile caller cannot symlink /etc/localtime out of the
// zoneinfo tree.
//
// The rules are systemd's verify_timezone: letters, digits, '-', '_', '+'
// and single slashes between them, so that a zone has one spelling and is
// safe in the shell files it is written to; and UTC is always valid, with
// no zone installed too.
func ValidateZone(name string) error {
	if name == "" {
		return errors.New("timezone is empty")
	}
	if name == "UTC" {
		return nil
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "//") {
		return fmt.Errorf("invalid timezone %q", name)
	}
	for _, c := range []byte(name) {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			c == '-' || c == '_' || c == '+' || c == '/') {
			return fmt.Errorf("invalid timezone %q", name)
		}
	}
	full := filepath.Join(ZoneinfoDir, name)
	fi, err := os.Stat(full)
	if err != nil {
		return fmt.Errorf("unknown timezone %q", name)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("timezone %q is not a regular file", name)
	}
	if !isTZif(full) {
		return fmt.Errorf("timezone %q is not a valid tzfile", name)
	}
	return nil
}

// CurrentZone returns the IANA zone name for the running system,
// derived from /etc/localtime's symlink target. Without the link it is
// UTC, as glibc and systemd take it. Empty string when it is not a
// symlink or points outside the zoneinfo tree.
func CurrentZone() string {
	target, err := os.Readlink(LocaltimePath)
	if errors.Is(err, os.ErrNotExist) {
		return "UTC"
	}
	if err != nil {
		return ""
	}
	// The link may be absolute or relative to /etc.
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(LocaltimePath), target)
	}
	target = filepath.Clean(target)
	prefix := filepath.Clean(ZoneinfoDir) + string(os.PathSeparator)
	if !strings.HasPrefix(target, prefix) {
		return ""
	}
	return strings.TrimPrefix(target, prefix)
}
