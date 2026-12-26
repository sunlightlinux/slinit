package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/safepath"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// SocketOptions are the per-listener options of a service's
// socket-listen sockets: the native forms of systemd [Socket] settings.
// The zero value changes nothing, so a service that uses none of them
// opens and passes its sockets exactly as before.
type SocketOptions struct {
	// FDNames names the listeners in LISTEN_FDNAMES (socket-fdname):
	// one name for all of them, or one per socket-listen, in order.
	FDNames []string

	// Modes, UIDs, GIDs and DirectoryModes are what socket-permissions,
	// socket-uid, socket-gid and socket-directory-mode give: one value for
	// every listener, or one per socket-listen, in order. Empty, the
	// record's (SetSocketDetails), and 0755 for the directories. An id of
	// -1 leaves the owner alone.
	Modes          []uint32
	UIDs, GIDs     []int
	DirectoryModes []uint32

	// PassCredentials, PassSecurity and PassPacketInfo turn on
	// SO_PASSCRED, SO_PASSSEC and IP_PKTINFO / IPV6_RECVPKTINFO /
	// NETLINK_PKTINFO.
	PassCredentials bool
	PassSecurity    bool
	PassPacketInfo  bool
	// KeepAlive sets SO_KEEPALIVE, which accepted connections inherit.
	KeepAlive bool
	// ReceiveBuffer and SendBuffer are SO_RCVBUF / SO_SNDBUF in bytes;
	// 0 leaves the kernel's default.
	ReceiveBuffer int64
	SendBuffer    int64
	// Backlog is the listen(2) backlog of stream and seqpacket listeners; 0 leaves
	// the default, the kernel's somaxconn (systemd's SOMAXCONN, which
	// the kernel caps at somaxconn too).
	Backlog int
	// Priority is SO_PRIORITY plus one; 0 leaves the kernel's default.
	Priority int64
	// Timestamping is "us" (SO_TIMESTAMP) or "ns" (SO_TIMESTAMPNS); "" is off.
	Timestamping string
	// FreeBind, Transparent and BindToDevice are set before the bind of a
	// TCP or UDP listener: IP_FREEBIND, IP_TRANSPARENT (or the IPv6 forms)
	// and SO_BINDTODEVICE. Without the interface BindToDevice names the
	// socket is not opened: it would listen on every one.
	FreeBind     bool
	Transparent  bool
	BindToDevice string
	// Broadcast is SO_BROADCAST, NoDelay TCP_NODELAY and PassPIDFD
	// SO_PASSPIDFD; RefuseFDs turns SO_PASSRIGHTS off, so that a Unix
	// socket takes no descriptors.
	Broadcast bool
	NoDelay   bool
	PassPIDFD bool
	RefuseFDs bool
	// KeepAliveTime, KeepAliveInterval and DeferAccept are TCP_KEEPIDLE,
	// TCP_KEEPINTVL and TCP_DEFER_ACCEPT in seconds, KeepAliveProbes is
	// TCP_KEEPCNT; 0 leaves the kernel's default.
	KeepAliveTime     int
	KeepAliveInterval int
	KeepAliveProbes   int
	DeferAccept       int
	// IPTOS, IPTTL and Mark are IP_TOS, IP_TTL / IPV6_UNICAST_HOPS and
	// SO_MARK plus one; 0 leaves the kernel's default.
	IPTOS int
	IPTTL int
	Mark  int64
	// TCPCongestion names the congestion control algorithm of the TCP
	// listeners; "" leaves the kernel's default.
	TCPCongestion string
	// PipeSize is the size of the FIFOs' buffer in bytes; 0 leaves the
	// kernel's default.
	PipeSize int64
	// NonBlocking passes the listeners with O_NONBLOCK set.
	NonBlocking bool
	// Symlinks are made to the service's Unix socket once it is bound
	// and removed when it is closed (socket-symlinks). The loader
	// guarantees one Unix socket-listen to point them at, or one that
	// the entry names, LINK=TARGET (CutSocketSymlink).
	Symlinks []string
	// MaxConnections and MaxConnectionsPerSource cap the connections
	// slinit-inetd serves at once under socket-accept, in all and per
	// remote address; 0 keeps its defaults (64, no per-source cap).
	MaxConnections          int
	MaxConnectionsPerSource int
	// AcceptFDs is where slinit-inetd puts each connection under
	// socket-accept: "stdio" (or empty) or "listen-fds".
	AcceptFDs string
	// SetEnvironment are NAME=VALUE assignments made in the manager's
	// environment (as slinitctl setenv-global) once the sockets are open
	// (socket-set-environment): what a .socket unit's
	// ExecStartPost=systemctl --user set-environment does, so the
	// services started after it find the socket (DBUS_SESSION_BUS_ADDRESS,
	// SSH_AUTH_SOCK).
	SetEnvironment []string
	// PreStart, PostStart and PostStop are commands slinit runs as itself
	// before the sockets are opened, after that, and after they are closed
	// (socket-pre-start-command and so on; sockethook.go).
	PreStart, PostStart, PostStop []string
}

// SetSocketOptions sets the per-listener socket options.
func (sr *ServiceRecord) SetSocketOptions(o SocketOptions) { sr.socketOpts = o }

// SocketOptions returns the per-listener socket options.
func (sr *ServiceRecord) SocketOptions() SocketOptions { return sr.socketOpts }

// applySocketParams hands the options the child's start needs to the
// exec parameters.
func (o *SocketOptions) applySocketParams(params *process.ExecParams) {
	params.SocketFDNames = o.FDNames
	params.SocketMaxConnections = o.MaxConnections
	params.SocketMaxPerSource = o.MaxConnectionsPerSource
	params.SocketAcceptFDs = o.AcceptFDs
}

// socketOptionError is one option the kernel refused on one listener.
type socketOptionError struct {
	option string
	err    error
}

// quiet reports whether the refusal is one systemd logs only at debug
// level: the option is not supported for this kind of socket, or the
// manager lacks the privilege (SO_RCVBUFFORCE in a user instance).
func (e socketOptionError) quiet() bool {
	return errors.Is(e.err, unix.ENOPROTOOPT) || errors.Is(e.err, unix.EOPNOTSUPP) ||
		errors.Is(e.err, unix.EAFNOSUPPORT) || errors.Is(e.err, unix.EPERM) ||
		errors.Is(e.err, unix.EACCES)
}

// apply sets the options on a listener that is bound and, for a stream
// socket, listening. As in systemd's socket_apply_socket_options, an
// option the kernel refuses does not fail the socket: the service still
// starts, and each refusal is returned for the caller to report.
func (o *SocketOptions) apply(fd int) []socketOptionError {
	var errs []socketOptionError
	set := func(name string, level, opt, val int) {
		if err := unix.SetsockoptInt(fd, level, opt, val); err != nil {
			errs = append(errs, socketOptionError{name, err})
		}
	}
	if o.KeepAlive {
		set("SO_KEEPALIVE", unix.SOL_SOCKET, unix.SO_KEEPALIVE, 1)
	}
	if o.KeepAliveTime > 0 {
		set("TCP_KEEPIDLE", unix.SOL_TCP, unix.TCP_KEEPIDLE, o.KeepAliveTime)
	}
	if o.KeepAliveInterval > 0 {
		set("TCP_KEEPINTVL", unix.SOL_TCP, unix.TCP_KEEPINTVL, o.KeepAliveInterval)
	}
	if o.KeepAliveProbes > 0 {
		set("TCP_KEEPCNT", unix.SOL_TCP, unix.TCP_KEEPCNT, o.KeepAliveProbes)
	}
	if o.DeferAccept > 0 {
		set("TCP_DEFER_ACCEPT", unix.SOL_TCP, unix.TCP_DEFER_ACCEPT, o.DeferAccept)
	}
	if o.NoDelay {
		set("TCP_NODELAY", unix.SOL_TCP, unix.TCP_NODELAY, 1)
	}
	if o.Broadcast {
		set("SO_BROADCAST", unix.SOL_SOCKET, unix.SO_BROADCAST, 1)
	}
	if o.PassCredentials {
		set("SO_PASSCRED", unix.SOL_SOCKET, unix.SO_PASSCRED, 1)
	}
	if o.PassPIDFD {
		set("SO_PASSPIDFD", unix.SOL_SOCKET, unix.SO_PASSPIDFD, 1)
	}
	if o.RefuseFDs {
		set("SO_PASSRIGHTS", unix.SOL_SOCKET, unix.SO_PASSRIGHTS, 0)
	}
	if o.PassSecurity {
		set("SO_PASSSEC", unix.SOL_SOCKET, unix.SO_PASSSEC, 1)
	}
	if o.PassPacketInfo {
		family, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_DOMAIN)
		switch {
		case err != nil:
			errs = append(errs, socketOptionError{"packet info", err})
		case family == unix.AF_INET:
			set("IP_PKTINFO", unix.IPPROTO_IP, unix.IP_PKTINFO, 1)
		case family == unix.AF_INET6:
			set("IPV6_RECVPKTINFO", unix.IPPROTO_IPV6, unix.IPV6_RECVPKTINFO, 1)
		case family == unix.AF_NETLINK:
			set("NETLINK_PKTINFO", unix.SOL_NETLINK, unix.NETLINK_PKTINFO, 1)
		default:
			errs = append(errs, socketOptionError{"packet info", unix.EAFNOSUPPORT})
		}
	}
	switch o.Timestamping {
	case "us":
		set("timestamping", unix.SOL_SOCKET, unix.SO_TIMESTAMP, 1)
	case "ns":
		set("timestamping", unix.SOL_SOCKET, unix.SO_TIMESTAMPNS, 1)
	}
	if o.Priority > 0 {
		set("SO_PRIORITY", unix.SOL_SOCKET, unix.SO_PRIORITY, int(o.Priority-1))
	}
	if o.Mark > 0 {
		set("SO_MARK", unix.SOL_SOCKET, unix.SO_MARK, int(o.Mark-1))
	}
	if o.IPTOS > 0 {
		set("IP_TOS", unix.IPPROTO_IP, unix.IP_TOS, o.IPTOS-1)
	}
	if o.IPTTL > 0 {
		if err := setIPOption(fd, unix.IP_TTL, unix.IPV6_UNICAST_HOPS, o.IPTTL-1); err != nil {
			errs = append(errs, socketOptionError{"IP_TTL/IPV6_UNICAST_HOPS", err})
		}
	}
	if o.TCPCongestion != "" {
		if err := unix.SetsockoptString(fd, unix.SOL_TCP, unix.TCP_CONGESTION, o.TCPCongestion); err != nil {
			errs = append(errs, socketOptionError{"TCP_CONGESTION", err})
		}
	}
	if o.ReceiveBuffer > 0 {
		if err := setSocketBuffer(fd, unix.SO_RCVBUF, unix.SO_RCVBUFFORCE, o.ReceiveBuffer); err != nil {
			errs = append(errs, socketOptionError{"SO_RCVBUF/SO_RCVBUFFORCE", err})
		}
	}
	if o.SendBuffer > 0 {
		if err := setSocketBuffer(fd, unix.SO_SNDBUF, unix.SO_SNDBUFFORCE, o.SendBuffer); err != nil {
			errs = append(errs, socketOptionError{"SO_SNDBUF/SO_SNDBUFFORCE", err})
		}
	}
	if o.Backlog > 0 {
		// listen(2) again on a listening socket only changes its
		// backlog, on TCP and Unix stream sockets alike; Go's listener
		// has already listened with somaxconn. A datagram socket has
		// no backlog, and is left alone rather than reported.
		if typ, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE); err == nil && (typ == unix.SOCK_STREAM || typ == unix.SOCK_SEQPACKET) {
			if err := unix.Listen(fd, o.Backlog); err != nil {
				errs = append(errs, socketOptionError{"backlog", err})
			}
		}
	}
	return errs
}

// setIPOption sets an option that IPv4 and IPv6 sockets have under a name
// of their own each.
func setIPOption(fd, v4, v6, val int) error {
	family, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_DOMAIN)
	switch {
	case err != nil:
		return err
	case family == unix.AF_INET:
		return unix.SetsockoptInt(fd, unix.IPPROTO_IP, v4, val)
	case family == unix.AF_INET6:
		return unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, v6, val)
	}
	return unix.EAFNOSUPPORT
}

// beforeBind sets the options a TCP or UDP socket takes before its bind.
// The error is one that keeps it closed; what the kernel refuses otherwise
// is returned as from apply, as systemd's socket_address_listen has it.
func (o *SocketOptions) beforeBind(fd int, reusePort bool) (refused []socketOptionError, err error) {
	if o.BindToDevice != "" {
		if err := unix.BindToDevice(fd, o.BindToDevice); err != nil {
			return nil, fmt.Errorf("socket-bind-to-device %s: %w", o.BindToDevice, err)
		}
	}
	if reusePort {
		if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEPORT, 1); err != nil {
			return nil, err
		}
	}
	if o.FreeBind {
		if err := setIPOption(fd, unix.IP_FREEBIND, unix.IPV6_FREEBIND, 1); err != nil {
			refused = append(refused, socketOptionError{"IP_FREEBIND/IPV6_FREEBIND", err})
		}
	}
	if o.Transparent {
		if err := setIPOption(fd, unix.IP_TRANSPARENT, unix.IPV6_TRANSPARENT, 1); err != nil {
			refused = append(refused, socketOptionError{"IP_TRANSPARENT/IPV6_TRANSPARENT", err})
		}
	}
	return refused, nil
}

// listenerAttrs are what one listener's file in the file system gets.
type listenerAttrs struct {
	mode     uint32
	modeSet  bool // false leaves the mode bind(2) or mknod(2) gave it
	uid, gid int  // -1 leaves it alone
	dirMode  uint32
}

// perListener is listener i's value in list: the only one, which is every
// listener's, or the one at its place.
func perListener[T any](list []T, i int, none T) T {
	switch {
	case len(list) == 1:
		return list[0]
	case i >= 0 && i < len(list):
		return list[i]
	}
	return none
}

// listenerAttrs returns the attributes of listener i.
func (sr *ServiceRecord) listenerAttrs(i int) listenerAttrs {
	o := &sr.socketOpts
	mode := perListener(o.Modes, i, uint32(sr.socketPerms))
	return listenerAttrs{
		mode:    mode & 0o7777,
		modeSet: mode != 0, // 0 has always left it as the umask made it
		uid:     max(perListener(o.UIDs, i, sr.socketUID), -1),
		gid:     max(perListener(o.GIDs, i, sr.socketGID), -1),
		dirMode: perListener(o.DirectoryModes, i, 0o755),
	}
}

// attrsNow returns the attributes to open again the listener opened at path
// with a: those the configuration gives that path by now, as a reload may
// have changed them, or a when it no longer lists the path.
func (s *ProcessService) attrsNow(path string, a listenerAttrs) listenerAttrs {
	if i := slices.Index(s.listenPaths(), path); i >= 0 {
		return s.listenerAttrs(i)
	}
	return a
}

// showListenerAttrs lists the mode and owner of the listeners, one value for
// all or one per listener in the order of SocketPaths, when one of them is a
// file.
func (sr *ServiceRecord) showListenerAttrs(p func(k, v string)) {
	paths := sr.socketPaths
	if len(paths) == 0 && sr.socketPath != "" {
		paths = []string{sr.socketPath}
	}
	if !slices.ContainsFunc(paths, func(l string) bool { return SymlinkTarget(l) != "" }) {
		return
	}
	list := func(key string, n int, val func(listenerAttrs) string) {
		var vals []string
		for i := range max(n, 1) {
			vals = append(vals, val(sr.listenerAttrs(i)))
		}
		if slices.ContainsFunc(vals, func(v string) bool { return v != "0" && v != "-1" }) {
			p(key, strings.Join(vals, " "))
		}
	}
	o := &sr.socketOpts
	list("SocketMode", len(o.Modes), func(a listenerAttrs) string {
		if !a.modeSet {
			return "0" // as in the setting: no mode is set
		}
		return fmt.Sprintf("%04o", a.mode)
	})
	list("SocketUser", len(o.UIDs), func(a listenerAttrs) string { return strconv.Itoa(a.uid) })
	list("SocketGroup", len(o.GIDs), func(a listenerAttrs) string { return strconv.Itoa(a.gid) })
}

// nonBlockingFile returns f's descriptor with O_NONBLOCK set, as a new file,
// and closes f. f itself would not do: the Fd() that hands a listener to the
// child puts a file Go opened for its own poller back into blocking mode.
func nonBlockingFile(f *os.File) (*os.File, error) {
	defer f.Close()
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return nil, fmt.Errorf("socket-non-blocking: %w", err)
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("socket-non-blocking: %w", err)
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}

// setSocketBuffer is systemd's fd_set_rcvbuf / fd_set_sndbuf: the plain
// option first, which the kernel caps at net.core.rmem_max / wmem_max,
// and the FORCE one, which goes past the cap with CAP_NET_ADMIN, when
// the kernel did not grant the size. The kernel doubles the value it
// stores for its own bookkeeping, so a granted n reads back as 2n.
func setSocketBuffer(fd, opt, force int, n int64) error {
	if n > int64(^uint32(0)>>1) {
		return unix.ERANGE
	}
	granted := func() bool {
		v, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, opt)
		return err == nil && int64(v) == 2*n
	}
	if granted() {
		return nil
	}
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, opt, int(n)); err != nil {
		return err
	}
	if granted() {
		return nil
	}
	return unix.SetsockoptInt(fd, unix.SOL_SOCKET, force, int(n))
}

// applySocketOptions applies the socket options to the listener just
// opened for socket-listen entry path and logs what the kernel refused.
func (s *ProcessService) applySocketOptions(f *os.File, path string) {
	s.logRefusedOptions(s.socketOpts.apply(int(f.Fd())), path)
}

func (s *ProcessService) logRefusedOptions(errs []socketOptionError, path string) {
	const format = "Service '%s': socket-listen %s: failed to set %s socket option, ignoring: %v"
	for _, e := range errs {
		if e.quiet() {
			s.services.logger.Info(format, s.serviceName, path, e.option, e.err)
		} else {
			s.services.logger.Error(format, s.serviceName, path, e.option, e.err)
		}
	}
}

// show lists the options for `slinitctl show`, under systemd's
// property names where it has one.
func (o *SocketOptions) show(p func(k, v string)) {
	if len(o.FDNames) > 0 {
		p("FileDescriptorName", strings.Join(o.FDNames, " "))
	}
	yes := func(k string, on bool) {
		if on {
			p(k, "yes")
		}
	}
	yes("PassCredentials", o.PassCredentials)
	yes("PassSecurity", o.PassSecurity)
	yes("PassPacketInfo", o.PassPacketInfo)
	yes("KeepAlive", o.KeepAlive)
	yes("FreeBind", o.FreeBind)
	yes("Transparent", o.Transparent)
	yes("Broadcast", o.Broadcast)
	yes("NoDelay", o.NoDelay)
	yes("PassPIDFD", o.PassPIDFD)
	if o.RefuseFDs {
		p("AcceptFileDescriptors", "no")
	}
	if o.BindToDevice != "" {
		p("BindToDevice", o.BindToDevice)
	}
	for _, n := range []struct {
		key, unit string
		val, min  int64
	}{
		{"KeepAliveTimeSec", "s", int64(o.KeepAliveTime), 0}, {"KeepAliveIntervalSec", "s", int64(o.KeepAliveInterval), 0},
		{"KeepAliveProbes", "", int64(o.KeepAliveProbes), 0}, {"DeferAcceptSec", "s", int64(o.DeferAccept), 0},
		{"IPTOS", "", int64(o.IPTOS), 1}, {"IPTTL", "", int64(o.IPTTL), 1}, {"Mark", "", o.Mark, 1}, {"PipeSize", "", o.PipeSize, 0},
	} {
		if n.val > 0 {
			p(n.key, strconv.FormatInt(n.val-n.min, 10)+n.unit)
		}
	}
	if o.TCPCongestion != "" {
		p("TCPCongestion", o.TCPCongestion)
	}
	if o.ReceiveBuffer > 0 {
		p("ReceiveBuffer", strconv.FormatInt(o.ReceiveBuffer, 10))
	}
	if o.SendBuffer > 0 {
		p("SendBuffer", strconv.FormatInt(o.SendBuffer, 10))
	}
	if o.Backlog > 0 {
		p("Backlog", strconv.Itoa(o.Backlog))
	}
	if len(o.DirectoryModes) > 0 {
		modes := make([]string, len(o.DirectoryModes))
		for i, m := range o.DirectoryModes {
			modes[i] = fmt.Sprintf("%04o", m)
		}
		p("DirectoryMode", strings.Join(modes, " "))
	}
	if o.Priority > 0 {
		p("Priority", strconv.FormatInt(o.Priority-1, 10))
	}
	if o.Timestamping != "" {
		p("Timestamping", o.Timestamping)
	}
	yes("NonBlocking", o.NonBlocking)
	if len(o.Symlinks) > 0 {
		p("Symlinks", strings.Join(o.Symlinks, " "))
	}
	if o.MaxConnections > 0 {
		p("MaxConnections", strconv.Itoa(o.MaxConnections))
	}
	if o.MaxConnectionsPerSource > 0 {
		p("MaxConnectionsPerSource", strconv.Itoa(o.MaxConnectionsPerSource))
	}
	if o.AcceptFDs != "" && o.AcceptFDs != "stdio" {
		p("SocketAcceptFDs", o.AcceptFDs)
	}
	if len(o.SetEnvironment) > 0 {
		p("SocketSetEnvironment", strings.Join(o.SetEnvironment, " "))
	}
	for _, h := range []struct {
		key  string
		argv []string
	}{{"SocketExecStartPre", o.PreStart}, {"SocketExecStartPost", o.PostStart}, {"SocketExecStopPost", o.PostStop}} {
		if len(h.argv) > 0 {
			p(h.key, strings.Join(h.argv, " "))
		}
	}
}

// SymlinkTargetOf is what a service's socket-symlinks point at, given
// its socket-listen values, and how many nodes in the file system they
// make (SymlinkTarget). With exactly one, that one, as systemd's
// socket_find_symlink_target has it. With more, of which exactly one
// is a Unix stream socket's bare path, that path and oldShape: such a
// description loaded and linked to it when only bare paths counted,
// and keeps doing so, though systemd refuses the unit (socket_verify).
// "" otherwise.
func SymlinkTargetOf(paths []string) (target string, nodes int, oldShape bool) {
	var first, bare string
	bares := 0
	for _, p := range paths {
		t := SymlinkTarget(p)
		if t == "" {
			continue
		}
		if nodes++; nodes == 1 {
			first = t
		}
		if !strings.Contains(p, ":") {
			if bares++; bares == 1 {
				bare = p
			}
		}
	}
	switch {
	case nodes == 1:
		return first, nodes, false
	case bares == 1:
		return bare, nodes, true
	}
	return "", nodes, false
}

// SymlinkTarget is the node in the file system a socket-listen value
// makes, which socket-symlinks point at: a bare path (a Unix stream
// socket), unixgram:PATH, unixpacket:PATH or fifo:PATH, as systemd's
// socket_find_symlink_target takes a Unix socket's path or a FIFO's.
// "" for an abstract socket (@name) and for the network and special
// forms, which have none.
func SymlinkTarget(listen string) string {
	if !strings.Contains(listen, ":") {
		return listen
	}
	for _, pre := range []string{"unix:", "unixgram:", "unixpacket:", "fifo:"} {
		if rest, ok := strings.CutPrefix(listen, pre); ok {
			if strings.HasPrefix(rest, "@") {
				return ""
			}
			return rest
		}
	}
	return ""
}

// socketLink is a socket-symlink slinit made: where, to what, and the
// directory it was made in (device and inode), so that the symlink
// removed at close is the one made at open whatever the configuration
// says by then. A reload may change socket-symlinks or socket-listen
// while the socket is open; openSocketsAt does not run again for it, and
// working from the new configuration at close left every old link
// behind.
type socketLink struct {
	path, target string
	dirDev       uint64
	dirIno       uint64
}

// linkSocket makes the socket-symlinks to the Unix socket just bound,
// logging the ones it cannot make: as in systemd, a missing symlink
// does not stop the service. The ones made are remembered for
// unlinkSocket.
func (s *ProcessService) linkSocket() {
	paths := s.listenPaths()
	only, _, _ := SymlinkTargetOf(paths)
	for _, l := range s.socketOpts.Symlinks {
		link, target := CutSocketSymlink(l)
		if target == "" {
			target = only
		}
		at := slices.IndexFunc(paths, func(l string) bool { return SymlinkTarget(l) == target })
		if target == "" || at < 0 {
			continue
		}
		// A relative socket-listen is bound relative to slinit's working
		// directory; a symlink holding it as written would resolve
		// relative to its own directory instead.
		if abs, err := filepath.Abs(target); err == nil {
			target = abs
		}
		// Its directory is made as the socket's own is.
		made, errs := createSocketSymlinks(target, []string{link}, s.listenerAttrs(at).dirMode)
		s.socketLinks = append(s.socketLinks, made...)
		for _, err := range errs {
			report := s.services.logger.Error
			if errors.Is(err, errLinkTaken) {
				// No fault: /dev/log is there before systemd-journald
				// opens its sockets on every system that has a logger.
				report = s.services.notice
			}
			report("Service '%s': socket-symlinks: %v", s.serviceName, err)
		}
	}
}

// CutSocketSymlink splits an entry of socket-symlinks, LINK or
// LINK=TARGET, both absolute paths; target is "" for the first.
func CutSocketSymlink(entry string) (link, target string) {
	if i := strings.Index(entry, "=/"); i > 0 {
		return entry[:i], entry[i+1:]
	}
	return entry, ""
}

// unlinkSocket removes the socket-symlinks linkSocket made, those that
// are still what it made.
func (s *ProcessService) unlinkSocket() {
	removeSocketSymlinks(s.socketLinks)
	s.socketLinks = nil
}

// errLinkTaken: something other than our symlink is at the name.
var errLinkTaken = errors.New("left as it is")

// openLinkDir opens the directory a socket-symlink lives in, for the
// *at calls. O_NOFOLLOW does not stop a symlink in its last component
// here: the callers pass filepath.Split's directory, which ends in "/",
// and the kernel follows a link before a trailing slash. What guards a
// removal is the directory's device and inode, recorded when the link
// was made and compared before unlinkat; a swapped directory fails it.
func openLinkDir(dir string) (int, error) {
	return unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

// createSocketSymlinks makes each link a symlink to target, creating its
// directory as the socket's own is created, and returns the ones that
// now point to target. symlink(2) never follows or replaces what is
// already at the name, so nothing there is clobbered: a symlink to
// target, left by a run that did not clean up, is taken as made, and
// anything else — a file, a directory, a symlink elsewhere — is left
// alone and reported.
func createSocketSymlinks(target string, links []string, dirMode uint32) ([]socketLink, []error) {
	var made []socketLink
	var errs []error
	for _, l := range links {
		// The directory is resolved and made under safepath's rule, as
		// a socket's is (openUnixSocket), and the link made relative to it.
		dfd, base, err := safepath.MkdirParentFor(l, dirMode, pathSelf())
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: directory: %w", l, err))
			continue
		}
		var st unix.Stat_t
		err = unix.Fstat(dfd, &st)
		if err == nil {
			err = unix.Symlinkat(target, dfd, base)
			if errors.Is(err, unix.EEXIST) {
				if cur, rerr := readlinkat(dfd, base); rerr == nil && cur == target {
					err = nil
				} else {
					err = errLinkTaken
				}
			}
		}
		unix.Close(dfd)
		if errors.Is(err, errLinkTaken) {
			errs = append(errs, fmt.Errorf("%s exists and is not a symlink to %s: %w", l, target, errLinkTaken))
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", l, err))
			continue
		}
		made = append(made, socketLink{path: l, target: target, dirDev: uint64(st.Dev), dirIno: uint64(st.Ino)})
	}
	return made, errs
}

// removeSocketSymlinks removes each link that is still the symlink
// createSocketSymlinks made: in the same directory (by device and
// inode, opened without following a swapped-in symlink) and pointing
// to the same target. One replaced since — by the service, or by an
// operator — is not slinit's to remove. The name is removed with
// unlinkat relative to that directory, never by a path walked again.
func removeSocketSymlinks(links []socketLink) {
	for _, l := range links {
		dir, base := filepath.Split(l.path)
		dfd, err := openLinkDir(dir)
		if err != nil {
			continue
		}
		var st unix.Stat_t
		if unix.Fstat(dfd, &st) == nil && uint64(st.Dev) == l.dirDev && uint64(st.Ino) == l.dirIno {
			if cur, err := readlinkat(dfd, base); err == nil && cur == l.target {
				_ = unix.Unlinkat(dfd, base, 0)
			}
		}
		unix.Close(dfd)
	}
}

// readlinkat reads the symlink name in directory dfd.
func readlinkat(dfd int, name string) (string, error) {
	buf := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(dfd, name, buf)
	if err != nil {
		return "", err
	}
	if n == len(buf) {
		return "", unix.ENAMETOOLONG
	}
	return string(buf[:n]), nil
}
