package config

import (
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunlightlinux/slinit/pkg/bpfiface"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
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
	case "socket-pass-credentials", "socket-pass-security", "socket-pass-packet-info", "socket-keepalive",
		"socket-non-blocking", "socket-free-bind", "socket-transparent", "socket-broadcast", "socket-no-delay",
		"socket-pass-pidfd", "socket-accept-file-descriptors":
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
		case "socket-non-blocking":
			o.NonBlocking = b
		case "socket-free-bind":
			o.FreeBind = b
		case "socket-transparent":
			o.Transparent = b
		case "socket-broadcast":
			o.Broadcast = b
		case "socket-no-delay":
			o.NoDelay = b
		case "socket-pass-pidfd":
			o.PassPIDFD = b
		case "socket-accept-file-descriptors":
			o.RefuseFDs = !b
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
	case "socket-directory-mode":
		m, err := parseDirMode(setting, value)
		if err != nil {
			return err
		}
		if *m == 0 {
			return fmt.Errorf("socket-directory-mode: a directory of mode 000 is of no use")
		}
		perListenerSetting(&o.DirectoryModes, op, *m)
	case "socket-priority":
		n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 31)
		if err != nil {
			return fmt.Errorf("socket-priority: want a number from 0 to %d, not %q", math.MaxInt32, value)
		}
		o.Priority = int64(n) + 1
	case "socket-bind-to-device":
		v := strings.TrimSpace(expandEnvVars(value, serviceArg))
		if v != "" {
			if err := bpfiface.ValidName(v); err != nil {
				return fmt.Errorf("socket-bind-to-device: %w", err)
			}
		}
		o.BindToDevice = v
	case "socket-keepalive-time", "socket-keepalive-interval", "socket-defer-accept":
		// The kernel counts them in seconds, up to 32767 for the
		// keepalive ones (MAX_TCP_KEEPIDLE, MAX_TCP_KEEPINTVL).
		d, err := parseDuration(value)
		if err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
		if d%time.Second != 0 || d < 0 || d > 32767*time.Second {
			return fmt.Errorf("%s: want whole seconds, at most 32767, not %q", setting, value)
		}
		n := int(d / time.Second)
		switch setting {
		case "socket-keepalive-time":
			o.KeepAliveTime = n
		case "socket-keepalive-interval":
			o.KeepAliveInterval = n
		default:
			o.DeferAccept = n
		}
	case "socket-keepalive-probes":
		n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 31)
		if err != nil || n > 127 { // MAX_TCP_KEEPCNT
			return fmt.Errorf("socket-keepalive-probes: want a number from 0 to 127, not %q", value)
		}
		o.KeepAliveProbes = int(n)
	case "socket-ip-tos":
		n, err := parseIPTOS(value)
		if err != nil {
			return fmt.Errorf("socket-ip-tos: %w", err)
		}
		o.IPTOS = n + 1
	case "socket-ip-ttl":
		n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 31)
		if err != nil || n < 1 || n > 255 {
			return fmt.Errorf("socket-ip-ttl: want a number from 1 to 255, not %q", value)
		}
		o.IPTTL = int(n) + 1
	case "socket-mark":
		// A firewall mark is as often written in hexadecimal.
		n, ok := service.SystemdAtou(strings.TrimSpace(value))
		if !ok || n > math.MaxInt32 {
			return fmt.Errorf("socket-mark: want a number from 0 to %d (0x... for hexadecimal), not %q", math.MaxInt32, value)
		}
		o.Mark = int64(n) + 1
	case "socket-tcp-congestion":
		v := strings.TrimSpace(value)
		if v != "" && !validCongestionName(v) {
			return fmt.Errorf("socket-tcp-congestion: %q is no name of an algorithm", v)
		}
		o.TCPCongestion = v
	case "socket-pipe-size":
		n, err := parseByteSize(value)
		if err != nil || n > math.MaxInt32 {
			return fmt.Errorf("socket-pipe-size: want a size of at most %d bytes, not %q", math.MaxInt32, value)
		}
		o.PipeSize = n
	case "socket-timestamping":
		switch v := strings.TrimSpace(value); v {
		case "off":
			o.Timestamping = ""
		case "us", "ns":
			o.Timestamping = v
		default:
			return fmt.Errorf("socket-timestamping: want off, us or ns, not %q", value)
		}
	case "socket-symlinks":
		// Space-separated absolute paths, as systemd's Symlinks=, each
		// with the socket it is for (=/PATH) if there are several; `=`
		// replaces the list (empty clears it), `+=` adds.
		var links []string
		for _, l := range strings.Fields(expandEnvVars(value, serviceArg)) {
			if !filepath.IsAbs(l) {
				return fmt.Errorf("socket-symlinks: %q is not an absolute path", l)
			}
			link, target := service.CutSocketSymlink(l)
			if link = filepath.Clean(link); target != "" {
				// Not cleaned: it is a socket-listen as it is written.
				link += "=" + target
			}
			links = append(links, link)
		}
		if op == OpPlusEqual {
			o.Symlinks = append(o.Symlinks, links...)
		} else {
			o.Symlinks = links
		}
	case "socket-pre-start-command", "socket-post-start-command", "socket-post-stop-command":
		cmd := map[string]*[]string{"socket-pre-start-command": &o.PreStart,
			"socket-post-start-command": &o.PostStart, "socket-post-stop-command": &o.PostStop}[setting]
		// A "+" changes nothing: they run as slinit whatever run-as says.
		var priv bool
		return setPrivilegedCommand(cmd, &priv, setting, value, op, serviceArg)
	case "socket-set-environment":
		// NAME=VALUE words; `=` replaces the list (empty clears it),
		// `+=` adds. A value cannot hold a space.
		var set []string
		for _, w := range strings.Fields(expandEnvVars(value, serviceArg)) {
			k, v, ok := strings.Cut(w, "=")
			if !ok || !isEnvName(k) || !service.ValidEnvAssignment(k, v) {
				return fmt.Errorf("socket-set-environment: %q is no NAME=VALUE assignment", w)
			}
			set = append(set, w)
		}
		if op == OpPlusEqual {
			o.SetEnvironment = append(o.SetEnvironment, set...)
		} else {
			o.SetEnvironment = set
		}
	case "socket-max-connections", "socket-max-connections-per-source":
		// slinit-inetd's caps under socket-accept. The total must be
		// at least 1, as systemd's MaxConnections=; 0 per source means
		// no per-source cap, as systemd's MaxConnectionsPerSource=.
		least := uint64(0)
		if setting == "socket-max-connections" {
			least = 1
		}
		n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 31)
		if err != nil || n < least {
			return fmt.Errorf("%s: want a number from %d to %d, not %q", setting, least, math.MaxInt32, value)
		}
		if setting == "socket-max-connections" {
			o.MaxConnections = int(n)
		} else {
			o.MaxConnectionsPerSource = int(n)
		}
	case "socket-accept-fds":
		// Where slinit-inetd puts each connection: on stdio (inetd
		// nowait, the default, and systemd's Accept=yes with a stream
		// on the socket, which then passes no LISTEN_FDS), or as fd 3
		// with LISTEN_FDS=1 (systemd's Accept=yes otherwise).
		switch v := strings.TrimSpace(value); v {
		case "stdio", "listen-fds":
			o.AcceptFDs = v
		default:
			return fmt.Errorf("socket-accept-fds: want stdio or listen-fds, not %q", value)
		}
	default:
		return fmt.Errorf("unknown socket option %q", setting)
	}
	return nil
}

// ipTOSNames are the names systemd's IPTOS= takes (ip_tos_table).
var ipTOSNames = map[string]int{"low-delay": 0x10, "throughput": 0x08, "reliability": 0x04, "low-cost": 0x02}

// parseIPTOS reads a type of service: a name, or a number up to 255.
func parseIPTOS(v string) (int, error) {
	v = strings.TrimSpace(v)
	if n, ok := ipTOSNames[v]; ok {
		return n, nil
	}
	n, ok := service.SystemdAtou(v)
	if !ok || n > 255 {
		return 0, fmt.Errorf("want low-delay, throughput, reliability, low-cost or a number from 0 to 255, not %q", v)
	}
	return int(n), nil
}

// validCongestionName reports whether v can be the name of a congestion
// control algorithm, less than TCP_CA_NAME_MAX (16) long.
func validCongestionName(v string) bool {
	return v != "" && len(v) < 16 && !strings.ContainsFunc(v, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-')
	})
}

// defaultSocketMode is socket-permissions' default.
const defaultSocketMode = 0o600

// perListenerSetting puts v in list, the values of a setting that takes one
// for every socket-listen (=) or, with +=, one per socket-listen, in order.
func perListenerSetting[T any](list *[]T, op OperatorType, v T) {
	if op != OpPlusEqual {
		*list = nil
	}
	*list = append(*list, v)
}

// listenerValue is listener i's value in such a list, none where the setting
// is not given.
func listenerValue[T any](list []T, i int, none T) T {
	switch {
	case len(list) == 1:
		return list[0]
	case i < len(list):
		return list[i]
	}
	return none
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
	for _, l := range []struct {
		setting string
		n       int
	}{
		{"socket-permissions", len(o.Modes)}, {"socket-uid", len(o.UIDs)},
		{"socket-gid", len(o.GIDs)}, {"socket-directory-mode", len(o.DirectoryModes)},
	} {
		if l.n > 1 && l.n != len(desc.SocketPaths) {
			return fmt.Errorf("%s gives %d values for %d socket-listen entries: "+
				"give one for all of them, or one per socket-listen", l.setting, l.n, len(desc.SocketPaths))
		}
	}
	bare := false // a link that does not name its socket
	for _, l := range o.Symlinks {
		link, target := service.CutSocketSymlink(l)
		if target == "" {
			bare = true
		} else if !slices.ContainsFunc(desc.SocketPaths, func(p string) bool { return service.SymlinkTarget(p) == target }) {
			return fmt.Errorf("socket-symlinks: %s is to point to %s, which is no Unix socket or FIFO of socket-listen", link, target)
		}
	}
	if bare {
		// The symlinks point at the service's one node in the file
		// system, a Unix socket or a FIFO, so there has to be exactly
		// one, as systemd's socket_find_symlink_target has it; systemd
		// refuses the unit otherwise (socket_verify). One Unix stream
		// socket path beside other nodes loaded when only such paths
		// counted, and links to that path as it did, with a warning.
		target, n, oldShape := service.SymlinkTargetOf(desc.SocketPaths)
		switch {
		case oldShape:
			// What is left out is the other nodes as link targets;
			// the warning names them.
			if OnIgnoredSetting != nil {
				var others []string
				for _, p := range desc.SocketPaths {
					if service.SymlinkTarget(p) != "" && p != target {
						others = append(others, p)
					}
				}
				OnIgnoredSetting(desc.Name, "socket-listen", strings.Join(others, " "), fmt.Sprintf(
					"as a target of socket-symlinks, which point at the Unix stream socket %s as before, "+
						"one of %d Unix sockets and FIFOs; systemd refuses a unit whose Symlinks= has more "+
						"than one node to point to, so keep one, or move the others to another service", target, n))
			}
		case target == "":
			return fmt.Errorf("socket-symlinks needs exactly one Unix socket or FIFO socket-listen to point to, not %d "+
				"(LINK=/PATH names the socket of one link)", n)
		}
	}
	if len(o.SetEnvironment) > 0 && (len(desc.SocketPaths) == 0 || desc.SocketAccept) {
		// Made when slinit opens the service's sockets; under
		// socket-accept slinit-inetd opens them, and without one
		// nothing is opened at all.
		return fmt.Errorf("socket-set-environment needs a socket-listen that slinit opens (not socket-accept)")
	}
	if (len(o.PreStart) > 0 || len(o.PostStart) > 0 || len(o.PostStop) > 0) &&
		(len(desc.SocketPaths) == 0 || desc.SocketAccept) {
		return fmt.Errorf("socket-pre-start-command, socket-post-start-command and socket-post-stop-command " +
			"need a socket-listen that slinit opens (not socket-accept)")
	}
	if (o.MaxConnections > 0 || o.MaxConnectionsPerSource > 0) && !desc.SocketAccept {
		// Without socket-accept the service accepts for itself and
		// slinit counts nothing: the cap could never apply.
		return fmt.Errorf("socket-max-connections and socket-max-connections-per-source " +
			"need socket-accept (a service handed its listener accepts for itself)")
	}
	if o.NonBlocking && desc.SocketAccept {
		return fmt.Errorf("socket-non-blocking cannot be used with socket-accept (the service gets connections, not listeners)")
	}
	if o.AcceptFDs != "" && !desc.SocketAccept {
		return fmt.Errorf("socket-accept-fds needs socket-accept (without it the service gets its listeners, not connections)")
	}
	return nil
}
