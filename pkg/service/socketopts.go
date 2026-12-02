package service

import (
	"errors"
	"os"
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
}

// SetSocketOptions sets the per-listener socket options.
func (sr *ServiceRecord) SetSocketOptions(o SocketOptions) { sr.socketOpts = o }

// SocketOptions returns the per-listener socket options.
func (sr *ServiceRecord) SocketOptions() SocketOptions { return sr.socketOpts }

// applySocketParams hands the options the child's start needs to the
// exec parameters.
func (o *SocketOptions) applySocketParams(params *process.ExecParams) {
	params.SocketFDNames = o.FDNames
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
}
