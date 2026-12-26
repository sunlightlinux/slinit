// A Varlink server on /run/systemd/io.systemd.Login.
//
// pam_systemd registers a session over Varlink first and falls back to
// D-Bus only when it cannot connect, and pam_slinit does the same. Over
// Varlink a login needs no dbus-daemon in its path: it talks to this
// daemon directly, so a bus daemon that hangs (the main cause of logins
// hanging) no longer holds up pam_open_session. It is also the only way
// XDG_SESSION_EXTRA_DEVICE_ACCESS reaches logind: D-Bus CreateSession
// has no argument for it.
//
// The protocol (https://varlink.org, and sd-varlink, which pam_systemd
// and varlinkctl use): over a stream socket, each message is one JSON
// object followed by a NUL byte. A call is
//
//	{"method": "iface.Method", "parameters": {...}}
//
// with an optional "oneway" (no reply), "more" (more than one reply) or
// "upgrade" (the connection becomes something else) set to true. A
// reply is {"parameters": {...}}, an error {"error": "name",
// "parameters": {...}}.
//
// This file is the transport: socket, framing, limits and the
// org.varlink.service introspection calls. The io.systemd.Login methods
// are in varlinklogin.go.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
)

var (
	// varlinkSocketPath is where systemd-logind listens; a variable so
	// the tests can listen elsewhere.
	varlinkSocketPath = "/run/systemd/io.systemd.Login"
	// varlinkMaxMessage bounds one message. CreateSession, the largest
	// call, is a few hundred bytes; the most pam_slinit can send is about
	// 9 KiB of ExtraDeviceAccess (64 IDs of 128 characters) and a few
	// PAM items (service, TTY, display, remote user and host), which are
	// names and paths. 64 KiB leaves room for all of them at PATH_MAX and
	// is what pam_slinit accepts for a reply. A peer that sends more
	// without a NUL is cut off rather than buffered: a 1 MiB limit let
	// 16 connections of one uid push this daemon from 20 to 300 MB.
	varlinkMaxMessage = 64 << 10
	// varlinkMaxMessageUser bounds a message from a peer that is not
	// root. All it may call is GetInfo, GetInterfaceDescription,
	// ReleaseSession, the List calls and io.systemd.service.Ping (the
	// io.systemd.Shutdown methods and GetEnvironment are root's), each
	// a few dozen bytes (a ListSessions with a PID object, the longest,
	// about 150). The total connection cap
	// can be 4096 (RLIMIT_NOFILE below is in practice the hard limit),
	// and 4096 half-sent 64 KiB messages held this daemon at 294 MB of
	// heap for the 30 s timeout; at 4 KiB the same flood is bounded by
	// some 50 MB with the read buffers.
	varlinkMaxMessageUser = 4 << 10
	// varlinkMaxValues and varlinkMaxDepth bound the JSON in one
	// message, checked before it is decoded: object members and array
	// elements, and nesting. CreateSession has about 90 values at most
	// (64 of them ExtraDeviceAccess) and three levels. Without the
	// bound a message of {"0":0,"1":0,...} cost a map entry per key.
	varlinkMaxValues = 512
	varlinkMaxDepth  = 16
	// varlinkMessageTimeout is how long a peer has to send its next
	// message, from the moment the server starts waiting for it, so a
	// client that connects and stalls (or sends a byte a minute) cannot
	// hold a goroutine and a connection slot for ever.
	varlinkMessageTimeout = 30 * time.Second
	// varlinkWriteTimeout bounds a reply to a peer that does not read.
	varlinkWriteTimeout = 10 * time.Second
	// varlinkPerUIDMax is how many connections one unprivileged uid may
	// hold at once. The socket is 0666, as systemd's: a local user may
	// call GetInfo and ReleaseSession. Root is not counted here.
	//
	// A per-uid cap alone does not protect the daemon: a user with a
	// subordinate uid range (rootless containers) has thousands of uids.
	// The total is capped too (varlinkConnLimits), with a reserve only
	// root may use, so pam_slinit's CreateSession still gets in when
	// everyone else has filled the rest.
	varlinkPerUIDMax = 16
	// varlinkNofile is the soft RLIMIT_NOFILE the total cap is derived
	// from; a variable for the tests. The Go runtime (1.19 and later)
	// raises the soft limit to the hard one at start, so this is the
	// hard limit the daemon was started with: with the kernel's default
	// hard limit of 4096 the total is 1024, with a hard limit of 16384
	// or more it is the 4096 ceiling.
	varlinkNofile = func() uint64 {
		var rl unix.Rlimit
		if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &rl); err != nil || rl.Cur == unix.RLIM_INFINITY {
			return 4096
		}
		return rl.Cur
	}
)

// varlinkMaxConnsCeiling is sd-varlink's VARLINK_DEFAULT_CONNECTIONS_MAX.
const varlinkMaxConnsCeiling = 4096

// varlinkConnLimits derives the total connection cap from the
// descriptor limit, and the part of it kept for root.
//
// A connection holds its socket, and while a call runs a pidfd for the
// peer and a /proc file being read: up to three descriptors. A quarter
// of RLIMIT_NOFILE leaves the rest to the daemon's own (D-Bus, a pidfd
// per session leader, devices handed out), never more than sd-varlink's
// 4096. The reserve is a sixteenth, at least 4.
func varlinkConnLimits(nofile uint64) (total, rootReserve int) {
	t := nofile / 4
	if t > varlinkMaxConnsCeiling {
		t = varlinkMaxConnsCeiling
	}
	if t < 16 {
		t = 16
	}
	r := t / 16
	if r < 4 {
		r = 4
	}
	return int(t), int(r)
}

// soPeerPidfd is SO_PEERPIDFD (Linux 6.5), which x/sys does not name
// yet: a pidfd for the process that connected. 77 on every architecture
// Sunlight builds for (the asm-generic value).
const soPeerPidfd = 77

// varlinkPeer is who is at the other end of a connection, from
// SO_PEERCRED: the credentials the peer had when it connected.
type varlinkPeer struct {
	uid  uint32
	pid  int32
	conn *net.UnixConn
}

// pidfd pins the peer's process: SO_PEERPIDFD where the kernel has it,
// which cannot name a process that took a reused pid, else a pidfd
// opened on the SO_PEERCRED pid. The caller closes it.
func (p *varlinkPeer) pidfd() (int, error) {
	if p.conn != nil {
		raw, err := p.conn.SyscallConn()
		if err != nil {
			return -1, err
		}
		fd := -1
		var serr error
		if cerr := raw.Control(func(s uintptr) {
			fd, serr = unix.GetsockoptInt(int(s), unix.SOL_SOCKET, soPeerPidfd)
		}); cerr != nil {
			return -1, cerr
		}
		if serr == nil {
			unix.CloseOnExec(fd)
			return fd, nil
		}
		// ENOPROTOOPT is a kernel without it. EINVAL (ESRCH in later ones)
		// is a peer that has exited and been reaped: its number may be
		// another process's now.
		if !errors.Is(serr, unix.ENOPROTOOPT) {
			return -1, serr
		}
	}
	if p.pid <= 0 {
		return -1, errors.New("peer pid unknown")
	}
	return unix.PidfdOpen(int(p.pid), 0)
}

// varlinkPeerPrivileged is systemd's varlink_check_privileged_peer():
// uid 0. A variable so the tests, which are not root, can stand in.
var varlinkPeerPrivileged = func(p *varlinkPeer) bool { return p.uid == 0 }

// varlinkError is an error reply.
type varlinkError struct {
	Name   string
	Params map[string]any
}

func (e *varlinkError) Error() string { return e.Name }

// frame is the error as a reply.
func (e *varlinkError) frame() map[string]any {
	params := e.Params
	if params == nil {
		params = map[string]any{}
	}
	return map[string]any{"error": e.Name, "parameters": params}
}

func vlError(name string) *varlinkError { return &varlinkError{Name: name} }

// The standard errors.
const (
	vlErrInterfaceNotFound    = "org.varlink.service.InterfaceNotFound"
	vlErrMethodNotFound       = "org.varlink.service.MethodNotFound"
	vlErrInvalidParameter     = "org.varlink.service.InvalidParameter"
	vlErrPermissionDenied     = "org.varlink.service.PermissionDenied"
	vlErrExpectedMore         = "org.varlink.service.ExpectedMore"
	vlErrMethodNotImplemented = "org.varlink.service.MethodNotImplemented"
	vlErrNotSupported         = "io.systemd.OperationNotSupported"
	vlErrSystem               = "io.systemd.System"
)

func vlInvalidParameter(name string) *varlinkError {
	return &varlinkError{Name: vlErrInvalidParameter, Params: map[string]any{"parameter": name}}
}

// vlSystemError is sd-varlink's answer for a method that failed with an
// errno: io.systemd.System with that errno.
func vlSystemError(errno unix.Errno) *varlinkError {
	return &varlinkError{Name: vlErrSystem, Params: map[string]any{"errno": int(errno)}}
}

// varlinkCall is one method call, parsed.
type varlinkCall struct {
	Method  string
	Params  map[string]json.RawMessage
	Oneway  bool
	More    bool
	Upgrade bool
	peer    *varlinkPeer
}

type varlinkMethod func(c *varlinkCall) (map[string]any, *varlinkError)

// varlinkStreamMethod answers a call with any number of replies: the
// List calls. A call made with "more" gets every one of them, with
// "continues" on all but the last, and an empty list as one empty
// reply, as sd-varlink sends them for a method with a sentinel. A call
// without "more" must be answered with one reply or an error; the
// method says ExpectedMore itself when it has a list to send.
//
// The replies are built in memory before the first byte is written: a
// method takes whatever locks it needs while it builds them and none
// while a peer is being written to.
type varlinkStreamMethod func(c *varlinkCall) ([]any, *varlinkError)

// varlinkListSlots bounds how many List replies are being built at
// once, across every connection. Building one reads every session
// record; with the slots a flood of List calls costs a few cores'
// worth of file reads at most, however many connections it holds, and
// a slot is never held while a peer is written to.
var varlinkListSlots = make(chan struct{}, 4)

// varlinkStreamBudget bounds the bytes of List replies built for peers
// that are not root and not yet handed to the kernel, across every
// connection. A peer that asks for a list and does not read it holds
// the list until varlinkWriteTimeout; without the bound 16 such peers
// of one user, over 400 sessions with long ExtraDeviceAccess lists,
// held 51 MB of heap, and the total connection cap allows 4096. A call
// that would go over it is answered with io.systemd.System ENOBUFS. A
// variable for the tests.
var varlinkStreamBudget int64 = 32 << 20

// varlinkServer holds the listener and the connection counts.
type varlinkServer struct {
	m       *manager
	l       *net.UnixListener
	methods map[string]varlinkMethod
	streams map[string]varlinkStreamMethod

	// maxConns is the total cap, rootReserve the part of it only root
	// may use (varlinkConnLimits).
	maxConns, rootReserve int

	mu    sync.Mutex
	conns map[uint32]int // unprivileged uids only
	total int            // every connection, root's too
	// streamBytes is what varlinkStreamBudget counts.
	streamBytes int64
	wg          sync.WaitGroup
	accepting   sync.Mutex // held by serve

	sentFDs unixsock.FDCloser // closes what clients attach
	refused unixsock.Refuser  // closes the connections not taken

	// Logs a flood would repeat for every connection, at most one per
	// varlinkLogInterval.
	acceptLog, refuseLog rateLog

	// aliases are the symlinks to the socket this server put in place
	// (linkAliases), removed on close.
	aliases []string

	// path is where the socket was bound, and sock what was there then;
	// nil once close has been there.
	path string
	sock os.FileInfo

	// open are the connections being served, stopping that no more is to
	// be read from them (stop). Guarded by mu.
	open     map[*net.UnixConn]struct{}
	stopping bool
}

// varlinkLogInterval is how often a repeated complaint is logged.
const varlinkLogInterval = 10 * time.Second

// rateLog lets one line through per varlinkLogInterval and counts the
// ones it held back.
type rateLog struct {
	mu         sync.Mutex
	last       time.Time
	suppressed int
}

// allow reports whether to log now, and how many were held back since
// the last line.
func (r *rateLog) allow(now time.Time) (bool, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.last.IsZero() && now.Sub(r.last) < varlinkLogInterval {
		r.suppressed++
		return false, 0
	}
	n := r.suppressed
	r.last, r.suppressed = now, 0
	return true, n
}

func newVarlinkServer(m *manager) *varlinkServer {
	s := &varlinkServer{m: m, conns: map[uint32]int{}, open: map[*net.UnixConn]struct{}{}}
	s.maxConns, s.rootReserve = varlinkConnLimits(varlinkNofile())
	s.methods = map[string]varlinkMethod{
		"org.varlink.service.GetInfo":                 s.getInfo,
		"org.varlink.service.GetInterfaceDescription": s.getInterfaceDescription,
		"io.systemd.Login.CreateSession":              s.createSession,
		"io.systemd.Login.ReleaseSession":             s.releaseSession,
		"io.systemd.Shutdown.PowerOff":                s.shutdownMethod("poweroff"),
		"io.systemd.Shutdown.Reboot":                  s.shutdownMethod("reboot"),
		"io.systemd.Shutdown.Halt":                    s.shutdownMethod("halt"),
		"io.systemd.Shutdown.KExec":                   s.shutdownMethod("kexec"),
		"io.systemd.Shutdown.SoftReboot":              s.shutdownMethod("soft-reboot"),
		"io.systemd.service.Ping":                     s.ping,
		"io.systemd.service.GetEnvironment":           s.getEnvironment,
		"io.systemd.service.SetLogLevel":              s.setLogLevel,
		"io.systemd.service.GetLogLevel":              s.getLogLevel,
		"io.systemd.service.Reload":                   notImplemented("io.systemd.service.Reload"),
	}
	s.streams = map[string]varlinkStreamMethod{
		"io.systemd.Login.ListSessions":   s.listSessions,
		"io.systemd.Login.ListUsers":      s.listUsers,
		"io.systemd.Login.ListSeats":      s.listSeats,
		"io.systemd.Login.ListInhibitors": s.listInhibitors,
	}
	return s
}

// startVarlink listens on varlinkSocketPath, mode 0666 as systemd-logind
// listens, after removing a socket a previous instance left behind, and
// serves it in the background.
func (m *manager) startVarlink() (*varlinkServer, error) {
	s := newVarlinkServer(m)
	if err := s.listen(varlinkSocketPath); err != nil {
		return nil, err
	}
	s.linkAliases(varlinkSocketPath)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.serve()
	}()
	return s, nil
}

func (s *varlinkServer) listen(path string) error {
	if err := checkSocketDir(filepath.Dir(path)); err != nil {
		return err
	}
	// A socket left by an instance that did not exit cleanly refuses
	// connections, and bind() fails on it; systemd unlinks it the same
	// way. Only a socket: anything else there is not ours to remove.
	//
	// One that still accepts is another instance's (a second daemon
	// started by hand to debug, say): removing it would cut the running
	// daemon off its socket, and this one's exit would then remove the
	// path for good. That one is left alone.
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode().Type() != os.ModeSocket {
			return fmt.Errorf("%s exists and is not a socket", path)
		}
		if unixsock.Active("unix", path) {
			return fmt.Errorf("%s is served by another instance", path)
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	if err := chmodSocket(path, 0o666); err != nil {
		l.Close()
		return err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		l.Close()
		return err
	}
	unixsock.RefuseFDs(l)
	l.SetUnlinkOnClose(false) // close does, looking first
	s.l, s.path, s.sock = l, path, fi
	return nil
}

// varlinkDirOwner is who the socket's directory must belong to: this
// daemon's euid, root in production. A variable for the tests.
var varlinkDirOwner = os.Geteuid

// checkSocketDir makes the socket's directory (/run/systemd) when it is
// missing and refuses one that is not a real directory of ours that
// only we can write: anyone else who could rename entries there could
// put a symlink where the socket goes, and every later step on the path
// would follow it.
func checkSocketDir(dir string) error {
	fi, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return err
		}
		if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		fi, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != varlinkDirOwner() {
		return fmt.Errorf("%s is not owned by uid %d", dir, varlinkDirOwner())
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is writable by group or others (mode %04o)", dir, fi.Mode().Perm())
	}
	return nil
}

// chmodSocket sets the mode of the socket just bound at path without
// following a symlink: the path is opened O_PATH|O_NOFOLLOW, checked to
// be a socket, and changed through /proc/self/fd, as systemd's
// fchmod_opath() does (a socket cannot be opened for fchmod proper).
func chmodSocket(path string, mode uint32) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return fmt.Errorf("%s is not a socket", path)
	}
	return unix.Chmod(fmt.Sprintf("/proc/self/fd/%d", fd), mode)
}

// close stops accepting and removes the socket, so a PAM module started
// while the daemon is down falls back to D-Bus at once. A connection not
// accepted yet is reset by that. Those in progress go on (stop).
func (s *varlinkServer) close() {
	if s == nil || s.l == nil {
		return
	}
	// The name is only removed while it is this server's socket: another
	// daemon may have put its own there, taking this one for dead.
	if fi, err := os.Lstat(s.path); err == nil && s.sock != nil && os.SameFile(fi, s.sock) {
		_ = os.Remove(s.path)
		for _, a := range s.aliases {
			if target, err := os.Readlink(a); err == nil && target == s.path {
				_ = os.Remove(a)
			}
		}
	}
	s.sock, s.aliases = nil, nil
	_ = s.l.SetDeadline(time.Unix(1, 0)) // serve ends
	unixsock.CloseWithin(s.l, func() {
		s.accepting.Lock()
		s.accepting.Unlock() // serve has ended
	}, time.Second)
}

// varlinkStopWrite is how long a peer has, once the daemon stops, to take
// a reply it is owed: one that does not read must not hold the stop.
var varlinkStopWrite = 500 * time.Millisecond

// stop closes the server for a daemon that is about to exit, and waits, at
// most d, until every call that was read has its reply. It reports whether
// they all have. A call that was read and not answered is lost: its sender
// cannot know whether it was carried out, and pam_slinit fails the login.
//
// Nothing more is read. Where a call is waiting, closing the connection
// over it has the kernel tell the sender ECONNRESET, not end of file, so
// it knows that the call was not read and can make it again.
func (s *varlinkServer) stop(d time.Duration) bool {
	if s == nil || s.l == nil {
		return true
	}
	s.close()
	s.mu.Lock()
	s.stopping = true
	for c := range s.open {
		s.armLocked(c)
	}
	s.mu.Unlock()
	return s.answered(d)
}

// answered waits, at most d, for the connections of a server that stops.
func (s *varlinkServer) answered(d time.Duration) bool {
	return s == nil || within(d, s.wg.Wait)
}

// opened and closed keep the list of connections being served, whose
// deadlines stop changes.
func (s *varlinkServer) opened(c *net.UnixConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open[c] = struct{}{}
}

func (s *varlinkServer) closed(c *net.UnixConn) {
	s.mu.Lock()
	delete(s.open, c)
	s.mu.Unlock()
}

// armRead and armWrite set the deadline of a read or a write that begins
// now; armLocked overrides them in a server that stops. A read deadline in
// the past has Read return before it asks the kernel: what is in the
// socket stays there, while a whole call already in the reader's buffer is
// still served.
func (s *varlinkServer) armRead(c *net.UnixConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = c.SetReadDeadline(time.Now().Add(varlinkMessageTimeout))
	s.armLocked(c)
}

func (s *varlinkServer) armWrite(c *net.UnixConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = c.SetWriteDeadline(time.Now().Add(varlinkWriteTimeout))
	s.armLocked(c)
}

func (s *varlinkServer) armLocked(c *net.UnixConn) {
	if s.stopping {
		_ = c.SetReadDeadline(time.Unix(1, 0))
		_ = c.SetWriteDeadline(time.Now().Add(varlinkStopWrite))
	}
}

// varlinkAliases are the names systemd-logind-varlink.socket's Symlinks=
// gives the socket in its own directory: io.systemd.Shutdown, so a
// client of that interface finds the daemon at systemd's path. The
// socket unit's other two, in /run/varlink/registry, are not made: no
// part of slinit manages that directory.
var varlinkAliases = []string{"io.systemd.Shutdown"}

// linkAliases makes each alias a symlink to the socket, beside it, in
// the directory checkSocketDir accepted (ours, written by no one else).
// A symlink already pointing at the socket is taken over; anything else
// there is left alone and logged. Not fatal: the socket itself serves.
func (s *varlinkServer) linkAliases(sock string) {
	for _, name := range varlinkAliases {
		a := filepath.Join(filepath.Dir(sock), name)
		if fi, err := os.Lstat(a); err == nil {
			if target, rerr := os.Readlink(a); rerr != nil || fi.Mode().Type() != os.ModeSymlink || target != sock {
				fmt.Fprintf(os.Stderr, "slinit-logind: varlink: %s exists and is not a symlink to %s; left alone\n", a, sock)
				continue
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "slinit-logind: varlink: %s: %v\n", a, err)
			continue
		} else if err := os.Symlink(sock, a); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-logind: varlink: %s: %v\n", a, err)
			continue
		}
		s.aliases = append(s.aliases, a)
	}
}

func (s *varlinkServer) serve() {
	s.accepting.Lock()
	defer s.accepting.Unlock()
	for {
		c, err := s.l.AcceptUnix()
		if err != nil {
			if unixsock.Ended(err) {
				return
			}
			// EMFILE and the like: back off instead of spinning, and
			// say so once in a while, not ten times a second.
			if ok, n := s.acceptLog.allow(time.Now()); ok {
				fmt.Fprintf(os.Stderr, "slinit-logind: varlink accept: %v%s\n", err, suppressedNote(n))
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		peer, err := peerCred(c)
		if err != nil {
			s.refused.Close(c, nil)
			continue
		}
		// Over a cap the connection is closed without a word, as
		// sd-varlink closes it (ETOOMANYREFS): there is no call yet to
		// answer, and a reply would be work done for the flood.
		if why := s.admit(peer.uid); why != "" {
			s.refused.Close(c, nil)
			if ok, n := s.refuseLog.allow(time.Now()); ok {
				fmt.Fprintf(os.Stderr, "slinit-logind: varlink: refusing connections: %s%s\n", why, suppressedNote(n))
			}
			continue
		}
		if peer.uid != 0 {
			limitSendBuffer(c)
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			// Its place is taken for as long as it is open.
			defer unixsock.CloseConnFunc(c, func() { s.release(peer.uid) })
			s.handle(c, peer)
		}()
	}
}

// varlinkUserSendBuffer is SO_SNDBUF for a peer that is not root. A
// List reply can be large, and what a peer does not read waits in the
// kernel's send buffer for this socket, about 208 KiB by default, until
// the write deadline closes the connection; across the 4096 connections
// the total cap allows that is some 850 MB of kernel memory. A reader
// that keeps up loses nothing to a smaller buffer: the writer refills it
// as the peer reads. The kernel doubles the value it is given.
const varlinkUserSendBuffer = 16 << 10

// limitSendBuffer shrinks c's send buffer; best effort.
func limitSendBuffer(c *net.UnixConn) {
	raw, err := c.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		_ = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_SNDBUF, varlinkUserSendBuffer)
	})
}

func suppressedNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" (%d more since the last report)", n)
}

// admit takes a connection slot for uid, or says why there is none:
// every slot is taken (root's reserve included, for root), or every
// slot but root's reserve is taken, or uid has its share.
func (s *varlinkServer) admit(uid uint32) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.total >= s.maxConns {
		return fmt.Sprintf("%d connections open, the most there may be", s.total)
	}
	if uid != 0 {
		if s.total >= s.maxConns-s.rootReserve {
			return fmt.Sprintf("%d connections open, the rest are kept for root (uid %d refused)", s.total, uid)
		}
		if s.conns[uid] >= varlinkPerUIDMax {
			return fmt.Sprintf("uid %d has %d open, its share", uid, s.conns[uid])
		}
		s.conns[uid]++
	}
	s.total++
	return ""
}

func (s *varlinkServer) release(uid uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total--
	if uid == 0 {
		return
	}
	if s.conns[uid]--; s.conns[uid] <= 0 {
		delete(s.conns, uid)
	}
}

func peerCred(c *net.UnixConn) (*varlinkPeer, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return nil, err
	}
	var cred *unix.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	if cerr != nil {
		return nil, cerr
	}
	return &varlinkPeer{uid: cred.Uid, pid: cred.Pid, conn: c}, nil
}

// handle serves one connection until the peer closes it, breaks the
// protocol or stalls. A panic in a method ends the connection, not the
// daemon.
func (s *varlinkServer) handle(c *net.UnixConn, peer *varlinkPeer) {
	s.opened(c)
	defer s.closed(c)
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "slinit-logind: varlink: panic serving uid %d pid %d: %v\n%s",
				peer.uid, peer.pid, r, debug.Stack())
		}
	}()
	// A small buffer: every connection holds one, idle or not, and a
	// longer message is gathered from it chunk by chunk, up to the limit.
	limit := varlinkMaxMessage
	if peer.uid != 0 {
		limit = varlinkMaxMessageUser
	}
	size := 4 << 10
	if limit+1 < size {
		size = limit + 1
	}
	br := bufio.NewReaderSize(unixsock.StreamReader(c, &s.sentFDs), size)
	for {
		s.armRead(c)
		msg, err := readVarlinkMessage(br, limit)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				s.m.dbgf("varlink: closing connection of uid %d pid %d: %v", peer.uid, peer.pid, err)
			}
			return
		}
		call, err := parseVarlinkCall(msg)
		if err != nil {
			// sd-varlink drops a connection that breaks the protocol:
			// there is no call to answer.
			s.m.dbgf("varlink: protocol error from uid %d pid %d: %v", peer.uid, peer.pid, err)
			return
		}
		call.peer = peer
		out := s.dispatch(call)
		if call.Oneway {
			continue
		}
		out, release := s.reserveStream(peer, out)
		// One deadline for every reply to the call: a peer that reads
		// a stream slowly holds its own connection for at most
		// varlinkWriteTimeout, and nothing else, since the replies
		// were built before (varlinkStreamMethod).
		s.armWrite(c)
		err = writeFrames(c, out)
		release()
		if err != nil {
			return
		}
	}
}

func writeFrames(c net.Conn, out [][]byte) error {
	for _, frame := range out {
		if _, err := c.Write(frame); err != nil {
			return err
		}
	}
	return nil
}

// reserveStream counts a stream of replies for a peer that is not root
// against varlinkStreamBudget until release is called, once they are
// written. Over the budget the replies are replaced by an ENOBUFS error.
// A single reply is not counted: it is small, as every reply but a
// List stream is.
func (s *varlinkServer) reserveStream(peer *varlinkPeer, out [][]byte) ([][]byte, func()) {
	if peer.uid == 0 || len(out) < 2 {
		return out, func() {}
	}
	var n int64
	for _, f := range out {
		n += int64(len(f))
	}
	s.mu.Lock()
	if s.streamBytes+n > varlinkStreamBudget {
		held := s.streamBytes
		s.mu.Unlock()
		s.m.dbgf("varlink: list of %d bytes for uid %d pid %d refused: %d bytes held for peers not reading", n, peer.uid, peer.pid, held)
		b, _ := json.Marshal(vlSystemError(unix.ENOBUFS).frame())
		return [][]byte{append(b, 0)}, func() {}
	}
	s.streamBytes += n
	s.mu.Unlock()
	return out, func() {
		s.mu.Lock()
		s.streamBytes -= n
		s.mu.Unlock()
	}
}

var errVarlinkTooLarge = errors.New("message too large")

// readVarlinkMessage returns the next message, without its NUL. A
// message longer than max is an error: there is no way to resync on a
// stream once its frame has been lost.
func readVarlinkMessage(br *bufio.Reader, max int) ([]byte, error) {
	var msg []byte
	for {
		chunk, err := br.ReadSlice(0)
		if len(msg)+len(chunk) > max+1 {
			return nil, errVarlinkTooLarge
		}
		msg = append(msg, chunk...)
		switch {
		case err == nil:
			return msg[:len(msg)-1], nil
		case errors.Is(err, bufio.ErrBufferFull):
			// More than max bytes and still no NUL.
			if len(msg) > max {
				return nil, errVarlinkTooLarge
			}
			continue
		case errors.Is(err, io.EOF) && len(msg) > 0:
			return nil, io.ErrUnexpectedEOF
		default:
			return nil, err
		}
	}
}

// parseVarlinkCall reads a call the way sd-varlink does: an object with
// a string "method", an object or null "parameters" and boolean flags,
// at most one of them true, and nothing else.
func parseVarlinkCall(msg []byte) (*varlinkCall, error) {
	if err := checkJSONShape(msg, varlinkMaxValues, varlinkMaxDepth); err != nil {
		return nil, err
	}
	var top map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(msg))
	if err := dec.Decode(&top); err != nil {
		return nil, err
	}
	if top == nil {
		return nil, errors.New("message is not an object")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data after the message")
	}
	c := &varlinkCall{}
	for k, v := range top {
		switch k {
		case "method":
			if err := json.Unmarshal(v, &c.Method); err != nil || c.Method == "" {
				return nil, errors.New("method is not a string")
			}
		case "parameters":
			if isJSONNull(v) {
				continue
			}
			if !bytes.HasPrefix(bytes.TrimLeft(v, " \t\r\n"), []byte("{")) {
				return nil, errors.New("parameters is not an object")
			}
			if err := json.Unmarshal(v, &c.Params); err != nil {
				return nil, err
			}
		case "oneway", "more", "upgrade":
			var b bool
			if err := json.Unmarshal(v, &b); err != nil {
				return nil, fmt.Errorf("%s is not a boolean", k)
			}
			switch k {
			case "oneway":
				c.Oneway = b
			case "more":
				c.More = b
			default:
				c.Upgrade = b
			}
		default:
			return nil, fmt.Errorf("unknown field %s", logQuote(k))
		}
	}
	if c.Method == "" {
		return nil, errors.New("no method")
	}
	n := 0
	for _, b := range []bool{c.Oneway, c.More, c.Upgrade} {
		if b {
			n++
		}
	}
	if n > 1 {
		return nil, errors.New("more than one of oneway, more and upgrade")
	}
	return c, nil
}

// checkJSONShape bounds the work a message can make before it is
// decoded: at most maxValues object members and array elements in all,
// nested at most maxDepth deep. One pass over the bytes, no allocation;
// whether it is valid JSON is the decoder's to say.
func checkJSONShape(msg []byte, maxValues, maxDepth int) error {
	depth, values := 0, 0
	inString, escaped := false, false
	for _, b := range msg {
		if inString {
			switch {
			case escaped:
				escaped = false
			case b == '\\':
				escaped = true
			case b == '"':
				inString = false
			}
			continue
		}
		switch b {
		case '"':
			inString = true
		case '{', '[':
			if depth++; depth > maxDepth {
				return fmt.Errorf("nested deeper than %d", maxDepth)
			}
			// The first value of a container; the rest follow commas.
			values++
		case '}', ']':
			depth--
		case ',':
			values++
		}
		if values > maxValues {
			return fmt.Errorf("more than %d values", maxValues)
		}
	}
	return nil
}

// logQuote is a peer's string for a log line: quoted, so a newline in
// it cannot start a line of its own, and cut short.
func logQuote(s string) string {
	const max = 128
	if len(s) > max {
		return fmt.Sprintf("%q...", s[:max])
	}
	return fmt.Sprintf("%q", s)
}

func isJSONNull(v json.RawMessage) bool {
	return string(bytes.TrimSpace(v)) == "null"
}

// dispatch runs a call and returns the replies, framed.
//
// "more" is accepted and answered with a single reply for a method that
// does not stream, as sd-varlink answers it: the reply simply has no
// "continues". A streaming method's replies all carry "continues" but
// the last (varlinkStreamMethod). "upgrade" is refused as sd-varlink
// refuses it for a method that does not support it.
//
// A oneway call to a streaming method is not run: its replies would be
// thrown away, and without a reply to write there is nothing to slow a
// peer down that sends one List call after another.
func (s *varlinkServer) dispatch(c *varlinkCall) [][]byte {
	var reply map[string]any
	var stream []any
	streaming := false
	var verr *varlinkError
	fn, ok := s.methods[c.Method]
	sfn, sok := s.streams[c.Method]
	switch {
	case !ok && !sok:
		verr = unknownMethod(c.Method)
	case c.Upgrade:
		verr = vlError(vlErrNotSupported)
	case sok && c.Oneway:
		return nil
	case sok:
		// The slot is held until the replies are framed too: building
		// the list shares its strings and is cheap, marshalling it is
		// what costs memory (inhibitors' Who and Why, escaped).
		varlinkListSlots <- struct{}{}
		defer func() { <-varlinkListSlots }()
		stream, verr = sfn(c)
		streaming = true
		if verr == nil && !c.More && len(stream) != 1 {
			verr = vlError(vlErrExpectedMore)
		}
	default:
		reply, verr = fn(c)
	}
	if verr == nil && streaming {
		limit := int64(-1)
		if c.peer.uid != 0 {
			limit = s.streamBudgetLeft()
		}
		out, ok := frameStream(stream, c.More, limit)
		if !ok {
			s.m.dbgf("varlink: list for uid %d pid %d refused: over the %d bytes left for peers that are not root", c.peer.uid, c.peer.pid, limit)
			b, _ := json.Marshal(vlSystemError(unix.ENOBUFS).frame())
			return [][]byte{append(b, 0)}
		}
		return out
	}
	var out map[string]any
	if verr != nil {
		params := verr.Params
		if params == nil {
			params = map[string]any{}
		}
		out = map[string]any{"error": verr.Name, "parameters": params}
		// The method and the parameters an error names come from the
		// peer: quoted, and the parameters as JSON, which escapes
		// newlines too.
		pj, _ := json.Marshal(params)
		if len(pj) > 256 {
			pj = append(pj[:256:256], "..."...)
		}
		s.m.dbgf("varlink: %s from uid %d pid %d: %s %s", logQuote(c.Method), c.peer.uid, c.peer.pid, verr.Name, pj)
	} else {
		if reply == nil {
			reply = map[string]any{}
		}
		out = map[string]any{"parameters": reply}
	}
	b, err := json.Marshal(out)
	if err != nil {
		b, _ = json.Marshal(map[string]any{"error": vlErrSystem, "parameters": map[string]any{"errno": int(unix.EIO)}})
	}
	return [][]byte{append(b, 0)}
}

// vlStreamReply is one reply of a stream.
type vlStreamReply struct {
	Parameters any  `json:"parameters"`
	Continues  bool `json:"continues,omitempty"`
}

// frameStream frames a streaming method's replies: with more, every one
// but the last continues, and no reply at all is sent as {}, which is
// what sd-varlink sends for an empty stream (a reply without
// parameters, which a client reads as empty ones).
//
// limit, when not negative, bounds the framed size: past it framing
// stops and ok is false, so a list too big for a peer's budget costs no
// more than the budget to find out. HTML characters are not escaped
// (<, > and & would take six bytes each): this is not HTML.
func frameStream(replies []any, more bool, limit int64) (out [][]byte, ok bool) {
	if len(replies) == 0 {
		return [][]byte{[]byte("{}\x00")}, true
	}
	out = make([][]byte, 0, len(replies))
	var total int64
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for i, r := range replies {
		buf.Reset()
		if err := enc.Encode(vlStreamReply{Parameters: r, Continues: more && i < len(replies)-1}); err != nil {
			// The replies are this daemon's own structs; this cannot
			// happen, and a half stream would be worse than an error.
			b, _ := json.Marshal(map[string]any{"error": vlErrSystem, "parameters": map[string]any{"errno": int(unix.EIO)}})
			return [][]byte{append(b, 0)}, true
		}
		b := buf.Bytes()
		b = b[:len(b)-1] // Encode ends with a newline
		total += int64(len(b)) + 1
		if limit >= 0 && total > limit {
			return nil, false
		}
		f := make([]byte, len(b)+1)
		copy(f, b)
		out = append(out, f)
	}
	return out, true
}

// streamBudgetLeft is how much one list for a peer that is not root may
// take: what the replies not yet written leave of varlinkStreamBudget,
// and at most a slot's share of it (8 MiB, some ten thousand sessions).
func (s *varlinkServer) streamBudgetLeft() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	left := varlinkStreamBudget - s.streamBytes
	// A share of the budget per build slot: the slots frame at the same
	// time, and what they frame is held until it is written or refused.
	if share := varlinkStreamBudget / int64(cap(varlinkListSlots)); left > share {
		left = share
	}
	if left < 0 {
		left = 0
	}
	return left
}

// unknownMethod: InterfaceNotFound for an interface this server does not
// have, as the Varlink specification says; MethodNotFound for a method
// it does not have in one it does.
func unknownMethod(method string) *varlinkError {
	iface := ""
	if i := strings.LastIndexByte(method, '.'); i > 0 {
		iface = method[:i]
	}
	if _, ok := varlinkInterfaces[iface]; iface != "" && !ok {
		return &varlinkError{Name: vlErrInterfaceNotFound, Params: map[string]any{"interface": iface}}
	}
	return &varlinkError{Name: vlErrMethodNotFound, Params: map[string]any{"method": method}}
}

// noParams refuses any parameter, for the calls that take none.
func noParams(c *varlinkCall) *varlinkError {
	for k := range c.Params {
		return vlInvalidParameter(k)
	}
	return nil
}

func (s *varlinkServer) getInfo(c *varlinkCall) (map[string]any, *varlinkError) {
	if verr := noParams(c); verr != nil {
		return nil, verr
	}
	ifaces := make([]string, 0, len(varlinkInterfaces))
	for name := range varlinkInterfaces {
		ifaces = append(ifaces, name)
	}
	sort.Strings(ifaces)
	return map[string]any{
		"vendor":     "Sunlight Linux",
		"product":    "slinit-logind",
		"version":    version,
		"url":        "https://github.com/sunlightlinux/slinit",
		"interfaces": ifaces,
	}, nil
}

func (s *varlinkServer) getInterfaceDescription(c *varlinkCall) (map[string]any, *varlinkError) {
	var name string
	for k, v := range c.Params {
		if k != "interface" {
			return nil, vlInvalidParameter(k)
		}
		if err := json.Unmarshal(v, &name); err != nil {
			return nil, vlInvalidParameter("interface")
		}
	}
	if name == "" {
		return nil, vlInvalidParameter("interface")
	}
	desc, ok := varlinkInterfaces[name]
	if !ok {
		return nil, &varlinkError{Name: vlErrInterfaceNotFound, Params: map[string]any{"interface": name}}
	}
	return map[string]any{"description": desc}, nil
}

// varlinkInterfaces are the interface descriptions GetInterfaceDescription
// hands out, in the Varlink IDL. io.systemd.Login lists what this server
// implements of systemd's interface: session registration, the four
// List calls and the errors they return, with systemd's names, types
// and comments.
var varlinkInterfaces = map[string]string{
	"org.varlink.service": `# The Varlink Service Interface is provided by every varlink service. It
# describes the service and the interfaces it implements.
interface org.varlink.service

# Get a list of all the interfaces a service provides and information
# about the implementation.
method GetInfo() -> (
	vendor: string,
	product: string,
	version: string,
	url: string,
	interfaces: []string
)

# Get the description of an interface that is implemented by this service.
method GetInterfaceDescription(interface: string) -> (description: string)

# The requested interface was not found.
error InterfaceNotFound (interface: string)

# The requested method was not found
error MethodNotFound (method: string)

# The interface defines the requested method, but the service does not
# implement it.
error MethodNotImplemented (method: string)

# One of the passed parameters is invalid.
error InvalidParameter (parameter: string)

# Client is denied access
error PermissionDenied ()

# Method is expected to be called with 'more' set to true, but wasn't
error ExpectedMore ()
`,
	"io.systemd.Login": `# APIs for managing login sessions.
interface io.systemd.Login

# Process identifier
type ProcessId (
	# Numeric UNIX PID value
	pid: int,
	# 64bit inode number of pidfd if known
	pidfdId: ?int,
	# Boot ID of the system the inode number belongs to
	bootId: ?string
)

# Dual timestamp
type Timestamp (
	# Timestamp in µs in the CLOCK_REALTIME clock (wallclock)
	realtime: ?int,
	# Timestamp in µs in the CLOCK_MONOTONIC clock
	monotonic: ?int
)

# Various types of sessions
type SessionType (
	unspecified,
	tty,
	x11,
	wayland,
	mir,
	web
)

# Various classes of sessions
type SessionClass (
	# Regular user sessions
	user,
	# Session of the root user that shall be open for login from earliest moment on, and not be delayed for /run/nologin
	user_early,
	# Regular user session whose home directory is not available right now, but will be later, at which point the session class can be upgraded to 'user'
	user_incomplete,
	# A user session that doesn't pull in the per-user service manager
	user_light,
	# The combination of user_early and user_light
	user_early_light,
	# Display manager greeter screen used for login
	greeter,
	# Similar, but a lock screen
	lock_screen,
	# Background session (that has no TTY, VT, Seat)
	background,
	# Similar, but for which no service manager is invoked
	background_light,
	# The special session of the service manager
	manager,
	# The special session of the service manager for the root user
	manager_early
)

# Configuration aspects of a session (suitable for reuse as creation input)
type SessionContext (
	# Numeric UNIX UID of the user owning this session
	UID: int,
	# PID of the session leader
	PID: ?ProcessId,
	# The type of the session
	Type: SessionType,
	# The class of the session
	Class: SessionClass,
	# PAM service name
	Service: ?string,
	# Desktop identifier
	Desktop: ?string,
	# Seat this session is assigned to
	Seat: ?string,
	# Virtual terminal number of the session, if applicable
	VTNr: ?int,
	# TTY device of the session
	TTY: ?string,
	# X11 display of the session
	Display: ?string,
	# Whether this is a remote session
	Remote: ?bool,
	# Remote host, if this is a remote session
	RemoteHost: ?string,
	# Remote user, if this is a remote session
	RemoteUser: ?string,
	# Device paths this session has special access to
	ExtraDeviceAccess: ?[]string
)

# Runtime state and dynamic information of a session
type SessionRuntime (
	# The session identifier
	Id: string,
	# systemd scope unit name
	Scope: ?string,
	# Audit session ID
	Audit: ?int,
	# The session timestamps
	Timestamp: ?Timestamp,
	# Current state of the session
	State: string,
	# Whether the session is active (i.e. in the foreground)
	Active: bool,
	# Whether the session is idle
	IdleHint: bool,
	# Timestamp when the session went idle, only present when IdleHint is true
	IdleSinceHint: ?Timestamp,
	# Whether the session is currently locked
	LockedHint: bool,
	# Whether this session class supports idle tracking
	CanIdle: bool,
	# Whether this session class supports locking
	CanLock: bool
)

# Allocates a new session. Only root may call it.
method CreateSession(
	# Numeric UNIX UID of the user owning this session
	UID: int,
	# PID of the session leader; the caller when null
	PID: ?ProcessId,
	# The type of the session
	Type: SessionType,
	# The class of the session
	Class: SessionClass,
	# PAM service name
	Service: ?string,
	# Desktop identifier
	Desktop: ?string,
	# Seat this session is assigned to
	Seat: ?string,
	# Virtual terminal number of the session, if applicable
	VTNr: ?int,
	# TTY device of the session
	TTY: ?string,
	# X11 display of the session
	Display: ?string,
	# Whether this is a remote session
	Remote: ?bool,
	# Remote host, if this is a remote session
	RemoteHost: ?string,
	# Remote user, if this is a remote session
	RemoteUser: ?string,
	# IDs of udev "xaccess-<ID>" device tags this session has special access to
	ExtraDeviceAccess: ?[]string
) -> (
	# The identifier string of the session of the user.
	Id: string,
	# The runtime path ($XDG_RUNTIME_DIR) of the user.
	RuntimePath: string,
	# The original UID of this session.
	UID: int,
	# The seat this session has been assigned to
	Seat: ?string,
	# The virtual terminal number the session has been assigned to
	VTNr: ?int,
	# The assigned session type
	Type: SessionType,
	# The assigned session class
	Class: SessionClass
)

# Releases an existing session. Refused unless it comes from the session to release itself.
method ReleaseSession(
	# The identifier string of the session to release. If unspecified or 'self', the caller's session.
	Id: ?string
) -> ()

# Lists current sessions. If an Id or PID filter is provided, returns the single matching session; otherwise streams all current sessions (requires the 'more' flag).
# [Supports 'more' flag]
method ListSessions(
	# If non-null, the identifier string of a session to look up. Supports the special names 'self' and 'auto' which resolve to the caller's session.
	Id: ?string,
	# If non-null, return the session containing the process with this PID. If both Id and PID are specified they must reference the same session, otherwise NoSuchSession is returned.
	PID: ?ProcessId
) -> (
	# Configuration of the session
	context: SessionContext,
	# Runtime information of the session
	runtime: SessionRuntime
)

# Configuration aspects of a user
type UserContext (
	# Numeric UNIX UID
	UID: int,
	# Numeric UNIX GID
	GID: int,
	# User name
	Name: string,
	# Whether lingering is enabled for this user
	Linger: bool,
	# Service manager unit name
	Service: ?string,
	# User slice unit name
	Slice: ?string,
	# Path to the user's runtime directory
	RuntimePath: ?string
)

# Runtime state and dynamic information of a user
type UserRuntime (
	# Display session identifier
	Display: ?string,
	# Current state of the user
	State: ?string,
	# Identifiers of sessions belonging to this user
	Sessions: ?[]string,
	# Timestamp when the user was 'started' for the first time
	Timestamp: ?Timestamp,
	# Whether the user is idle
	IdleHint: bool,
	# Timestamp when the user went idle, only present when IdleHint is true
	IdleSinceHint: ?Timestamp
)

# Lists current users. If a UID or PID filter is provided, returns the single matching user; otherwise streams all current users (requires the 'more' flag).
# [Supports 'more' flag]
method ListUsers(
	# If non-null, the UNIX UID of a user to look up.
	UID: ?int,
	# If non-null, return the user owning the cgroup containing the process with this PID. If both UID and PID are specified they must reference the same user, otherwise NoSuchUser is returned.
	PID: ?ProcessId
) -> (
	# Configuration of the user
	context: UserContext,
	# Runtime information of the user
	runtime: UserRuntime
)

# Configuration aspects of a seat
type SeatContext (
	# The seat identifier
	Id: string
)

# Runtime state and dynamic information of a seat
type SeatRuntime (
	# The currently active session on this seat, if any
	ActiveSession: ?string,
	# Identifiers of sessions assigned to this seat
	Sessions: ?[]string,
	# Whether this seat supports text terminal sessions
	CanTTY: bool,
	# Whether this seat supports graphical sessions
	CanGraphical: bool,
	# Whether the seat is idle
	IdleHint: bool,
	# Timestamp when the seat went idle, only present when IdleHint is true
	IdleSinceHint: ?Timestamp
)

# Lists current seats. If an Id filter is provided, returns the single matching seat; otherwise streams all current seats (requires the 'more' flag).
# [Supports 'more' flag]
method ListSeats(
	# If non-null, the identifier string of a seat to look up.
	Id: ?string
) -> (
	# Configuration of the seat
	context: SeatContext,
	# Runtime information of the seat
	runtime: SeatRuntime
)

# Inhibition mode
type InhibitMode (
	# Hard inhibition; blocks the operation entirely
	block,
	# Weak hard inhibition; like block, but the user who set it can override it without polkit authorization
	block_weak,
	# Soft inhibition; delays the operation but ultimately permits it
	delay
)

# Operations that can be inhibited
type InhibitWhat (
	shutdown,
	sleep,
	idle,
	handle_power_key,
	handle_suspend_key,
	handle_hibernate_key,
	handle_lid_switch,
	handle_reboot_key
)

# Configuration aspects of an inhibitor
type InhibitorContext (
	# The inhibitor identifier
	Id: string,
	# What is being inhibited
	What: []InhibitWhat,
	# A human-readable descriptive string of who is taking the inhibition
	Who: ?string,
	# A human-readable descriptive string of why the inhibition is taken
	Why: ?string,
	# The inhibition mode
	Mode: InhibitMode,
	# The UID of the user taking the inhibition
	UID: int
)

# Runtime state and dynamic information of an inhibitor
type InhibitorRuntime (
	# The PID of the process taking the inhibition
	PID: ?ProcessId,
	# The inhibitor timestamps
	Since: ?Timestamp
)

# Lists all current inhibitors.
# [Requires 'more' flag]
method ListInhibitors() -> (
	# Configuration of the inhibitor
	context: InhibitorContext,
	# Runtime information of the inhibitor
	runtime: InhibitorRuntime
)

# No session by this name found
error NoSuchSession ()

# No seat by this name found
error NoSuchSeat ()

# No user by this UID found
error NoSuchUser ()

# No inhibitor found
error NoSuchInhibitor ()

# Process already member of a session
error AlreadySessionMember ()

# The specified virtual terminal (VT) is already taken by another session
error VirtualTerminalAlreadyTaken ()

# Maximum number of sessions reached
error TooManySessions ()

# Failed to allocate a unit for the session
error UnitAllocationFailed ()

# The session leader process does not have a pidfd
error NoSessionPIDFD ()
`,
	"io.systemd.Shutdown": `# APIs for shutting down or rebooting the system.
interface io.systemd.Shutdown

# Power off the system
method PowerOff(
	# Controls whether interactive authentication (via polkit) shall be allowed. If unspecified defaults to false.
	allowInteractiveAuthentication: ?bool,
	# Skip active inhibitors and force the operation
	skipInhibitors: ?bool
) -> ()

# Reboot the system
method Reboot(
	# Controls whether interactive authentication (via polkit) shall be allowed. If unspecified defaults to false.
	allowInteractiveAuthentication: ?bool,
	# Skip active inhibitors and force the operation
	skipInhibitors: ?bool
) -> ()

# Halt the system
method Halt(
	# Controls whether interactive authentication (via polkit) shall be allowed. If unspecified defaults to false.
	allowInteractiveAuthentication: ?bool,
	# Skip active inhibitors and force the operation
	skipInhibitors: ?bool
) -> ()

# Reboot the system via kexec
method KExec(
	# Controls whether interactive authentication (via polkit) shall be allowed. If unspecified defaults to false.
	allowInteractiveAuthentication: ?bool,
	# Skip active inhibitors and force the operation
	skipInhibitors: ?bool
) -> ()

# Reboot userspace only
method SoftReboot(
	# Controls whether interactive authentication (via polkit) shall be allowed. If unspecified defaults to false.
	allowInteractiveAuthentication: ?bool,
	# Skip active inhibitors and force the operation
	skipInhibitors: ?bool
) -> ()

# Another shutdown or sleep operation is already in progress
error AlreadyInProgress ()

# Operation denied due to active block inhibitor
error BlockedByInhibitor (
	# Who is holding the inhibitor
	who: ?string,
	# Why the inhibitor is held
	why: ?string
)
`,
	"io.systemd.service": `# An interface to control basic properties of systemd services.
interface io.systemd.service

# Checks if the service is running.
method Ping() -> ()

# Reloads configuration files.
method Reload(
	# Controls whether interactive authentication (via polkit) shall be allowed. If unspecified defaults to false.
	allowInteractiveAuthentication: ?bool
) -> ()

# Sets the maximum log level.
method SetLogLevel(
	# The maximum log level, using BSD syslog log level integers.
	level: ?int
) -> ()

# Gets the maximum log level.
method GetLogLevel() -> (
	# The current maximum log level, using BSD syslog level integers.
	level: int
)

# Get current environment block.
method GetEnvironment() -> (
	# Returns the current environment block, i.e. the contents of environ[].
	environment: ?[]string
)

# Returned if the environment block is currently not in a valid state.
error InconsistentEnvironment ()
`,
}
