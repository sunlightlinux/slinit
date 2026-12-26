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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// vlServe starts a Varlink server for m on a socket in a temporary
// directory and returns its path.
func vlServe(t *testing.T, m *manager) string {
	t.Helper()
	_, path := vlServer(t, m)
	return path
}

// vlServer is vlServe for a test that looks into the server.
func vlServer(t *testing.T, m *manager) (*varlinkServer, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "io.systemd.Login")
	s := newVarlinkServer(m)
	if err := s.listen(path); err != nil {
		t.Fatal(err)
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.serve()
	}()
	t.Cleanup(func() { s.close(); s.wg.Wait() })
	return s, path
}

// vlClient is one connection to a server.
type vlClient struct {
	t  *testing.T
	c  net.Conn
	br *bufio.Reader
}

func vlDial(t *testing.T, path string) *vlClient {
	t.Helper()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return &vlClient{t: t, c: c, br: bufio.NewReader(c)}
}

func (v *vlClient) send(raw string) {
	v.t.Helper()
	if _, err := v.c.Write(append([]byte(raw), 0)); err != nil {
		v.t.Fatal(err)
	}
}

// trySend is send for a connection the server may already have refused
// and closed: the write error (EPIPE, ECONNRESET) is returned, not fatal.
func (v *vlClient) trySend(raw string) error {
	_, err := v.c.Write(append([]byte(raw), 0))
	return err
}

// recv reads one reply; err is set when the server closed the connection.
func (v *vlClient) recv() (map[string]any, error) {
	_ = v.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, err := v.br.ReadBytes(0)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b[:len(b)-1], &out); err != nil {
		v.t.Fatalf("reply is not JSON: %q", b)
	}
	return out, nil
}

// call sends a call and returns the reply's parameters and error name.
func (v *vlClient) call(method string, params any) (map[string]any, string) {
	v.t.Helper()
	msg := map[string]any{"method": method}
	if params != nil {
		msg["parameters"] = params
	}
	b, _ := json.Marshal(msg)
	v.send(string(b))
	out, err := v.recv()
	if err != nil {
		v.t.Fatalf("%s: no reply: %v", method, err)
	}
	p, _ := out["parameters"].(map[string]any)
	name, _ := out["error"].(string)
	return p, name
}

// closed reports whether the server has closed the connection.
func (v *vlClient) closed() bool {
	_, err := v.recv()
	return errors.Is(err, io.EOF) || errors.Is(err, unix.ECONNRESET)
}

func TestReadVarlinkMessageSplitsOnNUL(t *testing.T) {
	br := bufio.NewReaderSize(strings.NewReader("{\"a\":1}\x00{\"b\":2}\x00{\"c\""), 16)
	for _, want := range []string{`{"a":1}`, `{"b":2}`} {
		got, err := readVarlinkMessage(br, 1024)
		if err != nil || string(got) != want {
			t.Fatalf("got %q, %v; want %q", got, err, want)
		}
	}
	if _, err := readVarlinkMessage(br, 1024); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a message cut off by EOF: %v, want ErrUnexpectedEOF", err)
	}
	if _, err := readVarlinkMessage(bufio.NewReader(strings.NewReader("")), 1024); !errors.Is(err, io.EOF) {
		t.Errorf("a clean close: %v, want EOF", err)
	}
}

// A peer that never sends a NUL is cut off at the limit, through bufio
// buffers smaller than the message, and not one byte later.
func TestReadVarlinkMessageBounded(t *testing.T) {
	exact := strings.Repeat("x", 100)
	br := bufio.NewReaderSize(strings.NewReader(exact+"\x00"), 16)
	if got, err := readVarlinkMessage(br, 100); err != nil || string(got) != exact {
		t.Fatalf("a message of exactly the limit: %d bytes, %v", len(got), err)
	}
	br = bufio.NewReaderSize(strings.NewReader(exact+"y\x00"), 16)
	if _, err := readVarlinkMessage(br, 100); !errors.Is(err, errVarlinkTooLarge) {
		t.Errorf("one byte over: %v, want errVarlinkTooLarge", err)
	}
}

func TestParseVarlinkCall(t *testing.T) {
	good := []string{
		`{"method":"org.varlink.service.GetInfo"}`,
		`{"method":"org.varlink.service.GetInfo","parameters":null}`,
		`{"method":"a.B","parameters":{"x":1},"oneway":true}`,
		`{"method":"a.B","more":true,"oneway":false}`,
	}
	for _, s := range good {
		if _, err := parseVarlinkCall([]byte(s)); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	bad := []string{
		``, `garbage`, `null`, `[]`, `"x"`, `{}`,
		`{"method":1}`,
		`{"method":""}`,
		`{"method":"a.B","parameters":[1]}`,
		`{"method":"a.B","parameters":"x"}`,
		`{"method":"a.B","oneway":"yes"}`,
		`{"method":"a.B","oneway":true,"more":true}`,
		`{"method":"a.B","extra":1}`,
		`{"method":"a.B"} {"method":"a.C"}`,
	}
	for _, s := range bad {
		if _, err := parseVarlinkCall([]byte(s)); err == nil {
			t.Errorf("%q parsed, want a protocol error", s)
		}
	}
}

func TestVarlinkIntrospection(t *testing.T) {
	v := vlDial(t, vlServe(t, &manager{}))

	p, e := v.call("org.varlink.service.GetInfo", nil)
	if e != "" || p["product"] != "slinit-logind" {
		t.Fatalf("GetInfo: %v %v", p, e)
	}
	ifaces, _ := p["interfaces"].([]any)
	if fmt.Sprint(ifaces) != "[io.systemd.Login io.systemd.Shutdown io.systemd.service org.varlink.service]" {
		t.Errorf("interfaces %v", ifaces)
	}
	if _, e := v.call("org.varlink.service.GetInfo", map[string]any{"x": 1}); e != vlErrInvalidParameter {
		t.Errorf("GetInfo with a parameter: %q", e)
	}

	p, e = v.call("org.varlink.service.GetInterfaceDescription", map[string]any{"interface": "io.systemd.Login"})
	desc, _ := p["description"].(string)
	if e != "" || !strings.Contains(desc, "method CreateSession(") || !strings.Contains(desc, "error NoSessionPIDFD") {
		t.Errorf("GetInterfaceDescription: %q %v", e, p)
	}
	p, e = v.call("org.varlink.service.GetInterfaceDescription", map[string]any{"interface": "io.systemd.Nope"})
	if e != vlErrInterfaceNotFound || p["interface"] != "io.systemd.Nope" {
		t.Errorf("unknown interface description: %q %v", e, p)
	}

	p, e = v.call("io.systemd.Login.ActivateSession", nil)
	if e != vlErrMethodNotFound || p["method"] != "io.systemd.Login.ActivateSession" {
		t.Errorf("unimplemented method: %q %v", e, p)
	}
	p, e = v.call("io.systemd.Nope.Foo", nil)
	if e != vlErrInterfaceNotFound || p["interface"] != "io.systemd.Nope" {
		t.Errorf("unknown interface: %q %v", e, p)
	}
}

// oneway gets no reply; more is answered once, as sd-varlink answers it
// for a method that does not stream; upgrade is refused.
func TestVarlinkFlags(t *testing.T) {
	v := vlDial(t, vlServe(t, &manager{}))
	v.send(`{"method":"org.varlink.service.GetInfo","oneway":true}`)
	v.send(`{"method":"org.varlink.service.GetInterfaceDescription","parameters":{"interface":"org.varlink.service"}}`)
	out, err := v.recv()
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := out["parameters"].(map[string]any); p["description"] == nil {
		t.Fatalf("the reply after a oneway call is %v, want the second call's", out)
	}
	v.send(`{"method":"org.varlink.service.GetInfo","more":true}`)
	if out, err = v.recv(); err != nil || out["error"] != nil || out["continues"] != nil {
		t.Errorf("more: %v %v", out, err)
	}
	v.send(`{"method":"org.varlink.service.GetInfo","upgrade":true}`)
	if out, err = v.recv(); err != nil || out["error"] != vlErrNotSupported {
		t.Errorf("upgrade: %v %v", out, err)
	}
}

// A message that breaks the protocol ends the connection; the server
// goes on serving others.
func TestVarlinkProtocolErrorsClose(t *testing.T) {
	orig := varlinkMaxMessage
	varlinkMaxMessage = 4096
	t.Cleanup(func() { varlinkMaxMessage = orig })
	path := vlServe(t, &manager{})
	for name, raw := range map[string]string{
		"garbage":   "\x01\x02not json",
		"array":     `[1,2]`,
		"bad flags": `{"method":"a.B","oneway":true,"more":true}`,
	} {
		v := vlDial(t, path)
		v.send(raw)
		if !v.closed() {
			t.Errorf("%s: connection still open", name)
		}
	}
	v := vlDial(t, path)
	if _, err := v.c.Write([]byte(strings.Repeat("x", 8192))); err != nil {
		t.Fatal(err)
	}
	if !v.closed() {
		t.Error("oversized message: connection still open")
	}
	v = vlDial(t, path)
	if _, e := v.call("org.varlink.service.GetInfo", nil); e != "" {
		t.Errorf("after the bad ones: %q", e)
	}
}

// A client that connects and says nothing is dropped.
func TestVarlinkStalledClientDropped(t *testing.T) {
	orig := varlinkMessageTimeout
	varlinkMessageTimeout = 200 * time.Millisecond
	t.Cleanup(func() { varlinkMessageTimeout = orig })
	v := vlDial(t, vlServe(t, &manager{}))
	v.c.Write([]byte(`{"method":`)) // half a message, then nothing
	start := time.Now()
	if !v.closed() {
		t.Fatal("stalled connection still open")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("dropped after %v", d)
	}
}

// One unprivileged uid cannot hold more than varlinkPerUIDMax
// connections, and a closed one frees its slot.
func TestVarlinkPerUIDCap(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root is not counted")
	}
	orig := varlinkPerUIDMax
	varlinkPerUIDMax = 2
	t.Cleanup(func() { varlinkPerUIDMax = orig })
	path := vlServe(t, &manager{})
	a, b := vlDial(t, path), vlDial(t, path)
	for _, v := range []*vlClient{a, b} {
		if _, e := v.call("org.varlink.service.GetInfo", nil); e != "" {
			t.Fatal(e)
		}
	}
	if c := vlDial(t, path); !c.closed() {
		t.Fatal("a third connection was served")
	}
	a.c.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		d := vlDial(t, path)
		if d.trySend(`{"method":"org.varlink.service.GetInfo"}`) == nil {
			if _, err := d.recv(); err == nil {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the slot of a closed connection was not freed")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// varlinkctl, systemd's client, can read the server: GetInfo and the
// IDL, which it parses.
func TestVarlinkctlReadsServer(t *testing.T) {
	if _, err := exec.LookPath("varlinkctl"); err != nil {
		t.Skip("no varlinkctl")
	}
	path := vlServe(t, &manager{})
	out, err := exec.Command("varlinkctl", "info", path).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "slinit-logind") {
		t.Fatalf("varlinkctl info: %v\n%s", err, out)
	}
	out, err = exec.Command("varlinkctl", "introspect", path, "io.systemd.Login").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ReleaseSession") {
		t.Fatalf("varlinkctl introspect: %v\n%s", err, out)
	}
	for iface, method := range map[string]string{"io.systemd.Shutdown": "SoftReboot", "io.systemd.service": "GetEnvironment"} {
		out, err = exec.Command("varlinkctl", "introspect", path, iface).CombinedOutput()
		if err != nil || !strings.Contains(string(out), method) {
			t.Errorf("varlinkctl introspect %s: %v\n%s", iface, err, out)
		}
	}
	for name := range varlinkInterfaces {
		f := filepath.Join(t.TempDir(), name+".idl")
		if err := os.WriteFile(f, []byte(varlinkInterfaces[name]), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("varlinkctl", "validate-idl", f).CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
	// And the error a call from an unprivileged peer gets.
	if os.Getuid() != 0 {
		out, _ = exec.Command("varlinkctl", "call", path, "io.systemd.Login.CreateSession",
			`{"UID":1000,"Type":"tty","Class":"user"}`).CombinedOutput()
		if !strings.Contains(string(out), "PermissionDenied") && !strings.Contains(string(out), "ermission") {
			t.Errorf("unprivileged CreateSession through varlinkctl:\n%s", out)
		}
	}
}

func TestVarlinkEnumSpelling(t *testing.T) {
	for in, want := range map[string]string{
		"user": "user", "user_early": "user-early", "user_early_light": "user-early-light",
		"background_light": "background-light", "lock_screen": "lock-screen", "tty": "tty",
	} {
		got, ok := varlinkEnum(in)
		if !ok || got != want {
			t.Errorf("varlinkEnum(%q) = %q, %v; want %q", in, got, ok, want)
		}
		if back := enumForVarlink(got); back != in {
			t.Errorf("enumForVarlink(%q) = %q, want %q", got, back, in)
		}
	}
	for _, in := range []string{"", "user-early", "lock-screen"} {
		if _, ok := varlinkEnum(in); ok {
			t.Errorf("varlinkEnum(%q) accepted the D-Bus spelling", in)
		}
	}
	// Every class and type the daemon knows has a Varlink spelling in the
	// IDL, and nothing else does.
	idl := varlinkInterfaces["io.systemd.Login"]
	for class := range sessionClasses {
		if class == "none" {
			continue
		}
		if !strings.Contains(idl, "\t"+enumForVarlink(class)+",") && !strings.Contains(idl, "\t"+enumForVarlink(class)+"\n") {
			t.Errorf("class %s missing from the IDL", class)
		}
	}
	for typ := range sessionTypes {
		if !strings.Contains(idl, "\t"+typ) {
			t.Errorf("type %s missing from the IDL", typ)
		}
	}
}

func TestParseProcessID(t *testing.T) {
	good := map[string]processID{
		`1234`:                        {PID: 1234},
		`"1234"`:                      {PID: 1234},
		`{"pid":1234}`:                {PID: 1234},
		`{"pid":1234,"pidfdId":99}`:   {PID: 1234, PidfdID: 99},
		`{"pid":1234,"pidfdId":null}`: {PID: 1234},
		`{"pid":1234,"bootId":"0123456789abcdef0123456789ABCDEF"}`:     {PID: 1234, BootID: "0123456789abcdef0123456789abcdef"},
		`{"pid":1234,"bootId":"01234567-89ab-cdef-0123-456789abcdef"}`: {PID: 1234, BootID: "0123456789abcdef0123456789abcdef"},
	}
	for in, want := range good {
		got, ok, err := parseProcessID(json.RawMessage(in))
		if err != nil || !ok || got != want {
			t.Errorf("%s: %+v %v %v, want %+v", in, got, ok, err, want)
		}
	}
	if _, ok, err := parseProcessID(json.RawMessage(`null`)); ok || err != nil {
		t.Errorf("null: ok=%v err=%v, want the caller", ok, err)
	}
	for _, in := range []string{
		`0`, `-1`, `1.5`, `"x"`, `2147483648`, `true`, `[]`,
		`{}`, `{"pid":0}`, `{"pid":"x"}`, `{"pid":1,"pidfdId":-1}`,
		`{"pid":1,"bootId":"nothex"}`, `{"pid":1,"other":1}`,
	} {
		if _, _, err := parseProcessID(json.RawMessage(in)); err == nil {
			t.Errorf("%s accepted", in)
		}
	}
}

// liveChild is a process to name as a leader; it is not the test.
func liveChild(t *testing.T) uint32 {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return uint32(cmd.Process.Pid)
}

// A ProcessId's pidfdId and bootId must name the process the pid now
// names, or the pid is not the one the caller meant.
func TestProcessIDPin(t *testing.T) {
	pid := liveChild(t)
	fd, err := processID{PID: pid}.pin()
	if err != nil {
		t.Fatal(err)
	}
	ino := pidfdInode(fd)
	unix.Close(fd)

	boot, err := localBootID()
	if err != nil {
		t.Skipf("no boot id: %v", err)
	}
	other := strings.Repeat("0", 32)
	if boot == other {
		other = strings.Repeat("1", 32)
	}
	if _, err := (processID{PID: pid, BootID: other}).pin(); err == nil {
		t.Error("a PID of another boot was pinned")
	}
	if fd, err := (processID{PID: pid, BootID: boot}).pin(); err != nil {
		t.Errorf("this boot's id refused: %v", err)
	} else {
		unix.Close(fd)
	}
	if _, err := (processID{PID: pid, PidfdID: ino + 1}).pin(); err == nil {
		t.Error("a mismatching pidfdId was accepted")
	}
	if ino == 0 {
		t.Log("pidfds are not on pidfs here; matching pidfdId not checked")
		return
	}
	if fd, err := (processID{PID: pid, PidfdID: ino}).pin(); err != nil {
		t.Errorf("the matching pidfdId refused: %v", err)
	} else {
		unix.Close(fd)
	}
}

// vlRootManager is a manager whose Varlink peers count as root, over a
// temporary state directory.
func vlRootManager(t *testing.T) (*manager, string) {
	t.Helper()
	orig := varlinkPeerPrivileged
	varlinkPeerPrivileged = func(*varlinkPeer) bool { return true }
	t.Cleanup(func() { varlinkPeerPrivileged = orig })
	m := usersBus(t) // a temporary stateRoot with session c1 of uid 1000
	for _, d := range []string{"sessions", "users", "seats"} {
		if err := os.MkdirAll(filepath.Join(stateRoot, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return m, vlServe(t, m)
}

func TestVarlinkCreateSessionUnprivileged(t *testing.T) {
	orig := varlinkPeerPrivileged
	varlinkPeerPrivileged = func(*varlinkPeer) bool { return false }
	t.Cleanup(func() { varlinkPeerPrivileged = orig })
	m := usersBus(t)
	v := vlDial(t, vlServe(t, m))
	pid := liveChild(t)
	_, e := v.call("io.systemd.Login.CreateSession",
		map[string]any{"UID": 1000, "PID": pid, "Type": "tty", "Class": "user"})
	if e != vlErrPermissionDenied {
		t.Fatalf("unprivileged CreateSession: %q, want PermissionDenied", e)
	}
	if fileExists(sessionFile("c2")) {
		t.Error("a refused call made a session")
	}
}

// The parameters are checked as systemd's dispatch table checks them,
// and a bad one is named.
func TestVarlinkCreateSessionInvalidParameters(t *testing.T) {
	_, path := vlRootManager(t)
	v := vlDial(t, path)
	pid := liveChild(t)
	base := func() map[string]any {
		return map[string]any{"UID": 1000, "PID": pid, "Type": "tty", "Class": "user"}
	}
	cases := []struct {
		name  string
		edit  func(map[string]any)
		param string
	}{
		{"no UID", func(p map[string]any) { delete(p, "UID") }, "UID"},
		{"no Type", func(p map[string]any) { delete(p, "Type") }, "Type"},
		{"no Class", func(p map[string]any) { delete(p, "Class") }, "Class"},
		{"UID a string", func(p map[string]any) { p["UID"] = "1000" }, "UID"},
		{"UID negative", func(p map[string]any) { p["UID"] = -1 }, "UID"},
		{"UID invalid", func(p map[string]any) { p["UID"] = 65535 }, "UID"},
		{"dash class", func(p map[string]any) { p["Class"] = "user-early" }, "Class"},
		{"class none", func(p map[string]any) { p["Class"] = "none" }, "Class"},
		{"unknown type", func(p map[string]any) { p["Type"] = "vnc" }, "Type"},
		{"unknown parameter", func(p map[string]any) { p["Properties"] = []any{} }, "Properties"},
		{"PID 0", func(p map[string]any) { p["PID"] = 0 }, "PID"},
		{"PID 1", func(p map[string]any) { p["PID"] = 1 }, "PID"},
		{"PID gone", func(p map[string]any) { p["PID"] = 2147483647 }, "PID"},
		{"pidfdId mismatch", func(p map[string]any) {
			p["PID"] = map[string]any{"pid": pid, "pidfdId": 1}
		}, "PID"},
		{"desktop with a quote", func(p map[string]any) { p["Desktop"] = `a"b` }, "Desktop"},
		{"NUL in a string", func(p map[string]any) { p["Service"] = "lo\x00gin" }, "Service"},
		{"VT for a tty that is not its VT", func(p map[string]any) { p["TTY"] = "tty3"; p["VTNr"] = 4 }, "VTNr"},
		{"tty on another seat", func(p map[string]any) { p["TTY"] = "tty3"; p["Seat"] = "seat1" }, "Seat"},
		{"device path", func(p map[string]any) { p["ExtraDeviceAccess"] = []string{"/dev/sda"} }, "ExtraDeviceAccess"},
		{"device id with a space", func(p map[string]any) { p["ExtraDeviceAccess"] = []string{"render accel"} }, "ExtraDeviceAccess"},
		{"empty device id", func(p map[string]any) { p["ExtraDeviceAccess"] = []string{""} }, "ExtraDeviceAccess"},
		{"device ids not strings", func(p map[string]any) { p["ExtraDeviceAccess"] = []int{1} }, "ExtraDeviceAccess"},
	}
	for _, c := range cases {
		p := base()
		c.edit(p)
		got, e := v.call("io.systemd.Login.CreateSession", p)
		if e != vlErrInvalidParameter || got["parameter"] != c.param {
			t.Errorf("%s: %q %v, want InvalidParameter %s", c.name, e, got, c.param)
		}
	}
	if fileExists(sessionFile("c2")) {
		t.Error("a refused call made a session")
	}
}

// pam_systemd reads AlreadySessionMember as "nothing to open" (su, sudo
// from a session); a VT already held is its own error.
func TestVarlinkCreateSessionBusy(t *testing.T) {
	_, path := vlRootManager(t)
	origVTs := seatHasVTs
	seatHasVTs = func(id string) bool { return id == "seat0" }
	t.Cleanup(func() { seatHasVTs = origVTs })
	if err := writeJSONAtomic(filepath.Join(stateRoot, "seats", "seat0.json"), map[string]string{"id": "seat0"}); err != nil {
		t.Fatal(err)
	}
	leader := liveChild(t)
	if err := writeJSONAtomic(sessionFile("c5"), SessionRecord{
		ID: "c5", UserID: 1000, LeaderPID: leader, SeatID: "seat0", VTNr: 3, Class: "user",
	}); err != nil {
		t.Fatal(err)
	}
	v := vlDial(t, path)

	_, e := v.call("io.systemd.Login.CreateSession",
		map[string]any{"UID": 1000, "PID": leader, "Type": "tty", "Class": "user"})
	if e != "io.systemd.Login.AlreadySessionMember" {
		t.Errorf("a session's leader: %q, want AlreadySessionMember", e)
	}
	// The same through a pinned ProcessId with its pidfdId, as
	// pam_systemd sends it.
	fd, err := unix.PidfdOpen(int(leader), 0)
	if err != nil {
		t.Fatal(err)
	}
	ino := pidfdInode(fd)
	unix.Close(fd)
	if ino != 0 {
		pidref := map[string]any{"pid": leader, "pidfdId": ino}
		if boot, err := localBootID(); err == nil {
			pidref["bootId"] = boot
		}
		_, e = v.call("io.systemd.Login.CreateSession",
			map[string]any{"UID": 1000, "PID": pidref, "Type": "tty", "Class": "user"})
		if e != "io.systemd.Login.AlreadySessionMember" {
			t.Errorf("a session's leader by pidref: %q, want AlreadySessionMember", e)
		}
	}

	_, e = v.call("io.systemd.Login.CreateSession",
		map[string]any{"UID": 1001, "PID": liveChild(t), "Type": "tty", "Class": "user", "TTY": "tty3"})
	if e != "io.systemd.Login.VirtualTerminalAlreadyTaken" {
		t.Errorf("tty3 again: %q, want VirtualTerminalAlreadyTaken", e)
	}
	_, e = v.call("io.systemd.Login.CreateSession",
		map[string]any{"UID": 1001, "PID": liveChild(t), "Type": "tty", "Class": "user", "Seat": "seat7"})
	if e != "io.systemd.Login.NoSuchSeat" {
		t.Errorf("unknown seat: %q, want NoSuchSeat", e)
	}
}

// Every InvalidArgs that seatFromTTY and checkCreateSessionArgs answer
// is named as a Varlink parameter; a reworded message would otherwise
// turn into a bare io.systemd.System.
func TestInvalidArgsAllNamed(t *testing.T) {
	origKnown, origVTs := seatKnown, seatHasVTs
	seatKnown = func(id string) bool { return id == "seat0" || id == "seat1" }
	seatHasVTs = func(id string) bool { return id == "seat0" }
	t.Cleanup(func() { seatKnown, seatHasVTs = origKnown, origVTs })
	var errs []*dbus.Error
	for _, c := range []struct {
		uid                 uint32
		typ, class, desktop string
		seat                string
		vtnr                uint32
	}{
		{^uint32(0), "", "", "", "", 0},
		{1000, "vnc", "", "", "", 0},
		{1000, "", "bogus", "", "", 0},
		{1000, "", "none", "", "", 0},
		{1000, "", "", "a\"b", "", 0},
		{1000, "", "", "", "seat0", 0},
		{1000, "", "", "", "seat1", 2},
	} {
		if err := checkCreateSessionArgs(c.uid, c.typ, c.class, c.desktop, c.seat, c.vtnr); err != nil {
			errs = append(errs, err)
		} else {
			t.Errorf("%+v passed", c)
		}
	}
	for _, c := range []struct {
		seat, tty string
		vtnr      uint32
	}{{"seat1", "console", 0}, {"seat1", "tty2", 0}, {"", "tty2", 3}} {
		if _, _, _, err := seatFromTTY(c.seat, c.tty, c.vtnr); err != nil {
			errs = append(errs, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{err.Error()}))
		} else {
			t.Errorf("%+v passed", c)
		}
	}
	errs = append(errs, dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{"Invalid leader PID"}))
	for _, e := range errs {
		if e.Name == "org.freedesktop.login1.NoSuchSeat" {
			continue
		}
		if v := varlinkCreateError(e); v.Name != vlErrInvalidParameter {
			t.Errorf("%v -> %s, want InvalidParameter", e.Body, v.Name)
		}
	}
	for _, c := range []struct {
		err  *dbus.Error
		want string
	}{
		{cgroupSetupError("session scope", unix.EACCES), "io.systemd.Login.UnitAllocationFailed"},
		{cgroupSetupError("user slice", unix.ENOSPC), "io.systemd.Login.UnitAllocationFailed"},
		{errnoError(unix.ENOSPC, "x"), vlErrSystem},
		{dbus.NewError("org.freedesktop.login1.NoSuchSeat", []any{"x"}), "io.systemd.Login.NoSuchSeat"},
	} {
		if got := varlinkCreateError(c.err); got.Name != c.want {
			t.Errorf("%s %v -> %s, want %s", c.err.Name, c.err.Body, got.Name, c.want)
		}
	}
}

// A session that cannot be made for a reason of the system's gets the errno
// that D-Bus names, not EIO whatever it was.
func TestVarlinkCreateSessionErrno(t *testing.T) {
	m, path := vlRootManager(t)
	// The counter cannot be written: a directory, not empty so that it stays,
	// is where the new one is to go. This fails for root too.
	if err := os.MkdirAll(filepath.Join(stateRoot, "next-session-id.tmp", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	pid := liveChild(t)
	p, e := vlDial(t, path).call("io.systemd.Login.CreateSession",
		map[string]any{"UID": 1000, "PID": pid, "Type": "tty", "Class": "user"})
	if e != vlErrSystem || p["errno"] != float64(unix.EISDIR) {
		t.Errorf("Varlink: %q %v, want %s with errno %d", e, p, vlErrSystem, unix.EISDIR)
	}
	_, _, _, _, _, _, _, _, derr := m.CreateSession(root, 1000, pid, "", "tty", "user", "", "", 0, "", "", false, "", "", nil)
	if derr == nil || derr.Name != "System.Error.EISDIR" {
		t.Errorf("D-Bus: %v, want System.Error.EISDIR", derr)
	}
	for errno, want := range map[unix.Errno]unix.Errno{
		unix.ENOSPC: unix.ENOSPC, unix.EROFS: unix.EROFS, unix.EDQUOT: unix.EDQUOT, unix.EMFILE: unix.EMFILE,
		unix.ENOMEM: unix.ENOMEM, unix.EACCES: unix.EACCES, unix.ENOENT: unix.ENOENT, unix.EIO: unix.EIO,
		unix.EPERM: unix.EACCES, // one name for both
	} {
		if got := varlinkCreateError(errnoError(errno, "session record")); got.Params["errno"] != int(want) {
			t.Errorf("%v: %s %v, want errno %d", errno, got.Name, got.Params, want)
		}
	}
}

// ReleaseSession is honoured only from inside the session it names.
func TestVarlinkReleaseSessionRefused(t *testing.T) {
	m, path := vlRootManager(t)
	_ = m
	orig := varlinkPeerSession
	peerIn := ""
	varlinkPeerSession = func(uint32, uint32) string { return peerIn }
	t.Cleanup(func() { varlinkPeerSession = orig })
	v := vlDial(t, path)

	if _, e := v.call("io.systemd.Login.ReleaseSession", map[string]any{"Id": "c42"}); e != "io.systemd.Login.NoSuchSession" {
		t.Errorf("unknown id: %q", e)
	}
	if _, e := v.call("io.systemd.Login.ReleaseSession", map[string]any{"Id": "../x"}); e != "io.systemd.Login.NoSuchSession" {
		t.Errorf("bad id: %q", e)
	}
	if _, e := v.call("io.systemd.Login.ReleaseSession", map[string]any{"Id": "c1"}); e != "io.systemd.Login.NoSuchSession" {
		t.Errorf("a peer in no session: %q, want NoSuchSession as systemd answers", e)
	}
	if _, e := v.call("io.systemd.Login.ReleaseSession", nil); e != "io.systemd.Login.NoSuchSession" {
		t.Errorf("self, from no session: %q", e)
	}
	peerIn = "c3"
	if err := writeJSONAtomic(sessionFile("c3"), SessionRecord{ID: "c3", UserID: 1000}); err != nil {
		t.Fatal(err)
	}
	if _, e := v.call("io.systemd.Login.ReleaseSession", map[string]any{"Id": "c1"}); e != vlErrPermissionDenied {
		t.Errorf("another session: %q, want PermissionDenied", e)
	}
	if _, e := v.call("io.systemd.Login.ReleaseSession", map[string]any{"Id": 3}); e != vlErrInvalidParameter {
		t.Errorf("Id a number: %q", e)
	}
	if _, e := v.call("io.systemd.Login.ReleaseSession", map[string]any{"Session": "c1"}); e != vlErrInvalidParameter {
		t.Errorf("unknown parameter: %q", e)
	}
	if !fileExists(sessionFile("c1")) {
		t.Error("c1 is gone")
	}

	// Found in another user's session (a session-<id>.scope made in a
	// delegated subtree, say): still not theirs to release.
	if os.Getuid() == 0 {
		return
	}
	peerIn = "c5"
	if err := writeJSONAtomic(sessionFile("c5"), SessionRecord{ID: "c5", UserID: uint32(os.Getuid()) + 1}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []any{"c5", "self", nil} {
		p := map[string]any{"Id": id}
		if _, e := v.call("io.systemd.Login.ReleaseSession", p); e != vlErrPermissionDenied {
			t.Errorf("another user's session as %v: %q, want PermissionDenied", id, e)
		}
	}
	if !fileExists(sessionFile("c5")) {
		t.Error("another user's session was released")
	}
}

// The record line systemd writes and sd_session_get_extra_device_access()
// reads.
func TestCompatSessionExtraDeviceAccess(t *testing.T) {
	orig := compatRoot
	compatRoot = t.TempDir()
	t.Cleanup(func() { compatRoot = orig })
	for ids, want := range map[string]string{
		"render":       "EXTRA_DEVICE_ACCESS=render\n",
		"render accel": "EXTRA_DEVICE_ACCESS=\"render accel\"\n",
		"":             "",
	} {
		rec := SessionRecord{ID: "c4", UserID: 1000, Type: "tty", Class: "user"}
		if ids != "" {
			rec.ExtraDeviceAccess = strings.Fields(ids)
		}
		if err := writeCompatSessionFile(rec); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(filepath.Join(compatRoot, "sessions", "c4"))
		if want == "" {
			if bytes.Contains(b, []byte("EXTRA_DEVICE_ACCESS")) {
				t.Errorf("no ids, but:\n%s", b)
			}
		} else if !bytes.Contains(b, []byte(want)) {
			t.Errorf("%q: no %q in\n%s", ids, want, b)
		}
	}
	if got := sessionPropValues(SessionRecord{ExtraDeviceAccess: []string{"render"}})["ExtraDeviceAccess"]; len(got.([]string)) != 1 {
		t.Errorf("D-Bus ExtraDeviceAccess %v", got)
	}
}

// The whole path, as root of a user namespace: the default socket,
// SO_PEERCRED's uid 0, a session made through createSession, the reply
// in Varlink spelling, the records, and ReleaseSession from inside.
func TestVarlinkCreateAndReleaseSession(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	vl, err := m.startVarlink()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vl.close(); vl.wg.Wait() })
	fi, err := os.Stat("/run/systemd/io.systemd.Login")
	if err != nil || fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o666 {
		t.Fatalf("socket %v %v, want a 0666 socket", fi, err)
	}
	v := vlDial(t, varlinkSocketPath)
	leader := nsLeader(t)
	p, e := v.call("io.systemd.Login.CreateSession", map[string]any{
		"UID": 0, "PID": map[string]any{"pid": leader}, "Service": "login",
		"Type": "tty", "Class": "user_early", "ExtraDeviceAccess": []string{"render", "debug-appliance"},
		"RemoteHost": "host.example",
	})
	if e != "" {
		t.Fatalf("CreateSession: %s %v", e, p)
	}
	id, _ := p["Id"].(string)
	if !validSessionID(id) || p["RuntimePath"] != "/run/user/0" || p["UID"] != float64(0) ||
		p["Class"] != "user_early" || p["Type"] != "tty" || p["Seat"] != nil || p["VTNr"] != nil {
		t.Errorf("reply %v", p)
	}
	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) {
		t.Fatal("no session record")
	}
	if rec.LeaderPID != leader || rec.Class != "user-early" || !rec.Remote ||
		strings.Join(rec.ExtraDeviceAccess, " ") != "render debug-appliance" {
		t.Errorf("record %+v", rec)
	}
	b, _ := os.ReadFile(compatSessionFile(id))
	if !strings.Contains(string(b), "EXTRA_DEVICE_ACCESS=\"render debug-appliance\"\n") ||
		!strings.Contains(string(b), "CLASS=user-early\n") || !strings.Contains(string(b), "REMOTE=1\n") {
		t.Errorf("compat record:\n%s", b)
	}

	// The test is not in the session's scope (the leader is): from here
	// ReleaseSession is refused, from inside it is done.
	if _, e := v.call("io.systemd.Login.ReleaseSession", map[string]any{"Id": id}); e == "" {
		t.Fatal("released from outside the session")
	}
	orig := varlinkPeerSession
	varlinkPeerSession = func(uint32, uint32) string { return id }
	t.Cleanup(func() { varlinkPeerSession = orig })
	if _, e := v.call("io.systemd.Login.ReleaseSession", map[string]any{"Id": "self"}); e != "" {
		t.Fatalf("ReleaseSession from inside: %s", e)
	}
	if fileExists(sessionFile(id)) || fileExists(compatSessionFile(id)) {
		t.Error("the session's records outlived ReleaseSession")
	}

	// systemd's own client, with the PID triplet pam_systemd sends.
	if _, err := exec.LookPath("varlinkctl"); err != nil {
		return
	}
	leader = nsLeader(t)
	pidref := map[string]any{"pid": leader}
	if fd, err := unix.PidfdOpen(int(leader), 0); err == nil {
		if ino := pidfdInode(fd); ino != 0 {
			pidref["pidfdId"] = ino
		}
		unix.Close(fd)
	}
	if boot, err := localBootID(); err == nil {
		pidref["bootId"] = boot
	}
	args, _ := json.Marshal(map[string]any{"UID": 0, "PID": pidref, "Type": "wayland", "Class": "user"})
	out, err := exec.Command("varlinkctl", "call", varlinkSocketPath, "io.systemd.Login.CreateSession", string(args)).CombinedOutput()
	if err != nil {
		t.Fatalf("varlinkctl call CreateSession: %v\n%s", err, out)
	}
	var r map[string]any
	if err := json.Unmarshal(out, &r); err != nil || r["Type"] != "wayland" || r["Class"] != "user" {
		t.Errorf("varlinkctl reply %v:\n%s", err, out)
	}
}
