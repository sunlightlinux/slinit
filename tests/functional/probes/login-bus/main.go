// login-bus exercises slinit-logind, slinit-hostnamed, slinit-timedated
// and slinit-localed on a real system bus, as root and as ordinary users,
// inside the test VM. One line per check: "OK: ..." or "FAIL: ...".
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

// An agent is a process of its own on the bus: it runs as the uid it was
// started with, can be put into a session, and makes the calls it is told
// to. The parent talks to it in JSON lines.
type request struct {
	Op     string // close the descriptors held, else a call
	Dest   string
	Path   string
	Method string
	Args   []string // "sig value", the value in GVariant text form
}

type answer struct {
	Err  string // D-Bus error name
	Msg  string
	Body []string // GVariant text of each returned value
	FDs  int
}

func agentMain() {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		fmt.Printf("{\"Err\":%q}\n", err.Error())
		os.Exit(1)
	}
	var held []int
	fmt.Println(`{"Msg":"ready"}`)
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 1<<20)
	for in.Scan() {
		var r request
		var a answer
		if err := json.Unmarshal(in.Bytes(), &r); err != nil {
			a.Err, a.Msg = "json", err.Error()
		} else if r.Op == "close" {
			for _, fd := range held {
				_ = syscall.Close(fd)
			}
			held = nil
		} else {
			a = doCall(conn, r, &held)
		}
		b, _ := json.Marshal(a)
		fmt.Println(string(b))
	}
}

func doCall(conn *dbus.Conn, r request, held *[]int) answer {
	var a answer
	var args []any
	for _, s := range r.Args {
		sig, val, _ := strings.Cut(s, " ")
		ps, err := dbus.ParseSignature(sig)
		if err != nil {
			return answer{Err: "args", Msg: err.Error()}
		}
		if sig == "s" { // plain text, unquoted
			args = append(args, val)
			continue
		}
		if sig == "a(sv)" { // only ever empty here
			args = append(args, []struct {
				N string
				V dbus.Variant
			}{})
			continue
		}
		v, err := dbus.ParseVariant(val, ps)
		if err != nil {
			return answer{Err: "args", Msg: s + ": " + err.Error()}
		}
		args = append(args, v.Value())
	}
	done := make(chan *dbus.Call, 1)
	conn.Object(r.Dest, dbus.ObjectPath(r.Path)).Go(r.Method, 0, done, args...)
	var c *dbus.Call
	select {
	case c = <-done:
	case <-time.After(40 * time.Second):
		return answer{Err: "timeout", Msg: r.Method}
	}
	if c.Err != nil {
		if e, ok := c.Err.(dbus.Error); ok {
			a.Err = e.Name
			if len(e.Body) > 0 {
				a.Msg = fmt.Sprint(e.Body[0])
			}
			return a
		}
		return answer{Err: "error", Msg: c.Err.Error()}
	}
	for _, v := range c.Body {
		if fd, ok := v.(dbus.UnixFD); ok {
			*held = append(*held, int(fd))
			a.FDs++
			a.Body = append(a.Body, "fd")
			continue
		}
		s := fmt.Sprint(v)
		if vv, ok := v.(dbus.Variant); ok {
			s = fmt.Sprint(vv.Value())
		} else if m, ok := v.(map[string]dbus.Variant); ok {
			b := []string{}
			for k, x := range m {
				b = append(b, k+"="+fmt.Sprint(x.Value()))
			}
			s = strings.Join(b, "\n")
		}
		a.Body = append(a.Body, s)
	}
	return a
}

type agent struct {
	name string
	uid  int
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Scanner
	mu   sync.Mutex
}

var agents []*agent

func newAgent(name string, uid int) *agent {
	a := &agent{name: name, uid: uid, cmd: exec.Command("/proc/self/exe", "agent")}
	a.cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(uid)}, Setsid: true}
	a.cmd.Stderr = os.Stderr
	a.in, _ = a.cmd.StdinPipe()
	out, _ := a.cmd.StdoutPipe()
	a.out = bufio.NewScanner(out)
	a.out.Buffer(nil, 1<<20)
	if err := a.cmd.Start(); err != nil {
		fatal("agent %s: %v", name, err)
	}
	if !a.out.Scan() || !strings.Contains(a.out.Text(), "ready") {
		fatal("agent %s: %s", name, a.out.Text())
	}
	agents = append(agents, a)
	return a
}

func (a *agent) pid() int { return a.cmd.Process.Pid }

// kill ends the agent, and with it a session it leads.
func (a *agent) kill() {
	_ = a.cmd.Process.Kill()
	_ = a.cmd.Wait()
}

func (a *agent) do(r request) answer {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, _ := json.Marshal(r)
	fmt.Fprintln(a.in, string(b))
	var ans answer
	if !a.out.Scan() {
		return answer{Err: "agent gone"}
	}
	_ = json.Unmarshal(a.out.Bytes(), &ans)
	if ans.Err == "timeout" { // the daemon is stuck, and so is what follows
		fatal("%s by %s has no answer", r.Method, a.name)
	}
	return ans
}

const (
	login1   = "org.freedesktop.login1"
	lPath    = "/org/freedesktop/login1"
	mgr      = login1 + ".Manager."
	props    = "org.freedesktop.DBus.Properties."
	host1    = "org.freedesktop.hostname1"
	time1    = "org.freedesktop.timedate1"
	locale1  = "org.freedesktop.locale1"
	hPath    = "/org/freedesktop/hostname1"
	tPath    = "/org/freedesktop/timedate1"
	locPath  = "/org/freedesktop/locale1"
	accessNo = "org.freedesktop.DBus.Error.AccessDenied"
	authReq  = "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired"
)

// m calls a method of the login1 manager.
func (a *agent) m(method string, args ...string) answer {
	return a.do(request{Dest: login1, Path: lPath, Method: mgr + method, Args: args})
}

func (a *agent) call(dest, path, method string, args ...string) answer {
	return a.do(request{Dest: dest, Path: path, Method: method, Args: args})
}

func (a *agent) get(dest, path, ifc, name string) string {
	r := a.call(dest, path, props+"Get", "s "+ifc, "s "+name)
	if r.Err != "" {
		return "ERR " + r.Err + ": " + r.Msg
	}
	return r.Body[0]
}

func (a *agent) mget(name string) string { return a.get(login1, lPath, login1+".Manager", name) }

func (r answer) String() string {
	if r.Err != "" {
		return "ERR " + r.Err + ": " + r.Msg
	}
	return "ok " + strings.Join(r.Body, " | ")
}

func fatal(f string, a ...any) {
	fmt.Printf("FAIL: "+f+"\n", a...)
	os.Exit(1)
}

var failed int

func ck(ok bool, what string, detail ...any) bool {
	if ok {
		fmt.Println("OK:", what)
		return true
	}
	failed++
	fmt.Println("FAIL:", what, "--", fmt.Sprint(detail...))
	return false
}

func eq(got, want, what string) bool { return ck(got == want, what, "got ", got, ", want ", want) }

// eventually waits for f. The limit is only for a failure: the VM can be
// without hardware acceleration.
func eventually(f func() bool) bool {
	for end := time.Now().Add(40 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if f() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// The signals of the four daemons, as the parent sees them.
type sigLog struct {
	mu  sync.Mutex
	all []*dbus.Signal
}

var signals sigLog

func (l *sigLog) watch(conn *dbus.Conn) {
	ch := make(chan *dbus.Signal, 4096)
	conn.Signal(ch)
	for _, s := range []string{login1, host1, time1, locale1} {
		if err := conn.AddMatchSignal(dbus.WithMatchSender(s)); err != nil {
			fatal("match: %v", err)
		}
	}
	go func() {
		for s := range ch {
			l.mu.Lock()
			l.all = append(l.all, s)
			l.mu.Unlock()
		}
	}()
}

func (l *sigLog) mark() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.all)
}

// seen says whether a signal since mark matches: the member, the end of
// the path and a substring of the body.
func (l *sigLog) seen(since int, member, path, body string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.all[since:] {
		if strings.HasSuffix(s.Name, "."+member) && strings.HasSuffix(string(s.Path), path) &&
			strings.Contains(fmt.Sprint(s.Body...), body) {
			return true
		}
	}
	return false
}

func (l *sigLog) dump(since int) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b strings.Builder
	for _, s := range l.all[since:] {
		fmt.Fprintf(&b, "\n   %s %s %v", s.Path, s.Name, s.Body)
	}
	return b.String()
}

func wantSig(since int, member, path, body, what string) bool {
	ok := eventually(func() bool { return signals.seen(since, member, path, body) })
	d := ""
	if !ok {
		d = signals.dump(since)
	}
	return ck(ok, what, d)
}

var scenarios = map[string]func(){
	"login":    scLogin,
	"inhibit":  scInhibit,
	"access":   scAccess,
	"settings": scSettings,
	"vtuser":   scVTUser,
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "agent" {
		agentMain()
		return
	}
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		fatal("system bus: %v", err)
	}
	signals.watch(conn)
	for _, n := range os.Args[1:] {
		f, ok := scenarios[n]
		if !ok {
			fatal("no scenario %q", n)
		}
		fmt.Println("== " + n)
		f()
	}
	for _, a := range agents {
		a.kill()
	}
	if failed > 0 {
		fmt.Printf("%d check(s) failed\n", failed)
		os.Exit(1)
	}
}
