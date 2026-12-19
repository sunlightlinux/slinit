package main

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// manager stands in for the service manager: it reads every datagram,
// closes the descriptors one carries (which answers a barrier), and
// hands on the messages other than BARRIER=1.
type manager struct {
	msgs     chan string
	barriers chan struct{}
}

func listen(t *testing.T, name string) *manager {
	t.Helper()
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: name, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	m := &manager{msgs: make(chan string, 16), barriers: make(chan struct{}, 16)}
	go func() {
		buf, oob := make([]byte, 4096), make([]byte, 256)
		for {
			n, oobn, _, _, err := c.ReadMsgUnix(buf, oob)
			if err != nil {
				return
			}
			nfds := 0
			if scms, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil {
				for _, s := range scms {
					fds, _ := syscall.ParseUnixRights(&s)
					nfds += len(fds)
					for _, fd := range fds {
						syscall.Close(fd)
					}
				}
			}
			if string(buf[:n]) == "BARRIER=1" {
				m.barriers <- struct{}{}
				continue
			}
			msg := string(buf[:n])
			if nfds > 0 {
				msg += fmt.Sprintf(" [fds=%d]", nfds)
			}
			m.msgs <- msg
		}
	}()
	return m
}

func recv(t *testing.T, m *manager) string {
	t.Helper()
	select {
	case s := <-m.msgs:
		return s
	case <-time.After(2 * time.Second):
		t.Fatal("no message")
	}
	return ""
}

func TestNotifyMessages(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "n.sock")
	c := listen(t, sock)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--ready"}, "READY=1"},
		{[]string{"--ready", "--status=up and running"}, "READY=1\nSTATUS=up and running"},
		{[]string{"WATCHDOG=1"}, "WATCHDOG=1"},
		{[]string{"--stopping"}, "STOPPING=1"},
		{[]string{"--pid=1234"}, "MAINPID=1234"},
		{[]string{"--pid=self"}, "MAINPID=" + strconv.Itoa(os.Getpid())},
		// getopt_long forms systemd-notify takes: the value as the next
		// word, "--" ending the options, a unique prefix of a name.
		{[]string{"--status", "loading cache"}, "STATUS=loading cache"},
		{[]string{"--ready", "--", "WATCHDOG=1"}, "READY=1\nWATCHDOG=1"},
		{[]string{"--rea"}, "READY=1"},
		{[]string{"--stat", "x", "--ready"}, "STATUS=x\nREADY=1"},
	} {
		var out, errb bytes.Buffer
		if rc := run(tc.args, sock, &out, &errb); rc != 0 {
			t.Fatalf("%v: exit %d: %s", tc.args, rc, errb.String())
		}
		if got := recv(t, c); got != tc.want {
			t.Errorf("%v: sent %q, want %q", tc.args, got, tc.want)
		}
	}
}

// An abstract socket, written "@name" in $NOTIFY_SOCKET as systemd
// writes it.
func TestNotifyAbstractSocket(t *testing.T) {
	name := "slinit-notify-test-" + strconv.Itoa(os.Getpid())
	c := listen(t, "\x00"+name)
	var out, errb bytes.Buffer
	if rc := run([]string{"--ready"}, "@"+name, &out, &errb); rc != 0 {
		t.Fatalf("exit %d: %s", rc, errb.String())
	}
	if got := recv(t, c); got != "READY=1" {
		t.Errorf("sent %q", got)
	}
}

func TestNotifyFailures(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "n.sock")
	listen(t, sock)
	for _, tc := range []struct {
		args   []string
		socket string
	}{
		{[]string{"--ready"}, ""},              // no $NOTIFY_SOCKET
		{[]string{"--ready"}, "relative.sock"}, // neither a path nor abstract
		{nil, sock},                            // nothing to send
		{[]string{"--frobnicate"}, sock},       // unknown option
		{[]string{"NOEQUALS"}, sock},           // not VARIABLE=VALUE
		{[]string{"--pid=0"}, sock},            // invalid pid
		{[]string{"--booted"}, sock},           // not systemd
	} {
		var out, errb bytes.Buffer
		if rc := run(tc.args, tc.socket, &out, &errb); rc == 0 {
			t.Errorf("%v with socket %q: exit 0, want a failure", tc.args, tc.socket)
		}
	}
}

// The barrier: by default slinit-notify waits until the manager has
// closed the descriptor sent after the message; --no-block does not
// send one; a manager that never answers is an error after the timeout.
func TestNotifyBarrier(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "n.sock")
	m := listen(t, sock)
	var out, errb bytes.Buffer
	if rc := run([]string{"--ready"}, sock, &out, &errb); rc != 0 {
		t.Fatalf("exit %d: %s", rc, errb.String())
	}
	recv(t, m)
	select {
	case <-m.barriers:
	case <-time.After(time.Second):
		t.Fatal("no BARRIER=1 sent")
	}
	if rc := run([]string{"--no-block", "--ready"}, sock, &out, &errb); rc != 0 {
		t.Fatalf("--no-block: exit %d", rc)
	}
	recv(t, m)
	select {
	case <-m.barriers:
		t.Error("--no-block sent a barrier")
	case <-time.After(200 * time.Millisecond):
	}

	// A manager that reads nothing: the barrier times out.
	old := barrierTimeout
	barrierTimeout = 200 * time.Millisecond
	defer func() { barrierTimeout = old }()
	mute := filepath.Join(t.TempDir(), "mute.sock")
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: mute, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	errb.Reset()
	if rc := run([]string{"--ready"}, mute, &out, &errb); rc == 0 {
		t.Error("an unanswered barrier exited 0")
	}
}

// --reloading carries the CLOCK_MONOTONIC time, as systemd-notify's does.
func TestReloadingHasMonotonic(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "n.sock")
	c := listen(t, sock)
	var out, errb bytes.Buffer
	if rc := run([]string{"--reloading"}, sock, &out, &errb); rc != 0 {
		t.Fatalf("exit %d: %s", rc, errb.String())
	}
	got := recv(t, c)
	us, ok := strings.CutPrefix(got, "RELOADING=1\nMONOTONIC_USEC=")
	n, err := strconv.ParseInt(us, 10, 64)
	if !ok || err != nil || n <= 0 {
		t.Errorf("sent %q", got)
	}
}

// --fd stores descriptors (FDSTORE=1, FDNAME= with --fdname), sent with
// the message; --fdstore-wipe sends FDSTOREWIPE=; the two do not mix.
func TestFDStoreOptions(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "n.sock")
	c := listen(t, sock)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	var out, errb bytes.Buffer
	if rc := run([]string{"--fd=" + strconv.Itoa(int(r.Fd())), "--fdname=pipe"}, sock, &out, &errb); rc != 0 {
		t.Fatalf("exit %d: %s", rc, errb.String())
	}
	if got := recv(t, c); got != "FDSTORE=1\nFDNAME=pipe [fds=1]" {
		t.Errorf("sent %q", got)
	}
	if rc := run([]string{"--fdstore-wipe=conn-*"}, sock, &out, &errb); rc != 0 {
		t.Fatalf("exit %d: %s", rc, errb.String())
	}
	if got := recv(t, c); got != "FDSTOREWIPE=conn-*" {
		t.Errorf("sent %q", got)
	}
	if rc := run([]string{"--fdstore-wipe="}, sock, &out, &errb); rc != 0 {
		t.Fatalf("empty wipe: exit %d: %s", rc, errb.String())
	}
	if got := recv(t, c); got != "FDSTOREWIPE=*" {
		t.Errorf("empty --fdstore-wipe= sent %q, want everything", got)
	}
	for _, bad := range [][]string{
		{"--fd=999999"},
		{"--fdname=x", "--ready"},
		{"--fd=" + strconv.Itoa(int(r.Fd())), "--fdstore-wipe=*"},
		{"--exec", "--ready"},
	} {
		if rc := run(bad, sock, &out, &errb); rc == 0 {
			t.Errorf("%v accepted", bad)
		}
	}
}
