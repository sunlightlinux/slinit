package control

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// The read-only control socket lets an unprivileged user ask the system
// manager how the boot went — `slinitctl boot-time` and `analyze` as a
// normal user, the way `systemd-analyze time` reads the system manager
// over D-Bus. The main control socket stays 0600: everything that can
// change the system lives there.
//
// What a read-only peer may ask is a closed list, answered by its own
// small loop rather than by Connection.dispatch, so a command added to
// the main socket can never become reachable here by omission:
//
//   - CmdQueryVersion, for the client's handshake;
//   - CmdBootTime, with every PID zeroed (with /proc mounted
//     hidepid=2 a user cannot see other users' PIDs; this socket must
//     not hand them out);
//   - CmdFindService (a loaded service, never a load), and for its
//     handle CmdServiceStatus5 (no PID) and CmdQueryDescription (since
//     4.14.0): slinitctl --system status NAME for a user, as
//     systemctl status shows any user a unit's state and description;
//   - CmdListServices, PIDs zeroed, and CmdListServices5, which carries
//     none (since 4.14.0): each service's name, state, target state,
//     type, flags and how it last stopped - what slinitctl --system
//     list, list --failed, status and is-system-running print, and what
//     systemctl list-units shows any user. Nothing names a command
//     line, an environment, a log line or a file: those stay on the
//     main socket.
//
// Anything else is answered RplyBadReq and the connection closed. The
// socket is world-connectable and PID 1 serves it, so it is bounded:
// at most roMaxConns at once (more are closed on accept), and each one
// lives at most roConnLifetime whatever it does.

// ReadOnlySocketPath derives the read-only socket's path from the main
// control socket's: /run/slinit.socket → /run/slinit-ro.socket.
func ReadOnlySocketPath(sockPath string) string {
	if base, ok := strings.CutSuffix(sockPath, ".socket"); ok {
		return base + "-ro.socket"
	}
	return sockPath + ".ro"
}

const roMaxConns = 16

// roMaxPerUID: one user may hold at most this many of the roMaxConns
// connections, so reconnecting in a loop cannot lock the others out.
var roMaxPerUID = 4 // a variable for the tests

// roMaxRequests: what one connection may ask before it is closed. A
// slinitctl report asks two or three things; a peer pipelining list
// requests made PID 1 encode its whole service list under the graph lock
// for each, as fast as the socket took them.
const roMaxRequests = 8

// roListTTL: an encoded list, or boot report, is reused for this long,
// by every peer, so a flood of requests costs one encode under the graph
// lock per interval, not one per request.
const roListTTL = 250 * time.Millisecond

var roConnLifetime = 5 * time.Second

// listenUnixWorld creates a Unix socket any local user can connect to.
// The umask is set so bind() creates it 0666 directly; the chmod after
// covers a filesystem that applies the umask differently.
func listenUnixWorld(path string) (net.Listener, error) {
	old := syscall.Umask(0111)
	listener, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	ul := listener.(*net.UnixListener)
	// closeROListener removes the path itself: its close may end later,
	// when the path is another socket's.
	ul.SetUnlinkOnClose(false)
	unixsock.RefuseFDs(ul)
	if err := os.Chmod(path, 0o666); err != nil {
		os.Remove(path)
		listener.Close()
		return nil, err
	}
	return listener, nil
}

// startReadOnly binds the read-only socket and starts its accept loop.
// Caller holds no lock; s.ctx is set.
func (s *Server) startReadOnly(stopCh chan struct{}) error {
	path := s.ROSockPath
	if SocketActive(path) {
		return fmt.Errorf("%s: %w", path, ErrSocketActive)
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	ln, err := listenUnixWorld(path)
	if err != nil {
		return err
	}
	s.roListener = ln
	if s.roSlots == nil {
		s.roSlots = make(chan struct{}, roMaxConns)
	}
	s.wg.Add(1)
	s.acceptWg.Add(1)
	done := make(chan struct{})
	s.roDone = done
	crashguard.Go("control.startReadOnly/roAcceptLoop", func() {
		defer close(done)
		s.roAcceptLoop(ln, stopCh)
	})
	s.logger.Info("Read-only control socket listening on %s", path)
	return nil
}

// roCloseWait is how long closing the read-only listener may take.
const roCloseWait = time.Second

// closeROListener removes the read-only socket and closes its listener, once
// its accept loop, told to stop by its caller, has ended.
func (s *Server) closeROListener() {
	if s.roListener == nil {
		return
	}
	os.Remove(s.ROSockPath)
	_ = s.roListener.(*net.UnixListener).SetDeadline(time.Unix(1, 0)) // Accept returns
	done := s.roDone
	unixsock.CloseWithin(s.roListener, func() { <-done }, roCloseWait)
}

// stopReadOnly closes the read-only listener and every open read-only
// connection. Their goroutines are counted in s.wg.
func (s *Server) stopReadOnly() {
	s.closeROListener()
	// Their goroutines close them.
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.roConns {
		_ = c.SetDeadline(time.Unix(1, 0))
	}
}

func (s *Server) roAcceptLoop(ln net.Listener, stopCh chan struct{}) {
	defer s.wg.Done()
	defer s.acceptWg.Done()
	var delay time.Duration
	var logged time.Time
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-s.ctx.Done():
				return
			case <-stopCh:
				return
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if time.Since(logged) >= acceptErrorReport {
				logged = time.Now()
				s.logger.Error("Read-only control socket accept error: %v", err)
			}
			if delay == 0 {
				delay = 5 * time.Millisecond
			} else if delay *= 2; delay > time.Second {
				delay = time.Second
			}
			time.Sleep(delay)
			continue
		}
		delay = 0
		uid, uidOK := peerUID(conn)
		s.mu.Lock()
		if uidOK && s.roPerUID[uid] >= roMaxPerUID {
			s.mu.Unlock()
			s.roRefused.Close(conn, stopCh) // this user holds their share already
			continue
		}
		s.mu.Unlock()
		select {
		case s.roSlots <- struct{}{}:
		default:
			// Full: refuse rather than queue. A user holding every slot
			// costs the others a retry; it cannot cost PID 1 its fds.
			s.roRefused.Close(conn, stopCh)
			continue
		}
		s.mu.Lock()
		// Stop closes stopCh, then the listener, then the connections it
		// finds in roConns. One accepted just before the listener closed
		// was registered after that sweep, was closed by nobody, and Stop
		// waited out its whole lifetime in wg.Wait. Checked under the
		// lock the sweep takes: either the sweep sees this connection, or
		// this sees the stop.
		select {
		case <-stopCh:
			s.mu.Unlock()
			<-s.roSlots
			s.roRefused.Close(conn, stopCh)
			return
		default:
		}
		if s.roConns == nil {
			s.roConns = make(map[net.Conn]struct{})
		}
		s.roConns[conn] = struct{}{}
		// Under the lock: a stop shortens it.
		_ = conn.SetDeadline(time.Now().Add(roConnLifetime))
		if uidOK {
			if s.roPerUID == nil {
				s.roPerUID = make(map[uint32]int)
			}
			s.roPerUID[uid]++
		}
		s.mu.Unlock()
		s.wg.Add(1)
		crashguard.Go("control.roAcceptLoop", func() {
			defer s.wg.Done()
			serveReadOnly(s, conn)
			s.mu.Lock()
			delete(s.roConns, conn)
			s.mu.Unlock()
			// Its place is taken for as long as it is open.
			unixsock.CloseConnFunc(conn, func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				if uidOK {
					if s.roPerUID[uid]--; s.roPerUID[uid] <= 0 {
						delete(s.roPerUID, uid)
					}
				}
				<-s.roSlots
			})
		})
	}
}

// serveReadOnly answers the read-only command set until the peer hangs
// up, sends anything else, or the connection's lifetime runs out.
// Its caller sets the deadline.
func serveReadOnly(s *Server, conn net.Conn) {
	// Anyone may connect here and nothing on this socket changes
	// anything: a panic in this package's own code while answering ends
	// the connection (the caller closes it), not PID 1. Not so on the
	// control socket, whose peer is root and whose handlers change the
	// service set in several steps: a panic there is PID 1's crash.
	// No lock taken while answering outlives a panic: the cache's is
	// unlocked by a defer (roListCache.get), and s.mu is taken only by
	// the accept loop, around this function.
	defer crashguard.Serving("a read-only control connection")()
	in := unixsock.StreamReader(conn, &s.roFDs)
	// Handles of this connection's CmdFindService answers: few, since a
	// connection makes at most roMaxRequests requests.
	var handles []service.Service
	byHandle := func(payload []byte) service.Service {
		h, err := DecodeHandle(payload)
		if err != nil || h == 0 || int(h) > len(handles) {
			return nil
		}
		return handles[h-1]
	}
	for n := 0; n < roMaxRequests; n++ {
		cmd, payload, err := ReadPacket(in)
		if err != nil {
			return
		}
		switch cmd {
		case CmdQueryVersion:
			payload := make([]byte, 4)
			binary.LittleEndian.PutUint16(payload[0:], MinCompatVersion)
			binary.LittleEndian.PutUint16(payload[2:], CPVersion)
			if WritePacket(conn, RplyCPVersion, payload) != nil {
				return
			}
		case CmdBootTime:
			if writeReadOnlyCached(conn, s, roKindBootTime, func() []byte {
				return BootTimePackets(EncodeBootTime(readOnlyBootTime(s)))
			}) != nil {
				return
			}
		case CmdListServices:
			crashguard.TestPoint("ro-list")
			if writeReadOnlyList(conn, s, 0, readOnlySvcInfo) != nil {
				return
			}
		case CmdListServices5:
			if writeReadOnlyList(conn, s, 1, EncodeSvcInfo5) != nil {
				return
			}
		case CmdFindService:
			// A loaded service only: nothing is loaded for a peer here
			// (CmdLoadService stays refused), as dinit's FIND.
			name, _, err := DecodeServiceName(payload)
			var svc service.Service
			if err == nil && config.ValidateServiceName(name) == nil {
				svc = s.services.FindService(name, false)
			}
			if svc == nil {
				if WritePacket(conn, RplyNoService, nil) != nil {
					return
				}
				continue
			}
			handles = append(handles, svc)
			reply := make([]byte, 6)
			reply[0] = uint8(svc.State())
			binary.LittleEndian.PutUint32(reply[1:], uint32(len(handles)))
			reply[5] = uint8(svc.TargetState())
			if WritePacket(conn, RplyServiceRecord, reply) != nil {
				return
			}
		case CmdServiceStatus5:
			// State, target, flags, how it last stopped: no PID.
			svc := byHandle(payload)
			if svc == nil {
				_ = WritePacket(conn, RplyBadReq, nil)
				return
			}
			var b []byte
			s.services.WithGraphLock(func() { b = EncodeServiceStatus5(svc) })
			if WritePacket(conn, RplyServiceStatus, b) != nil {
				return
			}
		case CmdQueryDescription:
			svc := byHandle(payload)
			if svc == nil {
				_ = WritePacket(conn, RplyBadReq, nil)
				return
			}
			var b []byte
			s.services.WithGraphLock(func() { b = EncodeServiceName(svc.Record().Description()) })
			if WritePacket(conn, RplyDescription, b) != nil {
				return
			}
		default:
			_ = WritePacket(conn, RplyBadReq, nil)
			return
		}
	}
}

// readOnlyBootTime is the boot-time reply with the PIDs taken out.
func readOnlyBootTime(s *Server) BootTimeInfo {
	var info BootTimeInfo
	s.services.WithGraphLock(func() { info = bootTimeLocked(s.services) })
	for i := range info.Services {
		info.Services[i].PID = 0
	}
	return info
}

// readOnlySvcInfo is the list entry with the PID taken out, as in
// readOnlyBootTime.
func readOnlySvcInfo(svc service.Service) []byte {
	b := EncodeSvcInfo(svc)
	binary.LittleEndian.PutUint32(b[len(b)-4:], 0)
	return b
}

// roListCache keeps the two encoded lists and the boot report for
// roListTTL.
type roListCache struct {
	mu  sync.Mutex
	at  [3]time.Time
	buf [3][]byte
}

// roKindBootTime is the boot report's place in roListCache, after the
// two lists'.
const roKindBootTime = 2

// writeReadOnlyList answers a list command as Connection.writeServiceList
// does: the entries encoded under the graph lock, one RplySvcInfo each,
// then RplyListDone, in one write. kind (0: CmdListServices, 1: v5)
// selects the cached encoding, reused for roListTTL.
func writeReadOnlyList(conn net.Conn, s *Server, kind int, encode func(service.Service) []byte) error {
	return writeReadOnlyCached(conn, s, kind, func() []byte { return encodeReadOnlyList(s, encode) })
}

// writeReadOnlyCached writes the whole reply of kind: the one build made
// less than roListTTL ago, or a new one. The boot report (a walk of
// every service under the graph lock, as the lists are) was built for
// each request until it was cached with them; its uptime is then up to
// roListTTL old.
func writeReadOnlyCached(conn net.Conn, s *Server, kind int, build func() []byte) error {
	_, err := conn.Write(s.roList.get(kind, build))
	return err
}

// get returns the cached reply of kind, built anew when it is older
// than roListTTL. The unlock is deferred: a panic in build is recovered
// by the connection it happened on (serveReadOnly), and the lock must
// not stay behind with it.
func (c *roListCache) get(kind int, build func() []byte) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	buf := c.buf[kind]
	if buf == nil || time.Since(c.at[kind]) > roListTTL {
		buf = build()
		c.buf[kind], c.at[kind] = buf, time.Now()
	}
	return buf
}

// encodeReadOnlyList encodes the whole list reply.
func encodeReadOnlyList(s *Server, encode func(service.Service) []byte) []byte {
	var buf []byte
	s.services.WithGraphLock(func() {
		for _, svc := range s.services.ListServices() {
			info := encode(svc)
			if len(info) > MaxPayloadSize {
				continue // a name too long to frame; the main socket fails on it
			}
			buf = appendPacket(buf, RplySvcInfo, info)
		}
	})
	return appendPacket(buf, RplyListDone, nil)
}
