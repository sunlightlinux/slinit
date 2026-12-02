package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// applySocketOption parses the socket-* options that shape each
// listener rather than say which listeners there are: the systemd
// [Socket] settings that have a native form. They land in
// desc.SocketOpts, which the loader hands the record whole.
func applySocketOption(desc *ServiceDescription, setting, value string, op OperatorType, serviceArg *string) error {
	o := &desc.SocketOpts
	switch setting {
	case "socket-fdname":
		// The name of the listeners in LISTEN_FDNAMES. One value names
		// every socket-listen; with += there is one per socket-listen,
		// in order. An empty `=` clears the list, as an empty
		// FileDescriptorName= does in systemd.
		name := expandEnvVars(value, serviceArg)
		if name == "" && op != OpPlusEqual {
			o.FDNames = nil
			return nil
		}
		if !process.ValidFDName(name) {
			return fmt.Errorf("socket-fdname: %q is not a valid descriptor name "+
				"(1 to 255 printable ASCII characters, no ':')", name)
		}
		if op == OpPlusEqual {
			o.FDNames = append(o.FDNames, name)
		} else {
			o.FDNames = []string{name}
		}
	case "socket-pass-credentials", "socket-pass-security", "socket-pass-packet-info", "socket-keepalive":
		b, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
		switch setting {
		case "socket-pass-credentials":
			o.PassCredentials = b
		case "socket-pass-security":
			o.PassSecurity = b
		case "socket-pass-packet-info":
			o.PassPacketInfo = b
		default:
			o.KeepAlive = b
		}
	case "socket-receive-buffer", "socket-send-buffer":
		// systemd's size syntax: bytes, or K, M, G with base 1024. 0
		// leaves the kernel's default. setsockopt takes an int, so
		// anything past INT_MAX is refused here, as systemd refuses it
		// when it applies the option.
		n, err := parseByteSize(value)
		if err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
		if n > math.MaxInt32 {
			return fmt.Errorf("%s: %d bytes is more than a socket buffer can be (%d)", setting, n, math.MaxInt32)
		}
		if setting == "socket-receive-buffer" {
			o.ReceiveBuffer = n
		} else {
			o.SendBuffer = n
		}
	case "socket-backlog":
		n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 31)
		if err != nil || n == 0 {
			return fmt.Errorf("socket-backlog: want a number from 1 to %d, not %q", math.MaxInt32, value)
		}
		o.Backlog = int(n)
	default:
		return fmt.Errorf("unknown socket option %q", setting)
	}
	return nil
}

// validateSocketOptions checks the socket options against the
// listeners they apply to, once the whole description is read.
func validateSocketOptions(desc *ServiceDescription) error {
	o := &desc.SocketOpts
	if n := len(o.FDNames); n > 0 {
		if len(desc.SocketPaths) == 0 {
			return fmt.Errorf("socket-fdname requires a socket-listen")
		}
		if n != 1 && n != len(desc.SocketPaths) {
			return fmt.Errorf("socket-fdname gives %d names for %d socket-listen entries: "+
				"give one name for all of them, or one per socket-listen", n, len(desc.SocketPaths))
		}
	}
	return nil
}
