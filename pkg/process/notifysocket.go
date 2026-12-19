package process

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/unixsock"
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

	closer *unixsock.FDCloser // for the descriptors that come with messages
}

// ShareCloser makes the listener use c, the service's, for the
// descriptors it closes itself. Before Start.
func (l *NotifySocketListener) ShareCloser(c *unixsock.FDCloser) { l.closer = c }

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
			// SO_PASSPIDFD (Linux 6.5): the kernel also attaches a
			// pidfd for the sending process, which, unlike the pid in
			// SCM_CREDENTIALS, a sender with CAP_SYS_ADMIN cannot set.
			// Best effort: an older kernel has only the credentials.
			_ = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PASSPIDFD, 1)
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
		closer: &unixsock.FDCloser{},
	}, nil
}

// Path returns the on-disk socket path; the caller exports it to the
// child as $NOTIFY_SOCKET.
func (l *NotifySocketListener) Path() string { return l.path }

// Start launches the reader goroutine. Safe to call once.
func (l *NotifySocketListener) Start(handler NotifySocketHandler) {
	l.wg.Add(1)
	crashguard.Go1("process.Start/readLoop", l.readLoop, handler)
}

// notifyStopWait is how long Stop waits for the reader.
const notifyStopWait = 2 * time.Second

// Stop tells the reader goroutine to exit, closes the socket, removes
// the on-disk path, and waits for the goroutine. Idempotent.
//
// Closing the socket also closes the descriptors in messages nobody read,
// and the kernel can be made to wait in that (FDCloser); the caller holds
// the service set's lock, so it is not waited for longer than
// notifyStopWait. A reader left behind hands nothing more over.
func (l *NotifySocketListener) Stop() {
	select {
	case <-l.stopCh:
		return // already stopping
	default:
		close(l.stopCh)
	}
	_ = os.Remove(l.path)
	done := make(chan struct{})
	crashguard.Go("process.NotifySocketListener.Stop", func() {
		defer close(done)
		if l.conn != nil {
			l.conn.Close()
		}
		l.wg.Wait()
	})
	t := time.NewTimer(notifyStopWait)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		fmt.Fprintf(os.Stderr, "slinit: notify socket %s: a descriptor sent to it does not close, going on without\n", l.path)
	}
}

// notifyRecvmsg is unix.Recvmsg, and notifyRetryDelay how long readLoop
// waits after it failed. A test changes them.
var (
	notifyRecvmsg    = unix.Recvmsg
	notifyRetryDelay = 100 * time.Millisecond
)

func (l *NotifySocketListener) readLoop(handler NotifySocketHandler) {
	defer l.wg.Done()
	// Recvmsg via raw fd because net.UnixConn does not expose SCM_RIGHTS.
	rawConn, err := l.conn.SyscallConn()
	if err != nil {
		return
	}
	if l.closer == nil {
		l.closer = &unixsock.FDCloser{}
	}
	bodyBuf := make([]byte, 4096)
	// Room for all a message can carry (SCM_MAX_FD). The kernel puts the
	// pidfd last, so with less room the sender's descriptors would push
	// it out, and the sender would go unchecked.
	oobAll := make([]byte, unix.CmsgSpace(253*4)+unix.CmsgSpace(unix.SizeofUcred)+unix.CmsgSpace(4))
	// Room for the credentials alone: the kernel then drops descriptors
	// itself. For while too many closes are waiting.
	oobCreds := oobAll[:unix.CmsgSpace(unix.SizeofUcred)]

	failing, refusing := false, false
	for {
		select {
		case <-l.stopCh:
			return
		default:
		}
		var (
			n, oobn, flags int
			recvErr        error
		)
		oobBuf := oobAll
		if busy := l.closer.Busy(); busy {
			if !refusing {
				fmt.Fprintf(os.Stderr, "slinit: notify socket %s: %d descriptors sent to it do not close, taking no more\n", l.path, unixsock.MaxPendingCloses)
			}
			oobBuf, refusing = oobCreds, true
		} else {
			refusing = false
		}
		ctlErr := rawConn.Read(func(fd uintptr) bool {
			n, oobn, flags, _, recvErr = notifyRecvmsg(int(fd), bodyBuf, oobBuf, unix.MSG_CMSG_CLOEXEC)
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
		if ctlErr != nil {
			return // the socket is closed: Stop
		}
		if recvErr == unix.EINTR {
			continue
		}
		if recvErr != nil {
			// The kernel had no memory, say. Ending here lost every later
			// READY=1 and WATCHDOG=1. Logged once until a read works;
			// the pause keeps an error that stays from spinning.
			if !failing {
				fmt.Fprintf(os.Stderr, "slinit: notify socket %s: %v, trying again\n", l.path, recvErr)
				failing = true
			}
			select {
			case <-l.stopCh:
				return
			case <-time.After(notifyRetryDelay):
			}
			continue
		}
		failing = false
		body := bodyBuf[:n]
		if flags&unix.MSG_TRUNC != 0 {
			// Longer than the buffer: the last line is cut short, and
			// MAINPID=1234 may have become MAINPID=12.
			body = body[:bytes.LastIndexByte(body, '\n')+1]
		}
		msg := ParseNotifyMessage(body)
		msg.FDsLost = flags&unix.MSG_CTRUNC != 0
		var fds []*os.File
		var fromSelf bool
		pidfdPID := 0 // the sender as its pidfd names it; 0: none, or gone
		if oobn > 0 {
			if cmsgs, err := unix.ParseSocketControlMessage(oobBuf[:oobn]); err == nil {
				for _, cm := range cmsgs {
					if cm.Header.Level == unix.SOL_SOCKET && cm.Header.Type == unix.SCM_CREDENTIALS {
						if cred, err := unix.ParseUnixCredentials(&cm); err == nil {
							msg.SenderPID = int(cred.Pid)
						}
						continue
					}
					if cm.Header.Level == unix.SOL_SOCKET && cm.Header.Type == unix.SCM_PIDFD {
						if len(cm.Data) >= 4 {
							fd := int(int32(binary.NativeEndian.Uint32(cm.Data[:4])))
							pidfdPID = pidfdPid(fd)
							unix.Close(fd)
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
						if f, err := l.closer.File(fd); err == nil {
							fds = append(fds, f)
						} else {
							msg.FDsLost = true
						}
					}
				}
			}
		}
		sender, ok := notifySender(msg.SenderPID, pidfdPID)
		select {
		case <-l.stopCh:
			ok = false // Stop may have gone on without us
		default:
		}
		if !ok {
			for _, f := range fds {
				l.closer.Close(f)
			}
			continue
		}
		msg.SenderPID = sender
		fromSelf = msg.SenderPID == os.Getpid() && string(bodyBuf[:n]) == syncBarrier
		if fromSelf {
			// Sync's barrier: slinit is no process of the service, and
			// closing the descriptor is the answer.
			for _, f := range fds {
				l.closer.Close(f)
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

// PidfdPid is the pid a pidfd refers to; 0 when the file is no pidfd, or
// the process has been reaped.
func PidfdPid(f *os.File) int {
	pid := 0
	if rc, err := f.SyscallConn(); err == nil {
		_ = rc.Control(func(fd uintptr) { pid = pidfdPid(int(fd)) })
	}
	return pid
}

// pidfsMagic is the filesystem pidfds are on since Linux 6.9 (PID_FS_MAGIC);
// the inode number of one is then the process's, never used again.
const pidfsMagic = 0x50494446

// PidfdID is the pidfd inode id of pid, what MAINPIDFDID= carries. ok is
// false when the kernel has none.
func PidfdID(pid int) (id uint64, ok bool) {
	if strconv.IntSize < 64 {
		return 0, false // the inode number is cut short
	}
	err := WithDescriptorReserve(func() error {
		fd, err := unix.PidfdOpen(pid, 0)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		var sfs unix.Statfs_t
		var st unix.Stat_t
		if err := unix.Fstatfs(fd, &sfs); err != nil {
			return err
		}
		if int64(sfs.Type) != pidfsMagic {
			return unix.EOPNOTSUPP
		}
		if err := unix.Fstat(fd, &st); err != nil {
			return err
		}
		id = st.Ino
		return nil
	})
	return id, err == nil
}

// pidfdPid reads the pid a pidfd refers to from /proc/self/fdinfo; 0
// when it cannot be read or the process is gone (the kernel shows -1).
func pidfdPid(fd int) int {
	var b []byte
	// Taken as unknown for want of a descriptor, the check of the pid in
	// the credentials against it would be skipped.
	err := WithDescriptorReserve(func() (err error) {
		b, err = os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
		return err
	})
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "Pid:"); ok {
			pid, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil || pid <= 0 {
				return 0
			}
			return pid
		}
	}
	return 0
}

// notifySender decides who sent a notify message from the pid in its
// SCM_CREDENTIALS and the pid its SCM_PIDFD refers to (0 for either
// absent, or a pidfd whose process is gone). A pidfd names the sender
// for certain while it lives; the credentials' pid is one a sender with
// CAP_SYS_ADMIN may choose. When both are there and disagree, the
// message speaks for a process that did not send it, and is dropped
// (ok false). Without a live pidfd (a kernel before 6.5, or a sender
// already gone) the credentials are all there is.
func notifySender(credPID, pidfdPID int) (pid int, ok bool) {
	switch {
	case pidfdPID > 0 && credPID != 0 && pidfdPID != credPID:
		return 0, false
	case pidfdPID > 0:
		return pidfdPID, true
	default:
		return credPID, true
	}
}
