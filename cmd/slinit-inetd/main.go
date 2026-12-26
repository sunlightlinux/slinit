// slinit-inetd runs one instance of a program per accepted connection,
// with the connected socket on stdin, stdout and stderr. This is inetd's
// `nowait` mode, and the shape of launchd's InetdCompatibility with
// Wait=false.
//
// WHY THIS IS A SEPARATE BINARY, and not something slinit does itself:
// launchd does not do it in launchd either. Its accept/fork/exec loop
// lives in a helper, launchproxy(8), which is handed the listener and
// runs as an ordinary job. slinit follows that, and the reason matters
// more here than it does on macOS — slinit is PID 1, and a per-
// connection lifecycle inside PID 1 would be the same pattern that once
// turned a concurrent-load race into a kernel panic. Here the accept
// loop and the fork storm belong to a supervised service: if this
// process dies, slinit restarts it like anything else, and PID 1 is
// never in the path.
//
// slinit normally passes a service its LISTENER and lets the service
// accept — inetd's `wait` mode, and what socket-listen has always done.
// That remains the default. This helper is what `socket-accept = yes`
// prepends to the command.
//
// --fds=listen-fds hands each instance its connection as fd 3 with
// LISTEN_FDS=1 instead, as systemd hands an Accept=yes instance its
// connection (socket-accept-fds). There is no mode with both: systemd
// puts the connection on stdio only, with no LISTEN_FDS, when a stream
// is socket, which is what stdio is.
package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/lateexec"
	"github.com/sunlightlinux/slinit/internal/util"
)

// listenFDsStart is the first fd passed by the sd_listen_fds protocol,
// which slinit implements: 0,1,2 are stdio, so inherited sockets begin
// at 3.
const listenFDsStart = 3

// listenPIDExecArg is the hidden first argument with which slinit-inetd
// runs itself between fork and the program, under --fds=listen-fds:
// it sets LISTEN_PID to its own pid, which exec keeps, and execs
// the program. sd_listen_fds(3) ignores the descriptors unless
// LISTEN_PID is the pid of the process reading them, and only the
// child knows its pid; os/exec has no hook between fork and exec.
const listenPIDExecArg = "--exec-with-listen-pid"

// limitsExecArg is the same for an instance with resource limits
// (--rlimit), in either mode: MODE LIMITS PATH ARGV... follow.
const limitsExecArg = "--exec-with-limits"

// procSelfExe is how the helper runs itself again for listenPIDExecArg;
// a variable so tests can take /proc away.
var procSelfExe = "/proc/self/exe"

// selfPath is the helper's own path, resolved once at start, for when
// procSelfExe cannot be executed: a service with root-directory, or a
// chroot or sandbox, has no /proc. Empty when it could not be resolved.
var selfPath string

// fdsMode says where a connection goes in the instance.
type fdsMode string

const (
	// fdsStdio: on stdin, stdout and stderr (inetd nowait).
	fdsStdio fdsMode = "stdio"
	// fdsListen: as fd 3 with LISTEN_FDS=1, as systemd passes an
	// Accept=yes instance its connection; stdio is slinit-inetd's own.
	fdsListen fdsMode = "listen-fds"
)

// defaultFDName is what systemd names an Accept=yes connection in
// LISTEN_FDNAMES when its socket unit sets no FileDescriptorName=
// (socket_fdname in src/core/socket.c).
const defaultFDName = "connection"

// version is set at build time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

func main() {
	// --version, alone: checked before anything else runs, so no other
	// argument changes meaning. The value is stamped by the package
	// build (-X main.version=...).
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-inetd version %s\n", version)
		return
	}
	if len(os.Args) > 3 && os.Args[1] == listenPIDExecArg {
		execWithListenPID(os.Args[2], os.Args[3:])
	}
	if len(os.Args) > 5 && os.Args[1] == limitsExecArg {
		execWithLimits(fdsMode(os.Args[2]), os.Args[3], os.Args[4], os.Args[5:])
	}
	selfPath = resolveSelf(os.Executable, os.Args[0], exec.LookPath)
	maxConc := flag.Int("max-concurrent", 64,
		"maximum simultaneous connection handlers; further connections wait")
	maxPerSource := flag.Int("max-per-source", 0,
		"maximum simultaneous connections from one remote IP; further ones are closed (0 = unlimited)")
	v6Prefix := flag.Int("per-source-ipv6-prefix", 128,
		"with --max-per-source, count the IPv6 clients of one prefix of this `length` together, "+
			"such as 64 (128 = each address on its own)")
	quiet := flag.Bool("quiet", false, "do not log accepted connections")
	fdsFlag := flag.String("fds", string(fdsStdio),
		"where an instance gets its connection: stdio, listen-fds (fd 3, LISTEN_FDS=1, as systemd's Accept=yes)")
	var limitSpecs []string
	flag.Func("rlimit", "`RESOURCE:SOFT:HARD` (numbers), a limit to set on each instance and not on this helper (repeatable)",
		func(v string) error { limitSpecs = append(limitSpecs, v); return nil })
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr,
			"Usage: %s [options] -- program [args...]\n\n"+
				"Accepts connections on the sockets slinit passed via LISTEN_FDS and\n"+
				"runs one instance of program per connection, with the connected socket\n"+
				"on stdin, stdout and stderr (inetd `nowait`), or with --fds as fd 3 with\n"+
				"LISTEN_FDS=1, as systemd passes an Accept=yes instance its connection.\n\nOptions:\n",
			os.Args[0])
		flag.PrintDefaults()
	}
	flag.Parse()

	argv := flag.Args()
	if len(argv) == 0 {
		flag.Usage()
		os.Exit(2)
	}
	if *maxConc < 1 {
		fmt.Fprintln(os.Stderr, "slinit-inetd: --max-concurrent must be at least 1")
		os.Exit(2)
	}
	if *maxPerSource < 0 {
		fmt.Fprintln(os.Stderr, "slinit-inetd: --max-per-source must not be negative")
		os.Exit(2)
	}
	if *v6Prefix < 1 || *v6Prefix > 128 {
		fmt.Fprintln(os.Stderr, "slinit-inetd: --per-source-ipv6-prefix must be from 1 to 128")
		os.Exit(2)
	}
	if *v6Prefix != 128 && *maxPerSource == 0 {
		fmt.Fprintln(os.Stderr, "slinit-inetd: --per-source-ipv6-prefix needs --max-per-source")
		os.Exit(2)
	}
	mode := fdsMode(*fdsFlag)
	switch mode {
	case fdsStdio, fdsListen:
	default:
		fmt.Fprintf(os.Stderr, "slinit-inetd: --fds must be stdio or listen-fds, not %q\n", *fdsFlag)
		os.Exit(2)
	}
	limits, err := lateexec.ParseLimits(limitSpecs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-inetd: --rlimit %v\n", err)
		os.Exit(2)
	}
	lateexec.RaiseHardLimits("slinit-inetd", limits)
	// The listeners' names, in the order of their fds; an instance's
	// connection takes the name of the listener it came from.
	names := strings.Split(os.Getenv("LISTEN_FDNAMES"), ":")

	listeners, err := inheritedListeners()
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-inetd: %v\n", err)
		os.Exit(1)
	}

	// A semaphore rather than an unbounded fork per connection.
	// launchproxy has no limit, but classic inetd does for good reason:
	// an unbounded fork storm from one port is a denial of service that
	// takes the whole machine, not just the service.
	sem := make(chan struct{}, *maxConc)
	// The semaphore alone lets one remote host take every slot with
	// idle connections and lock everyone else out. Off by default, as
	// xinetd's per_source is, so existing setups see no change.
	var perSource *sourceLimiter
	if *maxPerSource > 0 {
		perSource = newSourceLimiter(*maxPerSource)
		perSource.v6Prefix = *v6Prefix
	}

	var wg sync.WaitGroup
	for i, ln := range listeners {
		h := handler{argv: argv, mode: mode, fdname: defaultFDName, quiet: *quiet, limits: limits}
		if i < len(names) && names[i] != "" {
			h.fdname = names[i]
		}
		wg.Add(1)
		go func(ln net.Listener) {
			defer wg.Done()
			serve(ln, h, sem, perSource)
		}(ln)
	}
	wg.Wait()
	// Every listener has failed. That is never the normal way out —
	// the sockets are ours until slinit stops us with a signal — so
	// exit non-zero for the service's restart policy to see it, rather
	// than 0, which `restart = on-failure` would take as a clean stop.
	os.Exit(1)
}

// inheritedListeners turns the fds slinit passed into listeners.
//
// LISTEN_PID is checked because the variable survives an exec into a
// process that was never given the fds: without the check, a wrapper or
// a shell between slinit and here would make us treat fd 3 — whatever it
// happens to be — as a listener.
func inheritedListeners() ([]net.Listener, error) {
	nStr := os.Getenv("LISTEN_FDS")
	if nStr == "" {
		return nil, errors.New("LISTEN_FDS is not set: this must be run by slinit " +
			"with at least one socket-listen")
	}
	n, err := strconv.Atoi(nStr)
	if err != nil || n < 1 {
		return nil, fmt.Errorf("LISTEN_FDS=%q is not a positive count", nStr)
	}
	if pidStr := os.Getenv("LISTEN_PID"); pidStr != "" {
		pid, err := strconv.Atoi(pidStr)
		if err != nil || pid != os.Getpid() {
			return nil, fmt.Errorf("LISTEN_PID=%q is not this process (%d): "+
				"the sockets were passed to someone else", pidStr, os.Getpid())
		}
	}

	var out []net.Listener
	for i := 0; i < n; i++ {
		fd := listenFDsStart + i
		syscall.CloseOnExec(fd)
		f := os.NewFile(uintptr(fd), fmt.Sprintf("listen-fd-%d", fd))
		if f == nil {
			return nil, fmt.Errorf("fd %d is not valid", fd)
		}
		keepAlive := keepAliveOf(fd)
		ln, err := net.FileListener(f)
		// FileListener dups, so our own copy is finished with either way.
		f.Close()
		if err != nil {
			// A datagram socket cannot accept, so there is nothing this
			// helper can do with one. Saying which fd and why beats
			// "invalid argument".
			return nil, fmt.Errorf("fd %d is not a listening stream socket "+
				"(inetd nowait needs one; a udp: listener cannot accept): %w", fd, err)
		}
		// tcp and unix stream listeners both arrive here; serve only
		// needs net.Listener, so neither is special-cased.
		if keepAlive.Enable {
			ln = keepAliveListener{ln, keepAlive}
		}
		out = append(out, ln)
	}
	return out, nil
}

// keepAliveOf is the TCP keepalive the listener fd was given
// (socket-keepalive and the three settings after it); not enabled when it
// was given none, or is no TCP socket.
func keepAliveOf(fd int) (c net.KeepAliveConfig) {
	get := func(level, opt int) int {
		v, err := unix.GetsockoptInt(fd, level, opt)
		if err != nil {
			return 0
		}
		return v
	}
	if get(unix.SOL_SOCKET, unix.SO_KEEPALIVE) == 0 {
		return c
	}
	// Go listens with MPTCP where the kernel has it, slinit's listeners
	// included.
	if p := get(unix.SOL_SOCKET, unix.SO_PROTOCOL); p != unix.IPPROTO_TCP && p != unix.IPPROTO_MPTCP {
		return c
	}
	// A kernel that does not tell a time of an MPTCP socket does not let
	// Go's Accept set one either: -1 leaves what the connection inherited.
	or := func(n int) int {
		if n <= 0 {
			return -1
		}
		return n
	}
	c.Idle = time.Duration(or(get(unix.SOL_TCP, unix.TCP_KEEPIDLE))) * time.Second
	c.Interval = time.Duration(or(get(unix.SOL_TCP, unix.TCP_KEEPINTVL))) * time.Second
	c.Count = or(get(unix.SOL_TCP, unix.TCP_KEEPCNT))
	c.Enable = true
	return c
}

// keepAliveListener gives each connection the keepalive its listener has. A
// connection inherits it from the kernel, but Go's Accept then writes its own
// (a probe every 15 seconds) over it.
type keepAliveListener struct {
	net.Listener
	config net.KeepAliveConfig
}

func (l keepAliveListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if tc, ok := conn.(*net.TCPConn); ok && err == nil {
		// A connection that is gone already takes no option; what serves
		// it finds that out.
		_ = tc.SetKeepAliveConfig(l.config)
	}
	return conn, err
}

// handler is how one listener's connections are served: the program,
// where its instance gets the connection, and the connection's name in
// LISTEN_FDNAMES when it gets it as fd 3.
type handler struct {
	argv   []string
	mode   fdsMode
	fdname string
	quiet  bool
	limits []lateexec.Limit
}

// serve accepts in a loop, running one instance of h.argv per
// connection. A connection from a source already at its perSource
// limit is closed at once; a nil perSource means no per-source limit.
func serve(ln net.Listener, h handler, sem chan struct{}, perSource *sourceLimiter) {
	quiet := h.quiet
	var backoff time.Duration
	for {
		conn, err := ln.Accept()
		if err != nil {
			// A temporary error (EMFILE, ECONNABORTED) must not end the
			// loop: the listener is still good and dropping out would
			// take the service down over one refused connection. Go
			// retries ECONNABORTED itself; running out of descriptors
			// or memory reaches here, and is not a "timeout", so it is
			// matched by errno. Back off as net/http does, so a full
			// descriptor table is not spun on while handlers drain it.
			var ne net.Error
			if (errors.As(err, &ne) && ne.Timeout()) || isResourceExhaustion(err) {
				if backoff == 0 {
					backoff = 5 * time.Millisecond
				} else if backoff *= 2; backoff > time.Second {
					backoff = time.Second
				}
				fmt.Fprintf(os.Stderr, "slinit-inetd: accept: %v; retrying in %v\n", err, backoff)
				time.Sleep(backoff)
				continue
			}
			fmt.Fprintf(os.Stderr, "slinit-inetd: accept: %v\n", err)
			return
		}
		backoff = 0
		src := perSource.sourceOf(conn)
		if !perSource.acquire(src) {
			if !quiet {
				fmt.Fprintf(os.Stderr, "slinit-inetd: connection from %s refused: "+
					"too many from %s\n", conn.RemoteAddr(), src)
			}
			conn.Close()
			continue
		}
		sem <- struct{}{}
		go func(conn net.Conn) {
			defer func() { <-sem }()
			defer perSource.release(src)
			if err := handle(conn, h); err != nil {
				fmt.Fprintf(os.Stderr, "slinit-inetd: %v\n", err)
			}
		}(conn)
	}
}

// sourceLimiter counts live connections per remote IP. Its methods
// are safe on a nil receiver, which limits nothing.
type sourceLimiter struct {
	max int
	// v6Prefix, from 1 to 127, is how many leading bits of an IPv6
	// address name a source; otherwise the whole address does.
	v6Prefix int
	mu       sync.Mutex
	live     map[string]int
}

func newSourceLimiter(max int) *sourceLimiter {
	return &sourceLimiter{max: max, live: make(map[string]int)}
}

// acquire takes a slot for src, or reports false if src already holds
// max. An empty src (a peer with no IP, such as a unix socket client)
// is not limited.
func (l *sourceLimiter) acquire(src string) bool {
	if l == nil || src == "" {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.live[src] >= l.max {
		return false
	}
	l.live[src]++
	return true
}

// release gives back a slot acquire took.
func (l *sourceLimiter) release(src string) {
	if l == nil || src == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.live[src]--; l.live[src] <= 0 {
		delete(l.live, src)
	}
}

// sourceOf names what a connection is counted under: the remote IP, or
// with v6Prefix the prefix an IPv6 one is in, written address/length;
// "" when the peer has no IP. An IPv4 peer of an IPv6 listener
// (::ffff:192.0.2.1) is an IPv4 address and is never grouped: all of
// IPv4 shares that IPv6 prefix.
func (l *sourceLimiter) sourceOf(conn net.Conn) string {
	a, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return ""
	}
	if l == nil || l.v6Prefix < 1 || l.v6Prefix > 127 || a.IP.To4() != nil || len(a.IP) != net.IPv6len {
		return a.IP.String()
	}
	mask := net.CIDRMask(l.v6Prefix, 128)
	src := (&net.IPNet{IP: a.IP.Mask(mask), Mask: mask}).String()
	// fe80::/64 is every interface's: keep the links apart.
	if a.Zone != "" {
		src += "%" + a.Zone
	}
	return src
}

// isResourceExhaustion reports whether accept failed for want of a
// descriptor or of kernel memory — conditions that pass once handlers
// exit, unlike a closed or broken listener.
func isResourceExhaustion(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) ||
		errors.Is(err, syscall.ENOBUFS) || errors.Is(err, syscall.ENOMEM)
}

// handle runs one instance of h.argv with conn on stdin, stdout and
// stderr, or as fd 3 (h.mode), and waits for it so the child is
// reaped here rather than becoming slinit's problem. It returns only
// once the child has exited, so the caller's concurrency and per-source
// slots stay held for the handler's whole lifetime.
func handle(conn net.Conn, h handler) error {
	argv := h.argv
	if !h.quiet {
		// A Unix client picks its own address: escaped, or a newline
		// in it would write log lines of the client's making.
		fmt.Fprintf(os.Stderr, "slinit-inetd: connection from %s on %s\n",
			util.CEscape(fmt.Sprint(conn.RemoteAddr())), conn.LocalAddr())
	}

	f, err := connFile(conn)
	if err != nil {
		conn.Close()
		return err
	}

	env := append(childEnv(os.Environ()), peerEnv(conn, int(f.Fd()))...)
	var cmd *exec.Cmd
	if h.mode == fdsListen || len(h.limits) > 0 {
		// The program is looked up here, as exec.Command does, so a
		// missing one is reported as before; the child only execs it.
		path, err := exec.LookPath(argv[0])
		if err != nil {
			f.Close()
			conn.Close()
			return fmt.Errorf("starting %s: %w", argv[0], err)
		}
		cmd, err = startViaSelf(func(self string) *exec.Cmd {
			args := []string{listenPIDExecArg, path}
			if len(h.limits) > 0 {
				args = []string{limitsExecArg, string(h.mode), limitSpec(h.limits), path}
			}
			c := exec.Command(self, append(args, argv...)...)
			if h.mode == fdsStdio {
				// Its own errors go to the service's stderr, not to
				// the peer; the program gets the connection there.
				c.Env = env
				c.Stdin, c.Stdout, c.Stderr = f, f, os.Stderr
				return c
			}
			c.Env = append(slices.Clip(env), "LISTEN_FDS=1", "LISTEN_FDNAMES="+h.fdname)
			c.ExtraFiles = []*os.File{f} // fd 3
			// The instance's stdio is the service's, as systemd gives
			// an Accept=yes instance whose streams are not socket.
			// Never the connection: an exec failure in the child is
			// written to its stderr, which must not reach the peer.
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
			return c
		})
		// Our copies of the connection go now, as below.
		f.Close()
		conn.Close()
		if err != nil {
			return fmt.Errorf("starting %s: %w", argv[0], err)
		}
		return cmd.Wait()
	}
	cmd = exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = f, f, f
	err = cmd.Start()
	// The child gets the socket on its descriptors; both copies
	// here are ours and go as soon as the child holds its own (classic
	// inetd and launchproxy close right after fork). Held until Wait,
	// a handler that closes its stdio but keeps running would leave
	// the peer without EOF until it exits, and the server would never
	// see the peer hang up.
	f.Close()
	conn.Close()
	if err != nil {
		return fmt.Errorf("starting %s: %w", argv[0], err)
	}
	return cmd.Wait()
}

// startViaSelf starts the command mk builds around the helper's own
// binary: procSelfExe, or, when that cannot be executed, selfPath. The
// error names the helper and each path tried.
func startViaSelf(mk func(self string) *exec.Cmd) (*exec.Cmd, error) {
	cmd := mk(procSelfExe)
	err := cmd.Start()
	if err == nil {
		return cmd, nil
	}
	if selfPath == "" || selfPath == procSelfExe {
		return nil, fmt.Errorf("slinit-inetd cannot run itself again for an instance "+
			"(%s: %v; its own path is not known)", procSelfExe, err)
	}
	cmd = mk(selfPath)
	if err2 := cmd.Start(); err2 != nil {
		return nil, fmt.Errorf("slinit-inetd cannot run itself again for an instance "+
			"(%s: %v; %s: %w)", procSelfExe, err, selfPath, err2)
	}
	return cmd, nil
}

// resolveSelf finds the helper's own binary without /proc being needed
// later: executable (os.Executable, which reads /proc/self/exe now, at
// start), else arg0 made absolute, or looked up in PATH when it has no
// slash. "" when none of these works.
func resolveSelf(executable func() (string, error), arg0 string, lookPath func(string) (string, error)) string {
	if p, err := executable(); err == nil && filepath.IsAbs(p) {
		return p
	}
	if !strings.Contains(arg0, "/") {
		if p, err := lookPath(arg0); err == nil {
			arg0 = p
		} else {
			return ""
		}
	}
	p, err := filepath.Abs(arg0)
	if err != nil {
		return ""
	}
	return p
}

// execWithListenPID is the child's side of --fds=listen-fds:
// it runs between fork and the program, with the connection already on
// fd 3, sets LISTEN_PID to its own pid and execs path with argv, so the
// program keeps that pid. It does not return.
func execWithListenPID(path string, argv []string) {
	os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	err := syscall.Exec(path, argv, os.Environ())
	fmt.Fprintf(os.Stderr, "slinit-inetd: exec %s: %v\n", path, err)
	os.Exit(127)
}

func limitSpec(limits []lateexec.Limit) string {
	var specs []string
	for _, l := range limits {
		specs = append(specs, l.Spec())
	}
	return strings.Join(specs, ",")
}

// execWithLimits is execWithListenPID for an instance with resource
// limits, which it sets on itself. They cannot be set on the helper: a Go
// program does not start under rlimit-as = 64M. In stdio mode the
// connection is on stdin and stdout, and becomes the program's stderr at
// the very last moment.
func execWithLimits(mode fdsMode, specs, path string, argv []string) {
	limits, err := lateexec.ParseLimits(strings.Split(specs, ","))
	if err == nil {
		if mode == fdsListen {
			os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
		}
		err = lateexec.Exec{Prog: "slinit-inetd", Limits: limits, Path: path, Argv: argv,
			Env: os.Environ(), StdoutAsStderr: mode == fdsStdio}.Do()
	}
	fmt.Fprintf(os.Stderr, "slinit-inetd: %v\n", err)
	os.Exit(127)
}

// childEnv is env without the socket-activation variables. They
// describe the listeners slinit passed us, not the connection the
// child gets on stdio; left in, a child that speaks the protocol (or
// a library acting on it) would take fd 3 for a listener, and
// LISTEN_PID's check cannot save it once a wrapper sits in between.
// Without the names peerEnv sets either: they describe a connection,
// and one inherited from anywhere else describes another.
func childEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if slices.ContainsFunc(peerEnvNames, func(n string) bool { return strings.HasPrefix(kv, n) }) {
			continue
		}
		if strings.HasPrefix(kv, "LISTEN_FDS=") || strings.HasPrefix(kv, "LISTEN_PID=") ||
			strings.HasPrefix(kv, "LISTEN_PIDFDID=") || strings.HasPrefix(kv, "LISTEN_FDNAMES=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// connFile returns the connection's fd as a file. net.Conn has no such
// method in general, so the concrete types that do are asked; anything
// else is a programming error here rather than a user-facing one.
func connFile(conn net.Conn) (*os.File, error) {
	type filer interface{ File() (*os.File, error) }
	fc, ok := conn.(filer)
	if !ok {
		return nil, fmt.Errorf("connection type %T cannot expose its fd", conn)
	}
	f, err := fc.File()
	if err != nil {
		return nil, fmt.Errorf("taking the connection fd: %w", err)
	}
	return f, nil
}
