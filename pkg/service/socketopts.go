package service

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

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

	// PassCredentials, PassSecurity and PassPacketInfo turn on
	// SO_PASSCRED, SO_PASSSEC and IP_PKTINFO / IPV6_RECVPKTINFO.
	PassCredentials bool
	PassSecurity    bool
	PassPacketInfo  bool
	// KeepAlive sets SO_KEEPALIVE, which accepted connections inherit.
	KeepAlive bool
	// ReceiveBuffer and SendBuffer are SO_RCVBUF / SO_SNDBUF in bytes;
	// 0 leaves the kernel's default.
	ReceiveBuffer int64
	SendBuffer    int64
	// Backlog is the listen(2) backlog of stream listeners; 0 leaves
	// the default, the kernel's somaxconn (systemd's SOMAXCONN, which
	// the kernel caps at somaxconn too).
	Backlog int
	// Symlinks are made to the service's Unix socket once it is bound
	// and removed when it is closed (socket-symlinks). The loader
	// guarantees one Unix socket-listen to point them at.
	Symlinks []string
	// MaxConnections and MaxConnectionsPerSource cap the connections
	// slinit-inetd serves at once under socket-accept, in all and per
	// remote address; 0 keeps its defaults (64, no per-source cap).
	MaxConnections          int
	MaxConnectionsPerSource int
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
	if o.PassCredentials {
		set("SO_PASSCRED", unix.SOL_SOCKET, unix.SO_PASSCRED, 1)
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
		default:
			errs = append(errs, socketOptionError{"packet info", unix.EAFNOSUPPORT})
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
		if typ, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE); err == nil && typ == unix.SOCK_STREAM {
			if err := unix.Listen(fd, o.Backlog); err != nil {
				errs = append(errs, socketOptionError{"backlog", err})
			}
		}
	}
	return errs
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
	errs := s.socketOpts.apply(int(f.Fd()))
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
	if o.ReceiveBuffer > 0 {
		p("ReceiveBuffer", strconv.FormatInt(o.ReceiveBuffer, 10))
	}
	if o.SendBuffer > 0 {
		p("SendBuffer", strconv.FormatInt(o.SendBuffer, 10))
	}
	if o.Backlog > 0 {
		p("Backlog", strconv.Itoa(o.Backlog))
	}
	if len(o.Symlinks) > 0 {
		p("Symlinks", strings.Join(o.Symlinks, " "))
	}
	if o.MaxConnections > 0 {
		p("MaxConnections", strconv.Itoa(o.MaxConnections))
	}
	if o.MaxConnectionsPerSource > 0 {
		p("MaxConnectionsPerSource", strconv.Itoa(o.MaxConnectionsPerSource))
	}
}

// unixSocketPath is the service's Unix socket-listen path, the target
// of socket-symlinks, or "" when it has none. Like closeSocket, it takes
// any entry without a ':' for a path.
func (s *ProcessService) unixSocketPath() string {
	paths := s.socketPaths
	if len(paths) == 0 && s.socketPath != "" {
		paths = []string{s.socketPath}
	}
	for _, p := range paths {
		if !strings.Contains(p, ":") {
			// A relative socket-listen is bound relative to slinit's
			// working directory; a symlink holding it as written would
			// resolve relative to its own directory instead.
			if abs, err := filepath.Abs(p); err == nil {
				return abs
			}
			return p
		}
	}
	return ""
}

// linkSocket makes the socket-symlinks to the Unix socket just bound,
// logging the ones it cannot make: as in systemd, a missing symlink
// does not stop the service.
func (s *ProcessService) linkSocket() {
	target := s.unixSocketPath()
	if target == "" || len(s.socketOpts.Symlinks) == 0 {
		return
	}
	for _, err := range createSocketSymlinks(target, s.socketOpts.Symlinks) {
		s.services.logger.Error("Service '%s': socket-symlinks: %v", s.serviceName, err)
	}
}

// unlinkSocket removes the socket-symlinks that still point to the
// service's socket.
func (s *ProcessService) unlinkSocket() {
	if target := s.unixSocketPath(); target != "" {
		removeSocketSymlinks(target, s.socketOpts.Symlinks)
	}
}

// createSocketSymlinks makes each link a symlink to target, creating its
// directory as the socket's own is created. symlink(2) never follows or
// replaces what is already at the name, so nothing there is clobbered: a
// symlink to target, left by a run that did not clean up, is taken as
// made, and anything else — a file, a directory, a symlink elsewhere —
// is left alone and reported.
func createSocketSymlinks(target string, links []string) []error {
	var errs []error
	for _, l := range links {
		if err := os.MkdirAll(filepath.Dir(l), 0o755); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", l, err))
			continue
		}
		err := os.Symlink(target, l)
		if err == nil {
			continue
		}
		if errors.Is(err, fs.ErrExist) {
			if cur, rerr := os.Readlink(l); rerr == nil && cur == target {
				continue
			}
			errs = append(errs, fmt.Errorf("%s exists and is not a symlink to %s: left as it is", l, target))
			continue
		}
		errs = append(errs, fmt.Errorf("%s: %w", l, err))
	}
	return errs
}

// removeSocketSymlinks removes each link that is still a symlink to
// target. One that was replaced since — by the service, or by an
// operator — is not slinit's to remove.
func removeSocketSymlinks(target string, links []string) {
	for _, l := range links {
		if cur, err := os.Readlink(l); err == nil && cur == target {
			os.Remove(l)
		}
	}
}
