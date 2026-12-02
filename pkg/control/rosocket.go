package control

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"time"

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
	if err := os.Chmod(path, 0o666); err != nil {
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
	go s.roAcceptLoop(ln, stopCh)
	s.logger.Info("Read-only control socket listening on %s", path)
	return nil
}

// stopReadOnly closes the read-only listener and every open read-only
// connection. Their goroutines are counted in s.wg.
func (s *Server) stopReadOnly() {
	if s.roListener != nil {
		s.roListener.Close()
		os.Remove(s.ROSockPath)
	}
	s.mu.Lock()
	conns := make([]net.Conn, 0, len(s.roConns))
	for c := range s.roConns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
}

func (s *Server) roAcceptLoop(ln net.Listener, stopCh chan struct{}) {
	defer s.wg.Done()
	defer s.acceptWg.Done()
	var delay time.Duration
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
			s.logger.Error("Read-only control socket accept error: %v", err)
			if delay == 0 {
				delay = 5 * time.Millisecond
			} else if delay *= 2; delay > time.Second {
				delay = time.Second
			}
			time.Sleep(delay)
			continue
		}
		delay = 0
		select {
		case s.roSlots <- struct{}{}:
		default:
			// Full: refuse rather than queue. A user holding every slot
			// costs the others a retry; it cannot cost PID 1 its fds.
			conn.Close()
			continue
		}
		s.mu.Lock()
		if s.roConns == nil {
			s.roConns = make(map[net.Conn]struct{})
		}
		s.roConns[conn] = struct{}{}
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() { <-s.roSlots }()
			serveReadOnly(s, conn)
			s.mu.Lock()
			delete(s.roConns, conn)
			s.mu.Unlock()
			conn.Close()
		}()
	}
}

// serveReadOnly answers the read-only command set until the peer hangs
// up, sends anything else, or the connection's lifetime runs out.
func serveReadOnly(s *Server, conn net.Conn) {
	_ = conn.SetDeadline(time.Now().Add(roConnLifetime))
	for {
		cmd, _, err := ReadPacket(conn)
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
			if WritePacket(conn, RplyBootTime, EncodeBootTime(readOnlyBootTime(s))) != nil {
				return
			}
		case CmdListServices:
			if writeReadOnlyList(conn, s, readOnlySvcInfo) != nil {
				return
			}
		case CmdListServices5:
			if writeReadOnlyList(conn, s, EncodeSvcInfo5) != nil {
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

// writeReadOnlyList answers a list command as Connection.writeServiceList
// does: the entries encoded under the graph lock, one RplySvcInfo each,
// then RplyListDone, in one write.
func writeReadOnlyList(conn net.Conn, s *Server, encode func(service.Service) []byte) error {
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
	buf = appendPacket(buf, RplyListDone, nil)
	_, err := conn.Write(buf)
	return err
}
