package metrics

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// Serve answers scrapes on ln until it is closed, or past its deadline
// (Stop).
//
// The HTTP is written out by hand rather than with net/http, because
// this runs inside PID 1: net/http is not currently linked into slinit
// and pulling it in for one endpoint would add megabytes to the one
// process the machine cannot restart. What a scraper needs of HTTP/1.1
// is a request line, a status line, a Content-Type and a body, so that
// is what this speaks — and nothing else, which also means there is no
// routing, no TLS and no second endpoint to get wrong.
//
// Every connection is answered once and closed: no keep-alive, no
// concurrency beyond a goroutine per connection, and a deadline so a
// client that opens a socket and says nothing cannot hold one open.
//
// At most maxConns are served at once; the rest are closed on accept.
// Each open connection is a file descriptor of PID 1, and a peer that
// opens sockets faster than the deadline expires them would otherwise
// spend PID 1's descriptor limit — the one it needs to accept control
// connections and to spawn services.
func Serve(ln net.Listener, ss *service.ServiceSet, version string, logf func(string, ...any)) {
	slots := make(chan struct{}, maxConns)
	var refused unixsock.Refuser
	var delay time.Duration
	for {
		conn, err := ln.Accept()
		if unixsock.Ended(err) {
			return // the ordinary way out
		}
		if err != nil {
			// Most likely EMFILE, which lasts until descriptors are
			// freed: wait and accept again, as the control socket does.
			// Returning here left the port bound and answered by nobody
			// for the rest of the boot.
			if delay == 0 && logf != nil {
				logf("metrics: accept: %v; retrying", err)
			}
			delay = min(max(2*delay, 5*time.Millisecond), time.Second)
			time.Sleep(delay)
			continue
		}
		delay = 0
		select {
		case slots <- struct{}{}:
		default:
			refused.Close(conn, nil)
			continue
		}
		crashguard.Go("metrics.Serve", func() {
			defer unixsock.CloseConnFunc(conn, func() { <-slots })
			// A scrape only reads; a panic in rendering it ends this
			// connection, not PID 1 (one from inside the service set
			// still does: see internal/crashguard).
			defer crashguard.Serving("a metrics connection")()
			if err := handle(conn, ss, version); err != nil && logf != nil {
				logf("metrics: %v", err)
			}
		})
	}
}

// stopWait is how long Stop waits.
const stopWait = time.Second

// Stop ends the Serve of ln, which closes served when it has returned, and
// closes ln.
func Stop(ln net.Listener, served <-chan struct{}) {
	if l, ok := ln.(interface{ SetDeadline(time.Time) error }); ok {
		_ = l.SetDeadline(time.Unix(1, 0)) // Accept returns
	}
	unixsock.CloseWithin(ln, func() { <-served }, stopWait)
}

// maxRequestLine bounds what a client can make us read before it has
// said anything useful. A scrape's request line is well under 100 bytes.
// It bounds each header line too, and maxHeaders their number.
const (
	maxRequestLine = 8 << 10
	maxHeaders     = 100
	maxConns       = 16

	// requestTimeout is how long a client has to send its request line
	// and headers; responseTimeout bounds writing the reply. A scraper
	// sends its request at once, and with a long first deadline
	// maxConns idle connections kept every scrape out for its length.
	requestTimeout  = 2 * time.Second
	responseTimeout = 10 * time.Second
)

// readLine returns one line of at most maxRequestLine bytes.
// bufio.Reader.ReadString would keep appending until it saw a newline,
// so a client that never sends one could make PID 1 buffer whatever it
// can transmit before the deadline; ReadSlice stops at the buffer size.
func readLine(r *bufio.Reader) (string, error) {
	b, err := r.ReadSlice('\n')
	if err == bufio.ErrBufferFull {
		return "", errLineTooLong
	}
	return string(b), err
}

var errLineTooLong = errors.New("line too long")

// sentFDs closes what scrapers of a unix socket attach.
var sentFDs unixsock.FDCloser

func handle(conn net.Conn, ss *service.ServiceSet, version string) error {
	_ = conn.SetDeadline(time.Now().Add(requestTimeout))

	r := bufio.NewReaderSize(unixsock.StreamReader(conn, &sentFDs), maxRequestLine)
	line, err := readLine(r)
	if err == errLineTooLong {
		return respond(conn, "431 Request Header Fields Too Large", "text/plain", "request line too long\n")
	}
	if err != nil {
		return fmt.Errorf("read request: %w", err)
	}

	// "GET /metrics HTTP/1.1"
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return respond(conn, "400 Bad Request", "text/plain", "malformed request\n")
	}
	method, target := fields[0], fields[1]
	if i := strings.IndexByte(target, '?'); i >= 0 {
		target = target[:i]
	}

	// Headers are read and dropped: nothing here varies by them, but
	// they have to leave the socket or the client sees a reset before
	// it reads the response.
	for n := 0; ; n++ {
		if n == maxHeaders {
			return respond(conn, "431 Request Header Fields Too Large", "text/plain", "too many headers\n")
		}
		h, err := readLine(r)
		if err == errLineTooLong {
			return respond(conn, "431 Request Header Fields Too Large", "text/plain", "header too long\n")
		}
		if err != nil || strings.TrimRight(h, "\r\n") == "" {
			break
		}
	}

	_ = conn.SetDeadline(time.Now().Add(responseTimeout))

	if method != "GET" && method != "HEAD" {
		return respond(conn, "405 Method Not Allowed", "text/plain", "only GET\n")
	}

	switch target {
	case "/metrics":
		var body strings.Builder
		if err := Render(&body, ss, version); err != nil {
			return respond(conn, "500 Internal Server Error", "text/plain", "render failed\n")
		}
		// The version suffix is what Prometheus itself advertises for
		// the text format; scrapers accept it and humans reading with
		// curl get plain text rather than a download prompt.
		return respond(conn, "200 OK", "text/plain; version=0.0.4; charset=utf-8", body.String())
	case "/status":
		// JSON, for a script or a container with no slinitctl in it.
		// Built into a buffer first: respond needs a Content-Length,
		// and a half-written body with the wrong length is worse than
		// a 500.
		var body strings.Builder
		if err := WriteStatus(&body, ss, version, peerMaySeePIDs(conn)); err != nil {
			return respond(conn, "500 Internal Server Error", "text/plain", "status failed\n")
		}
		return respond(conn, "200 OK", "application/json; charset=utf-8", body.String())
	case "/":
		return respond(conn, "200 OK", "text/html; charset=utf-8",
			"<html><body><a href=\"/metrics\">metrics</a> <a href=\"/status\">status</a></body></html>\n")
	default:
		return respond(conn, "404 Not Found", "text/plain", "try /metrics or /status\n")
	}
}

// peerMaySeePIDs is whether /status may give conn the services' PIDs:
// only a unix peer the control socket would take, root or the
// manager's own user. The metrics socket is 0666, for a scraper that is
// not root, and a TCP peer may be anywhere; with /proc mounted
// hidepid=2 a user cannot see other users' PIDs, and this endpoint
// must not hand them out (the read-only control socket zeroes them for
// the same reason).
func peerMaySeePIDs(conn net.Conn) bool {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return false
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return false
	}
	var cred *syscall.Ucred
	var gerr error
	if raw.Control(func(fd uintptr) {
		cred, gerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}) != nil || gerr != nil || cred == nil {
		return false
	}
	return cred.Uid == 0 || cred.Uid == uint32(os.Getuid())
}

func respond(w io.Writer, status, contentType, body string) error {
	_, err := fmt.Fprintf(w,
		"HTTP/1.1 %s\r\nContent-Type: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		status, contentType, len(body), body)
	return err
}
