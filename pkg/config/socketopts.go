package config

import (
	"fmt"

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
