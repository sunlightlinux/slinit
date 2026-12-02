package process

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// notifySocketRoot is where slinit creates per-service Unix datagram
// sockets the child can use as $NOTIFY_SOCKET. Matches systemd's
// /run/systemd/notify layout (one socket per unit, distinct path). A
// user instance, which cannot write /run/slinit, sets its own
// (SetNotifySocketRoot).
var notifySocketRoot = "/run/slinit/notify"

// SetNotifySocketRoot sets the directory the $NOTIFY_SOCKET sockets are
// created in.
func SetNotifySocketRoot(dir string) { notifySocketRoot = dir }

// NotifySocketHandler is invoked by the listener for each successfully
// parsed sd_notify message. fds is non-nil only when the message had
// SCM_RIGHTS attached (the FDSTORE=1 case).
type NotifySocketHandler interface {
	OnNotify(msg NotifyMessage, fds []*os.File)
}

// NotifySocketListener owns a Unix datagram socket dedicated to one
// service. The child writes sd_notify protocol packets to it; the
// parent's goroutine routes them to the configured handler. Stop()
// closes the socket, drops the on-disk path, and waits for the
// goroutine.
type NotifySocketListener struct {
	path string
	conn *net.UnixConn

	wg     sync.WaitGroup
	stopCh chan struct{}
}

// NewNotifySocketListener creates a Unix datagram socket at
// /run/slinit/notify/<service>.sock. The socket is writable by anyone,
// as systemd's notify socket is: a daemon that starts as root and drops
// to its own user (unbound, rsyslog) sends READY=1 as that user, and a
// socket only the run-as user could write refused it, so the service
// never became ready. Who may send is decided per message instead, from
// the sender's credentials, which SO_PASSCRED makes the kernel attach
// (NotifyMessage.SenderPID). The returned listener is inactive until
// Start is called.
func NewNotifySocketListener(serviceName string, uid, gid uint32) (*NotifySocketListener, error) {
	if err := os.MkdirAll(notifySocketRoot, 0755); err != nil {
		return nil, fmt.Errorf("notify socket dir: %w", err)
	}
	path := filepath.Join(notifySocketRoot, serviceName+".sock")
	// Remove any stale socket from a prior run.
	_ = os.Remove(path)
	addr := &net.UnixAddr{Name: path, Net: "unixgram"}
	conn, err := net.ListenUnixgram("unixgram", addr)
	if err != nil {
		return nil, fmt.Errorf("notify socket bind %s: %w", path, err)
	}
	rc, err := conn.SyscallConn()
	if err == nil {
		var serr error
		err = rc.Control(func(fd uintptr) {
			serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PASSCRED, 1)
		})
		if err == nil {
			err = serr
		}
	}
	if err != nil {
		conn.Close()
		os.Remove(path)
		return nil, fmt.Errorf("notify socket SO_PASSCRED: %w", err)
	}
	if err := os.Chmod(path, 0666); err != nil {
		conn.Close()
		os.Remove(path)
		return nil, fmt.Errorf("notify socket chmod: %w", err)
	}
	if err := os.Chown(path, int(uid), int(gid)); err != nil && !os.IsPermission(err) {
		conn.Close()
		os.Remove(path)
		return nil, fmt.Errorf("notify socket chown: %w", err)
	}
	return &NotifySocketListener{
		path:   path,
		conn:   conn,
		stopCh: make(chan struct{}),
	}, nil
}

// Path returns the on-disk socket path; the caller exports it to the
// child as $NOTIFY_SOCKET.
func (l *NotifySocketListener) Path() string { return l.path }

// Start launches the reader goroutine. Safe to call once.
func (l *NotifySocketListener) Start(handler NotifySocketHandler) {
	l.wg.Add(1)
	go l.readLoop(handler)
}

// Stop tells the reader goroutine to exit, closes the socket, removes
// the on-disk path, and waits for the goroutine. Idempotent.
func (l *NotifySocketListener) Stop() {
	select {
	case <-l.stopCh:
		return // already stopping
	default:
		close(l.stopCh)
	}
	if l.conn != nil {
		l.conn.Close()
	}
	_ = os.Remove(l.path)
	l.wg.Wait()
}

func (l *NotifySocketListener) readLoop(handler NotifySocketHandler) {
	defer l.wg.Done()
	// Recvmsg via raw fd because net.UnixConn does not expose SCM_RIGHTS.
	rawConn, err := l.conn.SyscallConn()
	if err != nil {
		return
	}
	bodyBuf := make([]byte, 4096)
	oobBuf := make([]byte, unix.CmsgSpace(32*4)+unix.CmsgSpace(unix.SizeofUcred))

	for {
		select {
		case <-l.stopCh:
			return
		default:
		}
		var (
			n, oobn int
			recvErr error
		)
		ctlErr := rawConn.Read(func(fd uintptr) bool {
			n, oobn, _, _, recvErr = unix.Recvmsg(int(fd), bodyBuf, oobBuf, unix.MSG_CMSG_CLOEXEC)
			// Net.UnixConn puts the underlying fd in non-blocking mode
			// so it can integrate with the netpoller. When there is no
			// datagram queued Recvmsg returns EAGAIN; tell the runtime
			// to park us on read-readiness and call us back when one
			// actually arrives. Returning true here would treat the
			// EAGAIN as "done" and exit the loop without ever delivering
			// a single packet — the bug this guards against.
			if recvErr == unix.EAGAIN || recvErr == unix.EWOULDBLOCK {
				return false
			}
			return true
		})
		if ctlErr != nil || recvErr != nil {
			// EBADF / EINVAL — socket closed by Stop().
			return
		}
		msg := ParseNotifyMessage(bodyBuf[:n])
		var fds []*os.File
		var fromSelf bool
		if oobn > 0 {
			if cmsgs, err := unix.ParseSocketControlMessage(oobBuf[:oobn]); err == nil {
				for _, cm := range cmsgs {
					if cm.Header.Level == unix.SOL_SOCKET && cm.Header.Type == unix.SCM_CREDENTIALS {
						if cred, err := unix.ParseUnixCredentials(&cm); err == nil {
							msg.SenderPID = int(cred.Pid)
							fromSelf = msg.SenderPID == os.Getpid() && string(bodyBuf[:n]) == syncBarrier
						}
						continue
					}
					if cm.Header.Level != unix.SOL_SOCKET || cm.Header.Type != unix.SCM_RIGHTS {
						continue
					}
					rights, err := unix.ParseUnixRights(&cm)
					if err != nil {
						continue
					}
					for _, fd := range rights {
						fds = append(fds, os.NewFile(uintptr(fd), fmt.Sprintf("fdstore-%d", fd)))
					}
				}
			}
		}
		if fromSelf {
			// Sync's barrier: slinit is no process of the service, and
			// closing the descriptor is the answer.
			for _, f := range fds {
				f.Close()
			}
			continue
		}
		if handler != nil {
			handler.OnNotify(msg, fds)
		}
	}
}

// syncBarrier is Sync's message. Its X_ key (sd_notify leaves X_ keys
// to applications) tells it from a BARRIER=1 a test sends as slinit.
const syncBarrier = "BARRIER=1\nX_SLINIT_SYNC=1"

// Sync waits until the listener has handled every datagram queued on the
// socket before the call, at most timeout; false when it could not tell.
// The barrier is sd_notify_barrier's: a BARRIER=1 carrying the write end
// of a pipe, sent by slinit itself, which the reader closes once it gets
// to it, after everything queued ahead. A listener stopped meanwhile
// drops the queue, the descriptor with it, so Sync returns then too.
func (l *NotifySocketListener) Sync(timeout time.Duration) bool {
	select {
	case <-l.stopCh:
		return false
	default:
	}
	r, w, err := os.Pipe()
	if err != nil {
		return false
	}
	defer r.Close()
	sock, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		w.Close()
		return false
	}
	wrc, err := w.SyscallConn()
	if err == nil {
		cerr := wrc.Control(func(fd uintptr) {
			err = unix.Sendmsg(sock, []byte(syncBarrier), unix.UnixRights(int(fd)),
				&unix.SockaddrUnix{Name: l.path}, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
		})
		if err == nil {
			err = cerr
		}
	}
	unix.Close(sock)
	w.Close()
	if err != nil {
		return false // the socket is gone, or its queue full
	}
	_ = r.SetReadDeadline(time.Now().Add(timeout))
	var b [1]byte
	_, err = r.Read(b[:])
	return errors.Is(err, io.EOF)
}
