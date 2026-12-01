package config

import (
	"fmt"
	"math"
	"math/big"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

var majMinRE = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9]+:[0-9]+$`) })

// The per-device io settings, systemd's IO*Max=, IODeviceWeight= and
// IODeviceLatencyTargetSec=: "DEVICE VALUE", DEVICE a path (a block
// device node, or any file on the file system to limit) or MAJ:MIN,
// resolved when the service starts (process/iodevice.go).

// ioDeviceSettings maps the native settings to systemd's directive and
// the cgroup file and key they write.
var ioDeviceSettings = map[string]struct {
	systemd, file, key string
}{
	"cgroup-io-read-bandwidth-max":    {"IOReadBandwidthMax", "io.max", "rbps"},
	"cgroup-io-write-bandwidth-max":   {"IOWriteBandwidthMax", "io.max", "wbps"},
	"cgroup-io-read-iops-max":         {"IOReadIOPSMax", "io.max", "riops"},
	"cgroup-io-write-iops-max":        {"IOWriteIOPSMax", "io.max", "wiops"},
	"cgroup-io-device-weight":         {"IODeviceWeight", "io.weight", ""},
	"cgroup-io-device-latency-target": {"IODeviceLatencyTargetSec", "io.latency", "target"},
}

// parseIODeviceSetting turns one value of setting into its cgroup line.
func parseIODeviceSetting(setting, value string) (CgroupSetting, error) {
	spec := ioDeviceSettings[setting]
	f := strings.Fields(value)
	if len(f) != 2 {
		return CgroupSetting{}, fmt.Errorf("%s: want DEVICE VALUE, got %q", setting, value)
	}
	dev, v := f[0], f[1]
	if !majMinRE().MatchString(dev) && (!filepath.IsAbs(dev) || strings.Contains("/"+dev+"/", "/../")) {
		return CgroupSetting{}, fmt.Errorf("%s: %q is neither an absolute path nor MAJ:MIN", setting, dev)
	}
	var line string
	switch spec.file {
	case "io.max":
		n, err := parseIOAmount(v)
		if err != nil {
			return CgroupSetting{}, fmt.Errorf("%s: %w", setting, err)
		}
		line = spec.key + "=" + n
	case "io.weight":
		w, err := strconv.ParseUint(v, 10, 64)
		if err != nil || w < 1 || w > 10000 {
			return CgroupSetting{}, fmt.Errorf("%s: weight %q is not 1..10000", setting, v)
		}
		line = strconv.FormatUint(w, 10)
	case "io.latency":
		if v == "infinity" {
			line = "target=max" // as systemd writes it
			break
		}
		us, ok := sdTimespanUsec(v)
		if !ok {
			return CgroupSetting{}, fmt.Errorf("%s: %q is not a time span", setting, v)
		}
		line = "target=" + strconv.FormatUint(us, 10)
	}
	return CgroupSetting{File: spec.file, Value: line, Device: dev}, nil
}

// parseIOAmount is systemd's parse_size with base 1000 for the io
// limits — "10M" is ten million, "1.5G" one and a half billion, "512B"
// bytes — or "infinity", io.max's "max".
func parseIOAmount(v string) (string, error) {
	if v == "infinity" {
		return "max", nil
	}
	bad := fmt.Errorf("%q is not a positive amount (K, M, G, T, P, E: powers of 1000; B: bytes) or infinity", v)
	// One suffix, as systemd's parse_size takes it: B, or K..E (so not
	// "10MB"), or none.
	num, mult := v, uint64(1)
	if strings.HasSuffix(num, "B") {
		num = num[:len(num)-1]
	} else if num != "" {
		if i := strings.IndexByte("KMGTPE", num[len(num)-1]); i >= 0 {
			mult = uint64(math.Pow(1000, float64(1+i)))
			num = num[:len(num)-1]
		}
	}
	whole, frac, hasFrac := strings.Cut(num, ".")
	if hasFrac && frac == "" {
		return "", bad
	}
	// Exact arithmetic: an 18-digit fraction times 10^18 overflows
	// uint64 before the division that brings it back.
	r, ok := new(big.Rat).SetString(whole + "." + frac + "0")
	if !ok || r.Sign() < 0 || strings.ContainsAny(whole+frac, "+-eE/") || whole == "" {
		return "", bad
	}
	r.Mul(r, new(big.Rat).SetInt(new(big.Int).SetUint64(mult)))
	n := new(big.Int).Quo(r.Num(), r.Denom())
	if !n.IsUint64() || n.Sign() == 0 {
		return "", bad
	}
	total := n.Uint64()
	return strconv.FormatUint(total, 10), nil
}
