package control

import (
	"net"
	"path/filepath"
	"testing"
)

// A query ends when its client has gone, not when it only has no more
// requests.
func TestPeerGone(t *testing.T) {
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	client, err := net.Dial("unix", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	c := &Connection{conn: conn}
	if c.peerGone() {
		t.Error("gone while connected")
	}
	client.(*net.UnixConn).CloseWrite()
	if c.peerGone() {
		t.Error("gone while it waits for the reply")
	}
	client.Close()
	if !c.peerGone() {
		t.Error("not gone after its close")
	}
	conn.Close()
	if !c.peerGone() {
		t.Error("not gone after our close")
	}
}
