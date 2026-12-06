package service

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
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
	if rest, ok := strings.CutPrefix(v, "fifo:"); ok {
		if rest == "" {
			return fmt.Errorf("fifo: needs a path")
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

// SocketListenNoAccept reports whether a socket-listen value is a socket
// that cannot accept connections (a datagram socket, a FIFO), which
// socket-accept needs.
func SocketListenNoAccept(v string) bool {
	if strings.HasPrefix(v, "udp:") || strings.HasPrefix(v, "udp4:") || strings.HasPrefix(v, "udp6:") ||
		strings.HasPrefix(v, "fifo:") {
		return true
	}
	network, _, ok := unixListen(v)
	return ok && network == "unixgram"
}

// openUnixSocket opens a Unix socket of the network (unix, unixgram or
// unixpacket) at addr: a path, bound as a stream socket always was, or
// an abstract @name.
func (s *ProcessService) openUnixSocket(network, addr string) (*os.File, error) {
	abstract := strings.HasPrefix(addr, "@")
	if !abstract {
		// Its directory is created as systemd creates it
		// (DirectoryMode=0755): a socket under /run/<daemon>/ is commonly
		// listened on before the daemon has ever run to make the directory.
		if err := os.MkdirAll(filepath.Dir(addr), 0o755); err != nil {
			return nil, fmt.Errorf("socket directory: %w", err)
		}
		info, err := os.Stat(addr)
		if err == nil {
			if info.Mode()&os.ModeSocket == 0 {
				return nil, fmt.Errorf("file exists and is not a socket: %s", addr)
			}
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("stat: %w", err)
		}
		os.Remove(addr) // remove stale socket
	}

	ua := &net.UnixAddr{Name: addr, Net: network}
	var fd *os.File
	var err error
	if network == "unixgram" {
		var c *net.UnixConn
		if c, err = net.ListenUnixgram(network, ua); err != nil {
			return nil, fmt.Errorf("%s listen: %w", network, err)
		}
		if !abstract {
			s.recordSocketFile(addr)
		}
		fd, err = c.File()
		c.Close()
	} else {
		var l *net.UnixListener
		if l, err = net.ListenUnix(network, ua); err != nil {
			return nil, fmt.Errorf("%s listen: %w", network, err)
		}
		l.SetUnlinkOnClose(false)
		if !abstract {
			s.recordSocketFile(addr)
		}
		fd, err = l.File()
		l.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("%s fd: %w", network, err)
	}

	// Set permissions/ownership on a socket file; an abstract socket has none.
	if !abstract && (s.socketPerms != 0 || s.socketUID >= 0 || s.socketGID >= 0) {
		uid, gid := s.socketUID, s.socketGID
		if uid < 0 {
			uid = -1
		}
		if gid < 0 {
			gid = -1
		}
		if err := setSocketFileAttrs(addr, s.socketPerms, uid, gid); err != nil {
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
func (s *ProcessService) openFIFO(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("fifo directory: %w", err)
	}
	// systemd's default SocketMode=, which socket-permissions replaces;
	// a new FIFO's mode goes through the umask unless it is named.
	wantMode := uint32(0o666) &^ processUmask()
	if s.socketPerms != 0 {
		wantMode = uint32(s.socketPerms)
	}
	wantUID, wantGID := uint32(unix.Geteuid()), uint32(unix.Getegid())
	if s.socketUID >= 0 {
		wantUID = uint32(s.socketUID)
	}
	if s.socketGID >= 0 {
		wantGID = uint32(s.socketGID)
	}
	created := true
	if err := unix.Mkfifo(path, wantMode); err != nil {
		if err != unix.EEXIST {
			return nil, fmt.Errorf("mkfifo: %w", err)
		}
		created = false
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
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
		if s.socketPerms != 0 {
			if err := unix.Fchmod(fd, wantMode); err != nil {
				f.Close()
				return nil, fmt.Errorf("chmod fifo: %w", err)
			}
		}
		if s.socketUID >= 0 || s.socketGID >= 0 {
			if err := unix.Fchown(fd, s.socketUID, s.socketGID); err != nil {
				f.Close()
				return nil, fmt.Errorf("chown fifo: %w", err)
			}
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
