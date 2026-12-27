package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// TestMain runs main in a child of the test binary, for runCommand.
func TestMain(m *testing.M) {
	// Never the machine's own login manager: the tests run as a user, and
	// a reboot asked of the real one may be granted. A test that wants a
	// login manager gives its own (asUser).
	connectLogind = func() (logindCaller, func(), error) {
		return nil, nil, errors.New("the tests have no system bus")
	}
	if args := os.Getenv("SLINIT_SHUTDOWN_TEST_ARGS"); args != "" {
		defaultSystemSocket = os.Getenv("SLINIT_SHUTDOWN_TEST_SOCKET") // never the real one
		os.Args = strings.Split(args, "\x1f")
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// runCommand runs the command line args (argv[0] first) against serve, the
// slinit at the other end of a passed descriptor, so that no test can reach
// the real one. It returns what the command printed and how it ended.
func runCommand(t *testing.T, args []string, serve func(conn net.Conn)) (string, error) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	ours, theirs := os.NewFile(uintptr(fds[0]), "ours"), os.NewFile(uintptr(fds[1]), "theirs")
	conn, err := net.FileConn(ours)
	ours.Close()
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	cmd := exec.Command("/proc/self/exe")
	cmd.Env = append(os.Environ(), "SLINIT_CS_FD=3",
		"SLINIT_SHUTDOWN_TEST_ARGS="+strings.Join(append(args, "--use-passed-cfd"), "\x1f"))
	cmd.ExtraFiles = []*os.File{theirs}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	theirs.Close()
	serve(conn)
	// The connection stays open: the command is to end by itself.
	stuck := time.AfterFunc(30*time.Second, func() { _ = cmd.Process.Kill() })
	defer stuck.Stop()
	err = cmd.Wait()
	conn.Close()
	return out.String(), err
}

// answer reads one request and replies to it.
func answer(t *testing.T, conn net.Conn, rply uint8, payload []byte) (uint8, []byte) {
	t.Helper()
	cmd, req, err := control.ReadPacket(conn)
	if err != nil {
		t.Errorf("no request: %v", err)
		return 0, nil
	}
	if err := control.WritePacket(conn, rply, payload); err != nil {
		t.Errorf("answering %d: %v", cmd, err)
	}
	return cmd, req
}

func versionReply() []byte {
	v := binary.LittleEndian.AppendUint16(nil, control.MinCompatVersion)
	return binary.LittleEndian.AppendUint16(v, control.CPVersion)
}

// Once its request was accepted the command is done. It waited in an empty
// select, which the Go runtime takes for a deadlock in a program built
// without cgo: every `reboot` ended with a stack trace and status 2. Built
// with cgo, as here, it never ended.
func TestAnAcceptedShutdownEndsTheCommand(t *testing.T) {
	out, err := runCommand(t, []string{"slinit-reboot"}, func(conn net.Conn) {
		answer(t, conn, control.RplyCPVersion, versionReply())
		if cmd, p := answer(t, conn, control.RplyACK, nil); cmd != control.CmdShutdown || len(p) != 1 || p[0] != uint8(service.ShutdownReboot) {
			t.Errorf("request %d %v, want a reboot", cmd, p)
		}
	})
	if err != nil {
		t.Errorf("the command failed after an accepted request: %v\n%s", err, out)
	}
}
