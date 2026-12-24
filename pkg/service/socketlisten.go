package service

import (
	"context"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/safepath"
)

// The Unix forms of socket-listen, beside a path (a Unix stream socket),
// tcp: and udp:. systemd's ListenStream=@name, ListenDatagram=,
// ListenSequentialPacket= and ListenFIFO= are these:
//
//	unix:@name        an abstract stream socket
//	unixgram:PATH     a datagram socket (PATH, or @name for an abstract one)
//	unixpacket:PATH   a sequenced-packet socket (PATH, or @name)
//	fifo:PATH         a FIFO, opened read-write and non-blocking
//
// The prefixes are Go's network names, as tcp: and udp: are. A path with
// no prefix is read as it always was, so no existing socket-listen
// changes meaning. An abstract socket lives in no file system, so it has
// no mode or owner (socket-permissions, socket-uid and socket-gid do not
// apply) and no file to remove.

// maxAbstractName is the longest abstract name: sun_path is 108 bytes and
// the leading NUL takes one.
const maxAbstractName = 107

// Two more forms are systemd's ListenNetlink= and ListenSpecial=:
//
//	netlink:FAMILY [GROUP]  a raw netlink socket of FAMILY (systemd's name
//	                        for it, or its number) bound to the multicast
//	                        GROUP bitmask (0 when left out)
//	special:PATH            a regular file or character device, opened
//	                        read-only; special-rw: opens it read-write,
//	                        as Writable=yes does
//
// Neither is a socket that accepts, and a special file is not a socket
// at all: the socket options are not applied to it.

// netlinkFamilies is systemd's netlink_family_table
// (src/basic/socket-util.c); a family it does not name may be given by
// number, as netlink_family_from_string takes it.
var netlinkFamilies = map[string]int{
	"route":          unix.NETLINK_ROUTE,
	"firewall":       unix.NETLINK_FIREWALL,
	"inet-diag":      unix.NETLINK_INET_DIAG,
	"nflog":          unix.NETLINK_NFLOG,
	"xfrm":           unix.NETLINK_XFRM,
	"selinux":        unix.NETLINK_SELINUX,
	"iscsi":          unix.NETLINK_ISCSI,
	"audit":          unix.NETLINK_AUDIT,
	"fib-lookup":     unix.NETLINK_FIB_LOOKUP,
	"connector":      unix.NETLINK_CONNECTOR,
	"netfilter":      unix.NETLINK_NETFILTER,
	"ip6-fw":         unix.NETLINK_IP6_FW,
	"dnrtmsg":        unix.NETLINK_DNRTMSG,
	"kobject-uevent": unix.NETLINK_KOBJECT_UEVENT,
	"generic":        unix.NETLINK_GENERIC,
	"scsitransport":  unix.NETLINK_SCSITRANSPORT,
	"ecryptfs":       unix.NETLINK_ECRYPTFS,
	"rdma":           unix.NETLINK_RDMA,
}

// parseNetlinkListen reads the FAMILY [GROUP] of a netlink: value as
// systemd's socket_address_parse_netlink does: a family name or a number
// up to INT_MAX, then an optional group, a 32-bit number, and nothing
// after it.
func parseNetlinkListen(v string) (proto int, groups uint32, err error) {
	f := strings.Fields(v)
	if len(f) == 0 || len(f) > 2 {
		return 0, 0, fmt.Errorf("netlink: takes a family and an optional multicast group (netlink:kobject-uevent 1)")
	}
	proto, ok := netlinkFamilies[f[0]]
	if !ok {
		n, ok := SystemdAtou(f[0])
		if !ok || n > math.MaxInt32 {
			return 0, 0, fmt.Errorf("netlink: unknown family %q", f[0])
		}
		proto = int(n)
	}
	if len(f) == 2 {
		g, ok := SystemdAtou(f[1])
		if !ok {
			return 0, 0, fmt.Errorf("netlink: group %q is not a number from 0 to %d", f[1], uint32(math.MaxUint32))
		}
		groups = g
	}
	return proto, groups, nil
}

// SystemdAtou reads an unsigned number as systemd's safe_atou does
// (src/basic/parse-util.c, base 0): a 0b or 0o prefix for binary or
// octal (mangle_base), else what strtoul takes with base 0, an optional
// sign and 0x hex, a leading 0 octal, or decimal; the whole of s, no
// negative number but -0, and at most 32 bits.
func SystemdAtou(s string) (uint32, bool) {
	base := 0
	switch {
	case strings.HasPrefix(s, "0b"), strings.HasPrefix(s, "0B"):
		base, s = 2, s[2:]
	case strings.HasPrefix(s, "0o"), strings.HasPrefix(s, "0O"):
		base, s = 8, s[2:]
	}
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg, s = s[0] == '-', s[1:]
	}
	if base == 0 {
		switch {
		case (strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X")) && len(s) > 2 && strings.ContainsRune("0123456789abcdefABCDEF", rune(s[2])):
			base, s = 16, s[2:]
		case strings.HasPrefix(s, "0"):
			base = 8
		default:
			base = 10
		}
	}
	n, err := strconv.ParseUint(s, base, 32)
	if err != nil || (neg && n != 0) {
		return 0, false
	}
	return uint32(n), true
}

// ShowListen is a socket-listen value as show lists it in SocketPaths,
// which joins the listeners with spaces: a netlink listener's FAMILY
// GROUP as FAMILY:GROUP, so each listener is one word. That spelling is
// for show only: socket-listen does not take it (a family name has no
// colon). Every other value is shown as written, as it always was.
func ShowListen(v string) string {
	if rest, ok := strings.CutPrefix(v, "netlink:"); ok {
		return "netlink:" + strings.Join(strings.Fields(rest), ":")
	}
	return v
}

// ListenFromShow turns a SocketPaths word back into the socket-listen
// value it shows (ShowListen).
func ListenFromShow(w string) string {
	if rest, ok := strings.CutPrefix(w, "netlink:"); ok {
		return "netlink:" + strings.Replace(rest, ":", " ", 1)
	}
	return w
}

// SimplifyListenPath simplifies an absolute path as systemd's
// path_simplify_and_warn does for ListenSpecial= and ListenFIFO=: repeated
// and trailing slashes and "." components go. A ".." component is not
// resolved (that would change which file a symlinked directory leads to)
// and makes ok false, as systemd ignores such a path.
func SimplifyListenPath(p string) (string, bool) {
	var parts []string
	for _, c := range strings.Split(p, "/") {
		switch c {
		case "", ".":
		case "..":
			return p, false
		default:
			parts = append(parts, c)
		}
	}
	return "/" + strings.Join(parts, "/"), true
}

// PathHasDotDot reports whether a path has a ".." component.
func PathHasDotDot(p string) bool {
	return slices.Contains(strings.Split(p, "/"), "..")
}

// specialListen splits a special: or special-rw: value into its path and
// whether it is opened read-write.
func specialListen(v string) (path string, writable, ok bool) {
	if rest, found := strings.CutPrefix(v, "special-rw:"); found {
		return rest, true, true
	}
	if rest, found := strings.CutPrefix(v, "special:"); found {
		return rest, false, true
	}
	return "", false, false
}

// unixListen splits a socket-listen value of the unix:, unixgram: and
// unixpacket: forms into Go's network name and the address.
func unixListen(v string) (network, addr string, ok bool) {
	for _, n := range []string{"unixgram", "unixpacket", "unix"} {
		if rest, found := strings.CutPrefix(v, n+":"); found {
			return n, rest, true
		}
	}
	return "", "", false
}

// CheckSocketListen reports why a socket-listen value of one of the
// forms above cannot be used; any other value is not its business.
func CheckSocketListen(v string) error {
	if rest, ok := strings.CutPrefix(v, "netlink:"); ok {
		_, _, err := parseNetlinkListen(rest)
		return err
	}
	if path, _, ok := specialListen(v); ok {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("%s needs an absolute path", v[:strings.IndexByte(v, ':')+1])
		}
		if PathHasDotDot(path) {
			return fmt.Errorf("%s path has a \"..\" component, which systemd does not take either", v[:strings.IndexByte(v, ':')+1])
		}
		return nil
	}
	if rest, ok := strings.CutPrefix(v, "fifo:"); ok {
		if rest == "" {
			return fmt.Errorf("fifo: needs a path")
		}
		// A relative path would be resolved against PID 1's working
		// directory; systemd's ListenFIFO= ignores one.
		if !filepath.IsAbs(rest) {
			return fmt.Errorf("fifo: needs an absolute path")
		}
		return nil
	}
	network, addr, ok := unixListen(v)
	if !ok {
		return nil
	}
	abstract := strings.HasPrefix(addr, "@")
	switch {
	case addr == "" || addr == "@":
		return fmt.Errorf("%s: needs a path or an abstract name (@name)", network)
	case network == "unix" && !abstract:
		return fmt.Errorf("unix: takes an abstract name (unix:@name); a path alone is a Unix stream socket")
	case abstract && len(addr)-1 > maxAbstractName:
		return fmt.Errorf("%s: abstract name longer than %d bytes", network, maxAbstractName)
	}
	return nil
}

// SocketListenAbstract reports whether a socket-listen value is an
// abstract Unix socket (unix:@name, unixgram:@name, unixpacket:@name).
func SocketListenAbstract(v string) bool {
	_, addr, ok := unixListen(v)
	return ok && strings.HasPrefix(addr, "@")
}

// SocketListenNoAccept reports whether a socket-listen value is a socket
// that cannot accept connections (a datagram or netlink socket, a FIFO,
// a special file), which socket-accept needs.
func SocketListenNoAccept(v string) bool {
	if strings.HasPrefix(v, "udp:") || strings.HasPrefix(v, "udp4:") || strings.HasPrefix(v, "udp6:") ||
		strings.HasPrefix(v, "fifo:") || strings.HasPrefix(v, "netlink:") {
		return true
	}
	if _, _, ok := specialListen(v); ok {
		return true
	}
	network, _, ok := unixListen(v)
	return ok && network == "unixgram"
}

// testHookBeforeBind, when set (tests only), runs between the resolution
// of a socket path's directory and bind(2).
var testHookBeforeBind func()

// testHookAfterBind, when set (tests only), runs between bind(2) or mknod(2)
// and the mode and owner a listener's file is given.
var testHookAfterBind func()

// openUnixSocket opens a Unix socket of the network (unix, unixgram or
// unixpacket) at addr: a path, bound as a stream socket always was, or
// an abstract @name.
func (s *ProcessService) openUnixSocket(network, addr string, attrs listenerAttrs) (*os.File, error) {
	abstract := strings.HasPrefix(addr, "@")
	dfd := -1
	var base string
	if !abstract {
		// Its directory is created as systemd creates it
		// (DirectoryMode=, 0755 by default): a socket under /run/<daemon>/ is commonly
		// listened on before the daemon has ever run to make the
		// directory. It is resolved, made, and the stale socket removed
		// relative to it, under safepath's rule: a symlink the service's
		// user planted on the path does not have root remove and replace
		// a socket of the same name elsewhere (another daemon's).
		var err error
		dfd, base, err = safepath.MkdirParentFor(addr, attrs.dirMode, pathSelf())
		if err != nil {
			return nil, fmt.Errorf("socket directory: %w", err)
		}
		defer unix.Close(dfd)
		var st unix.Stat_t
		err = unix.Fstatat(dfd, base, &st, unix.AT_SYMLINK_NOFOLLOW)
		if err == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
			// A link at the name itself was replaced, as a stat
			// through it found a socket; it is removed, not followed.
			err = unix.Fstatat(dfd, base, &st, 0)
		}
		if err == nil {
			if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
				return nil, fmt.Errorf("file exists and is not a socket: %s", addr)
			}
		} else if err != unix.ENOENT {
			return nil, fmt.Errorf("stat: %w", &os.PathError{Op: "stat", Path: addr, Err: err})
		}
		unix.Unlinkat(dfd, base, 0) // remove stale socket
		// bind(2) has no *at form, so it binds at addr as named (and
		// getsockname, which sd_is_socket_unix compares, reports it);
		// recordSocketFileAt then checks the file there is the one the
		// socket was bound to, which fails the start if a directory on
		// the path was swapped for a link in between.
	}

	if testHookBeforeBind != nil && !abstract {
		testHookBeforeBind()
	}
	// The file gets the mode of the socket's own inode, less the umask
	// (unix_bind_bsd), so with that set first nobody finds it open between
	// the bind and the mode it is to have.
	lc := net.ListenConfig{}
	if !abstract && attrs.modeSet {
		lc.Control = func(_, _ string, c syscall.RawConn) error {
			var cerr error
			if err := c.Control(func(sfd uintptr) { cerr = unix.Fchmod(int(sfd), newFileMode) }); err != nil {
				return err
			}
			return cerr
		}
	}
	// record checks the file at base in dfd is the one the socket was
	// bound to, and notes it for removal at the stop.
	record := func(sc syscall.Conn) error {
		if abstract {
			return nil
		}
		rc, err := sc.SyscallConn()
		if err != nil {
			return err
		}
		var rerr error
		if err := rc.Control(func(sfd uintptr) {
			rerr = s.recordSocketFileAt(dfd, base, addr, int(sfd))
		}); err != nil {
			return err
		}
		return rerr
	}
	var fd *os.File
	var err error
	if network == "unixgram" {
		pc, lerr := lc.ListenPacket(context.Background(), network, addr)
		if lerr != nil {
			return nil, fmt.Errorf("%s listen: %w", network, lerr)
		}
		c := pc.(*net.UnixConn)
		if err := record(c); err != nil {
			c.Close()
			return nil, err
		}
		fd, err = c.File()
		c.Close()
	} else {
		ln, lerr := lc.Listen(context.Background(), network, addr)
		if lerr != nil {
			return nil, fmt.Errorf("%s listen: %w", network, lerr)
		}
		l := ln.(*net.UnixListener)
		l.SetUnlinkOnClose(false)
		if err := record(l); err != nil {
			l.Close()
			return nil, err
		}
		fd, err = l.File()
		l.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("%s fd: %w", network, err)
	}

	// Set permissions/ownership on a socket file; an abstract socket has none.
	if !abstract && (attrs.modeSet || attrs.uid >= 0 || attrs.gid >= 0) {
		if testHookAfterBind != nil {
			testHookAfterBind()
		}
		f := s.socketFiles[len(s.socketFiles)-1]
		if err := setSocketFileAttrsAt(dfd, base, addr, f.dev, f.ino, attrs); err != nil {
			fd.Close()
			return nil, err
		}
	}
	return fd, nil
}

// openFIFO opens the FIFO at path as systemd's fifo_address_create does:
// made with the socket mode when it is not there, opened O_RDWR (so it
// has a writer and never reads end-of-file while no client is there) and
// O_NONBLOCK, without following a symlink, and refused unless it is a
// FIFO. A FIFO that was already there is used only if it is one slinit
// could have left itself, as systemd checks (socket.c, EEXIST): owned by
// who would own a new one and of the mode a new one has. Anything else,
// such as one a user made in a directory they can write to, is refused
// and neither its mode nor its owner is touched. Only a FIFO made by
// this call gets socket-permissions, socket-uid and socket-gid, through
// the descriptor. It is left in place when the service stops, as systemd
// leaves it without RemoveOnStop=.
//
// The owner a new FIFO has is socket-uid and socket-gid where set, and
// the slinit process's own otherwise, so a FIFO left at a stop is
// accepted at the next start. systemd checks against its own uid and
// gid only and, with SocketUser= set, refuses its own FIFO at a restart
// unless RemoveOnStop=yes; slinit does not, and the owner it accepts is
// one an administrator named in the service.
func (s *ProcessService) openFIFO(path string, attrs listenerAttrs) (*os.File, error) {
	// Resolved and made, and the FIFO made and opened relative to its
	// directory, under safepath's rule, as a socket's (openUnixSocket).
	dfd, base, err := safepath.MkdirParentFor(path, attrs.dirMode, pathSelf())
	if err != nil {
		return nil, fmt.Errorf("fifo directory: %w", err)
	}
	defer unix.Close(dfd)
	// systemd's default SocketMode=, which socket-permissions replaces;
	// a new FIFO's mode goes through the umask unless it is named.
	wantMode := uint32(0o666) &^ processUmask()
	newMode := wantMode
	if attrs.modeSet {
		wantMode, newMode = attrs.mode, newFileMode
	}
	wantUID, wantGID := uint32(unix.Geteuid()), uint32(unix.Getegid())
	if attrs.uid >= 0 {
		wantUID = uint32(attrs.uid)
	}
	if attrs.gid >= 0 {
		wantGID = uint32(attrs.gid)
	}
	created := true
	if err := unix.Mknodat(dfd, base, unix.S_IFIFO|newMode, 0); err != nil {
		if err != unix.EEXIST {
			return nil, fmt.Errorf("mkfifo: %w", err)
		}
		created = false
	}
	fd, err := unix.Openat(dfd, base, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open fifo: %w", err)
	}
	f := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		f.Close()
		return nil, fmt.Errorf("fifo %s: %w", path, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFIFO {
		f.Close()
		return nil, fmt.Errorf("file exists and is not a FIFO: %s", path)
	}
	if created {
		if testHookAfterBind != nil {
			testHookAfterBind()
		}
		if err := attrs.set(func(mode uint32) error { return unix.Fchmod(fd, mode) },
			func(uid, gid int) error { return unix.Fchown(fd, uid, gid) }); err != nil {
			f.Close()
			return nil, fmt.Errorf("fifo %s: %w", path, err)
		}
		return f, nil
	}
	if st.Uid != wantUID || st.Gid != wantGID || st.Mode&0o7777 != wantMode {
		f.Close()
		return nil, fmt.Errorf("fifo %s exists: file exists (owner %d:%d mode %04o, want %d:%d mode %04o)",
			path, st.Uid, st.Gid, st.Mode&0o7777, wantUID, wantGID, wantMode)
	}
	return f, nil
}

// openNetlink opens a raw netlink socket as systemd's
// socket_address_listen does for ListenNetlink=: non-blocking and
// close-on-exec in slinit, SO_REUSEADDR, bound to the multicast groups
// (the kernel picks the port id). There is nothing to listen on.
func openNetlink(spec string) (*os.File, error) {
	proto, groups, err := parseNetlinkListen(spec)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, proto)
	if err != nil {
		return nil, fmt.Errorf("netlink socket: %w", err)
	}
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("netlink SO_REUSEADDR: %w", err)
	}
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: groups}); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("netlink bind: %w", err)
	}
	return os.NewFile(uintptr(fd), "netlink:"+spec), nil
}

// openSpecial opens the file at path as systemd's special_address_create
// does for ListenSpecial=: read-only, or read-write when writable
// (Writable=yes), O_NOCTTY|O_NONBLOCK, never following a symlink in the
// last component, and refused unless the descriptor it got is a regular
// file or a character device (a /proc, /sys or /dev file). The check is
// on the open descriptor, so what is checked is what is passed. Nothing
// is created, and nothing is removed when the service stops.
func openSpecial(path string, writable bool) (*os.File, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("special file %q: not an absolute path", path)
	}
	path, ok := SimplifyListenPath(path)
	if !ok {
		return nil, fmt.Errorf("special file %q: a \"..\" component", path)
	}
	mode := unix.O_RDONLY
	if writable {
		mode = unix.O_RDWR
	}
	// Resolved by safepath, as a socket's directory is: a symlink a
	// service's user planted on the path does not get the service a
	// descriptor root opened to the link's target.
	fd, err := safepath.OpenFileFor(path, mode|unix.O_NOCTTY|unix.O_NONBLOCK, 0, pathSelf())
	if err != nil {
		return nil, fmt.Errorf("open special file: %w", err)
	}
	f := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		f.Close()
		return nil, fmt.Errorf("special file %s: %w", path, err)
	}
	if t := st.Mode & unix.S_IFMT; t != unix.S_IFREG && t != unix.S_IFCHR {
		f.Close()
		return nil, fmt.Errorf("special file %s is not a regular file or a character device", path)
	}
	return f, nil
}

// processUmask reads the process's umask without changing it, which
// unix.Umask can only do by setting it for a moment while other goroutines
// create files.
func processUmask() uint32 {
	if b, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(l, "Umask:"); ok {
				if m, err := strconv.ParseUint(strings.TrimSpace(v), 8, 32); err == nil {
					return uint32(m)
				}
			}
		}
	}
	return 0o022
}
