package config

import (
	"fmt"
	"unicode/utf8"
)

// MaxDepDepth limits the depth of the dependency tree to prevent stack
// exhaustion from deeply recursive service references (e.g. svc@1 -> svc@2 -> ...).
const MaxDepDepth = 32

// MaxServiceNameLen is the maximum length of a service name. The control
// protocol encodes name lengths as uint16, so anything longer would overflow
// the wire format. dinit-parity 1e56a23.
const MaxServiceNameLen = 65535

// MaxCPUNumber caps the largest CPU index accepted by ParseCPUAffinity.
// Linux CPU_SETSIZE defaults to 1024; kernels compiled with
// CONFIG_NR_CPUS go up to ~8192; no realistic hardware exceeds a few
// thousand CPUs. Cap at 65535 as a defense-in-depth against a
// pathological `cpu-affinity = 0-4294967294` config that would spin
// the loader allocating multi-GB slices. Caught by FuzzParseCPUAffinity.
const MaxCPUNumber = 65535

// ValidateServiceName checks that a service name is well-formed.
// Rules (matching dinit):
//   - Must not be empty
//   - Must not exceed MaxServiceNameLen (uint16)
//   - Must not start with '.' or '@'
//   - Characters before '@' must be alphanumeric, '.', '_', '-', or UTF-8 >= 128
func ValidateServiceName(name string) error {
	if name == "" {
		return fmt.Errorf("service name is empty")
	}
	if len(name) > MaxServiceNameLen {
		return fmt.Errorf("service name is too long")
	}
	if name[0] == '.' {
		return fmt.Errorf("service name must not start with '.'")
	}
	if name[0] == '@' {
		return fmt.Errorf("service name must not start with '@'")
	}

	for i := 0; i < len(name); {
		r, size := utf8.DecodeRuneInString(name[i:])
		if r == '@' {
			break // anything after '@' is allowed (service argument)
		}
		if r >= 128 {
			// UTF-8 multi-byte characters are allowed
			i += size
			continue
		}
		ch := name[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') ||
			ch == '.' || ch == '_' || ch == '-' || ch == '/' {
			i++
			continue
		}
		if ch == '\\' && isUnitEscape(name[i:]) && mountUnitSuffix(name) != "" {
			// mnt-my\x2ddisk.mount: a systemd unit's name for a path
			// with a character of its own, "-" for one.
			i += 4
			continue
		}
		return fmt.Errorf("service name contains invalid character: %q", string(ch))
	}

	return nil
}

// isUnitEscape reports a \xHH at the start of s, as systemd-escape writes.
func isUnitEscape(s string) bool {
	hex := func(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' }
	return len(s) >= 4 && s[1] == 'x' && hex(s[2]) && hex(s[3])
}
