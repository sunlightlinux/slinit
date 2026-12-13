package config

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// TestSocketAcceptFDsThroughTheLoader runs a service with socket-accept
// and socket-accept-fds = listen-fds the way slinit does, from its
// description through the real loader, the service set and
// process.StartProcess, with a built slinit-inetd as the helper: the
// supervised process is slinit-inetd with --fds=listen-fds before the
// command, and a connection reaches an instance as fd 3 with
// LISTEN_FDS=1, LISTEN_PID its own pid and LISTEN_FDNAMES the
// socket-fdname.
func TestSocketAcceptFDsThroughTheLoader(t *testing.T) {
	if testing.Short() {
		t.Skip("builds slinit-inetd")
	}
	tmp := t.TempDir()
	inetd := filepath.Join(tmp, "slinit-inetd")
	if out, err := exec.Command("go", "build", "-o", inetd,
		"github.com/sunlightlinux/slinit/cmd/slinit-inetd").CombinedOutput(); err != nil {
		t.Fatalf("building slinit-inetd: %v\n%s", err, out)
	}
	handler := filepath.Join(tmp, "handler.sh")
	if err := os.WriteFile(handler, []byte(`p=no; [ "$LISTEN_PID" = "$$" ] && p=pid-ok
echo "$LISTEN_FDS $LISTEN_FDNAMES $p" >&3
read l <&3
echo "got $l" >&3
`), 0o644); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback tcp: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()

	dir := t.TempDir()
	writeServiceFile(t, dir, "acceptfds", fmt.Sprintf(`type = process
command = /bin/sh %s
socket-listen = tcp:%s
socket-accept = yes
socket-accept-fds = listen-fds
socket-fdname = web
`, handler, addr))
	ss := service.NewServiceSet(&testReloadLogger{})
	ss.SetInetdPath(inetd)
	l := NewDirLoader(ss, []string{dir})
	ss.SetLoader(l)
	svc, err := l.LoadService("acceptfds")
	if err != nil {
		t.Fatal(err)
	}
	ss.StartService(svc)
	t.Cleanup(func() {
		ss.StopService(svc)
		waitState(t, svc, service.StateStopped)
	})
	waitState(t, svc, service.StateStarted)

	// STARTED can come before the exec: until then the child shows the
	// command line of the test binary it was forked from (seen on the CI
	// runner), and it is empty while the exec is under way.
	var b []byte
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		b, err = os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", svc.PID()))
		if err != nil {
			t.Fatalf("supervised process: %v", err)
		}
		if strings.HasPrefix(string(b), inetd+"\x00") || time.Now().After(end) {
			break
		}
	}
	argv := strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
	if want := []string{inetd, "--fds=listen-fds", "--", "/bin/sh", handler}; !slices.Equal(argv, want) {
		t.Errorf("supervised process runs %q, want %q", argv, want)
	}

	var conn net.Conn
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if conn, err = net.Dial("tcp", addr); err == nil || time.Now().After(end) {
			break
		}
	}
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write([]byte("ping\n")); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read: %v (%q)", err, got)
	}
	if want := "1 web pid-ok\ngot ping\n"; string(got) != want {
		t.Errorf("the instance said %q on fd 3, want %q", got, want)
	}
}
