package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The container's console, as systemd-nspawn's interactive mode has it. The
// child allocates a pty in the container's own devpts, makes it the init's
// controlling terminal and hands the other end to the launcher, which copies
// between that and the terminal it was started on, set to raw mode.

const (
	// escapeChar, three times within escapeTime, kills the container.
	escapeChar = 0x1d // Ctrl-]
	escapeTime = time.Second
	// drainTime is how long the launcher waits for more output once the
	// container is gone, if something outside it keeps its pty open.
	drainTime = time.Second
)

// escapeScanner looks for the escape in what is typed.
type escapeScanner struct {
	n     int
	first time.Time
}

func (e *escapeScanner) scan(b []byte, now time.Time) bool {
	for _, c := range b {
		switch {
		case c != escapeChar:
			e.n = 0
		case e.n == 0 || now.Sub(e.first) > escapeTime:
			e.n, e.first = 1, now
		default:
			if e.n++; e.n == 3 {
				return true
			}
		}
	}
	return false
}

// giveConsole is the child's part: it sends the pty's other end over the
// socket sock and makes the pty the controlling terminal of this process, a
// session leader, and its standard input, output and error.
func giveConsole(sock int) error {
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("allocate the console's pty: %w", err)
	}
	defer unix.Close(master)
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		return fmt.Errorf("unlock the console's pty: %w", err)
	}
	n, err := unix.IoctlGetUint32(master, unix.TIOCGPTN)
	if err != nil {
		return fmt.Errorf("number of the console's pty: %w", err)
	}
	// The init finds the window's size in place; the launcher may be late.
	if ws, err := unix.IoctlGetWinsize(0, unix.TIOCGWINSZ); err == nil {
		_ = unix.IoctlSetWinsize(master, unix.TIOCSWINSZ, ws)
	}
	name := fmt.Sprintf("pts/%d", n)
	pty, err := unix.Open("/dev/"+name, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open the console's pty: %w", err)
	}
	// A link, as systemd-nspawn makes it: ttyname(3) finds the pty.
	if err := os.Symlink(name, "/dev/console"); err != nil {
		return fmt.Errorf("link /dev/console: %w", err)
	}
	if err := unix.IoctlSetInt(pty, unix.TIOCSCTTY, 0); err != nil {
		return fmt.Errorf("make the console the controlling terminal: %w", err)
	}
	if err := unix.Sendmsg(sock, []byte{0}, unix.UnixRights(master), nil, 0); err != nil {
		return fmt.Errorf("hand over the console's pty: %w", err)
	}
	for fd := range 3 {
		if err := unix.Dup3(pty, fd, 0); err != nil {
			return fmt.Errorf("make the console fd %d: %w", fd, err)
		}
	}
	return unix.Close(pty)
}

// console is the launcher's part.
type console struct {
	sock *net.UnixConn // until the pty has come over it
	peer *os.File      // the child's end, until it is started

	gone chan struct{} // closed when the container is
	done chan struct{} // closed when run has returned
}

// newConsole makes the socket the pty comes over; peer is for the child.
func newConsole() (*console, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("socket for the console: %w", err)
	}
	f := os.NewFile(uintptr(fds[0]), "console")
	defer f.Close()
	peer := os.NewFile(uintptr(fds[1]), "console")
	conn, err := net.FileConn(f)
	if err != nil {
		peer.Close()
		return nil, fmt.Errorf("socket for the console: %w", err)
	}
	return &console{sock: conn.(*net.UnixConn), peer: peer,
		gone: make(chan struct{}), done: make(chan struct{})}, nil
}

// receive waits for the pty. A child that fails before it sends one has said
// why on the terminal, and the socket is at its end.
func (c *console) receive() (*os.File, error) {
	defer c.sock.Close()
	buf, oob := make([]byte, 1), make([]byte, unix.CmsgSpace(4))
	_, n, _, _, err := c.sock.ReadMsgUnix(buf, oob)
	if err != nil {
		return nil, err
	}
	msgs, err := unix.ParseSocketControlMessage(oob[:n])
	if err != nil {
		return nil, err
	}
	if len(msgs) == 0 {
		return nil, io.EOF
	}
	fds, err := unix.ParseUnixRights(&msgs[0])
	if err != nil {
		return nil, err
	}
	// Into the runtime's poller, for the read deadline.
	if err := unix.SetNonblock(fds[0], true); err != nil {
		unix.Close(fds[0])
		return nil, err
	}
	return os.NewFile(uintptr(fds[0]), "console pty"), nil
}

// run copies between the terminal and the container's pty until the
// container is gone and all its output is out. kill ends the container.
func (c *console) run(name string, kill func()) {
	defer close(c.done)
	pty, err := c.receive()
	if err != nil {
		if !errors.Is(err, io.EOF) {
			fmt.Fprintf(os.Stderr, "slinit-nspawn: no console: %v\n", err)
			kill() // an init that writes to it would wait for ever
		}
		return
	}
	defer pty.Close()

	copySize(pty)
	fmt.Fprintf(os.Stderr, "slinit-nspawn: console of %s; Ctrl-] three times within 1s kills the container\n", name)
	tty, err := rawTerminal()
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-nspawn: terminal not in raw mode: %v\n", err)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGWINCH, syscall.SIGCONT)
	stopSig := make(chan struct{})
	var helpers sync.WaitGroup
	helpers.Go(func() {
		for {
			select {
			case s := <-sig:
				// Continued in the foreground: the shell has set the
				// terminal to its own modes meanwhile.
				if s == syscall.SIGCONT && ownsTerminal(0) {
					tty.raw()
				}
				copySize(pty)
			case <-stopSig:
				return
			}
		}
	})
	stopInput := c.copyInput(pty, kill)

	last := c.copyOutput(os.Stdout, pty)

	stopInput()
	signal.Stop(sig)
	close(stopSig)
	helpers.Wait()
	tty.restore()
	if last != 0 && last != '\n' {
		fmt.Println()
	}
}

// finish tells run that the container is gone, and waits for it.
func (c *console) finish() {
	close(c.gone)
	<-c.done
}

// copyOutput returns the last byte it copied. Reading the pty gives EIO while
// nobody has the other end open: at the end, with all output read, but also
// after a vhangup(2) in the container, until something opens its console
// again.
func (c *console) copyOutput(out io.Writer, pty *os.File) (last byte) {
	ended := make(chan struct{})
	defer close(ended)
	go func() {
		select {
		case <-c.gone:
			pty.SetReadDeadline(time.Now().Add(drainTime)) // for a Read under way
		case <-ended:
		}
	}()
	buf := make([]byte, 32*1024)
	wait := time.Millisecond
	for {
		gone := false
		select {
		case <-c.gone: // asked before the read: what it misses is nothing
			gone = true
			pty.SetReadDeadline(time.Now().Add(drainTime))
		default:
		}
		n, err := pty.Read(buf)
		if n > 0 {
			last, wait = buf[n-1], time.Millisecond
			// A terminal that is gone takes nothing; the container's
			// output is read on, so that it can end.
			out.Write(buf[:n])
		}
		switch {
		case err == nil:
		case gone:
			return last
		case errors.Is(err, syscall.EIO):
			select {
			case <-c.gone:
			case <-time.After(wait):
				wait = min(2*wait, 250*time.Millisecond)
			}
		case !errors.Is(err, os.ErrDeadlineExceeded):
			<-c.gone
			return last
		}
	}
}

// copyInput copies what is typed to the pty until the function it returns is
// called, which leaves in the terminal what is typed after that.
func (c *console) copyInput(pty *os.File, kill func()) (stop func()) {
	stopR, stopW, err := os.Pipe()
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-nspawn: no console input: %v\n", err)
		return func() {}
	}
	typed := make(chan []byte, 64)
	go func() {
		for b := range typed {
			for len(b) > 0 {
				n, err := pty.Write(b)
				b = b[n:]
				if errors.Is(err, syscall.EIO) {
					break // hung up: nobody there to read it
				} else if err != nil {
					return
				}
			}
		}
	}()
	done, quit := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		defer close(typed)
		var esc escapeScanner
		for {
			fds := []unix.PollFd{{Fd: 0, Events: unix.POLLIN}, {Fd: int32(stopR.Fd()), Events: unix.POLLIN}}
			if _, err := unix.Poll(fds, -1); err == unix.EINTR {
				continue
			} else if err != nil || fds[1].Revents != 0 {
				return
			}
			b := make([]byte, 1024)
			n, err := unix.Read(0, b)
			if err == unix.EINTR || err == unix.EAGAIN {
				continue
			}
			if err != nil || n <= 0 {
				return // the terminal is gone
			}
			if esc.scan(b[:n], time.Now()) {
				kill()
				return
			}
			select {
			case typed <- b[:n]:
			case <-quit:
				return
			}
		}
	}()
	return func() {
		close(quit)
		stopW.Close()
		<-done
		stopR.Close()
	}
}

// copySize gives the pty the terminal's window size; the kernel sends the
// container's foreground process group SIGWINCH.
func copySize(pty *os.File) {
	ws, err := unix.IoctlGetWinsize(1, unix.TIOCGWINSZ)
	if err != nil {
		return
	}
	if rc, err := pty.SyscallConn(); err == nil {
		_ = rc.Control(func(fd uintptr) { _ = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, ws) })
	}
}

// terminal is the terminal on standard input and output, which may be two.
type terminal struct {
	saved savedModes
	guard *exec.Cmd
	alive *os.File // the guard reads its end when this process is gone
}

type savedModes [2]unix.Termios // of fd 0 and 1

// makeRaw is cfmakeraw(3).
func makeRaw(t unix.Termios) unix.Termios {
	t.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	t.Oflag &^= unix.OPOST
	t.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	t.Cflag &^= unix.CSIZE | unix.PARENB
	t.Cflag |= unix.CS8
	t.Cc[unix.VMIN], t.Cc[unix.VTIME] = 1, 0
	return t
}

// guardEnv makes slinit-nspawn the guard of a launcher's terminal.
const guardEnv = "_SLINIT_NSPAWN_TTY_GUARD"

// rawTerminal sets the terminal to raw mode. A guard process, in a session of
// its own and so out of reach of the terminal's signals, puts it back if this
// one dies without doing so, by SIGKILL or a crash. Nil means the terminal is
// as it was.
func rawTerminal() (*terminal, error) {
	t := &terminal{}
	for fd := range t.saved {
		m, err := unix.IoctlGetTermios(fd, unix.TCGETS)
		if err != nil {
			return nil, err
		}
		t.saved[fd] = *m
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	t.alive = w
	t.guard = exec.Command(self)
	t.guard.Env = []string{guardEnv + "=1"}
	t.guard.Stdin, t.guard.Stdout = os.Stdin, os.Stdout
	t.guard.ExtraFiles = []*os.File{r}
	t.guard.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := t.guard.Start(); err != nil {
		w.Close()
		return nil, err
	}
	// It is in the pipe, whenever the guard comes to read it.
	if _, err := w.Write(unsafe.Slice((*byte)(unsafe.Pointer(&t.saved)), unsafe.Sizeof(t.saved))); err != nil {
		t.restore()
		return nil, err
	}
	t.raw()
	return t, nil
}

func (t *terminal) raw() {
	if t == nil {
		return
	}
	for fd, m := range t.saved {
		m = makeRaw(m)
		_ = unix.IoctlSetTermios(fd, unix.TCSETS, &m)
	}
}

func (t *terminal) restore() {
	if t == nil {
		return
	}
	for fd, m := range t.saved {
		_ = unix.IoctlSetTermios(fd, unix.TCSETS, &m)
	}
	t.alive.Close() // the guard finds nothing to do and ends
	_ = t.guard.Wait()
}

// guardMain is the guard: it waits until the launcher is gone, and puts back
// the terminal modes if they are still the launcher's. A shell that has its
// own by then keeps them.
func guardMain() error {
	signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGTTOU)
	alive := os.NewFile(3, "launcher")
	var saved savedModes
	if _, err := io.ReadFull(alive, unsafe.Slice((*byte)(unsafe.Pointer(&saved)), unsafe.Sizeof(saved))); err != nil {
		return nil // it was not raw yet
	}
	_, _ = io.Copy(io.Discard, alive)
	for fd, m := range saved {
		now, err := unix.IoctlGetTermios(fd, unix.TCGETS)
		if err == nil && *now == makeRaw(m) {
			_ = unix.IoctlSetTermios(fd, unix.TCSETS, &m)
		}
	}
	return nil
}
