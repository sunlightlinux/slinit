package service

import (
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// socket-protocol = mptcp-auto opens an MPTCP listener where the kernel
// has MPTCP and a TCP one where it does not; mptcp refuses the latter.
func TestSocketProtocolMPTCP(t *testing.T) {
	set := NewServiceSet(&testLogger{})
	s := NewProcessService(set, "mp")

	s.SetSocketProtocol("mptcp-auto")
	f, err := s.openOneSocket("tcp4:127.0.0.1:0", s.listenerAttrs(0))
	if err != nil {
		t.Fatalf("mptcp-auto: %v", err)
	}
	proto, err := unix.GetsockoptInt(int(f.Fd()), unix.SOL_SOCKET, unix.SO_PROTOCOL)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	kernelHas := false
	if b, err := os.ReadFile("/proc/sys/net/mptcp/enabled"); err == nil && strings.TrimSpace(string(b)) == "1" {
		kernelHas = true
	}
	if kernelHas && proto != unix.IPPROTO_MPTCP {
		t.Errorf("MPTCP enabled on this kernel, but the listener is protocol %d", proto)
	}
	if !kernelHas && proto != unix.IPPROTO_TCP {
		t.Errorf("no MPTCP here, and the fallback is protocol %d, not TCP", proto)
	}

	s.SetSocketProtocol("mptcp")
	f, err = s.openOneSocket("tcp4:127.0.0.1:0", s.listenerAttrs(0))
	if kernelHas && err != nil {
		t.Errorf("mptcp with MPTCP available: %v", err)
	}
	if !kernelHas && err == nil {
		t.Error("mptcp without MPTCP opened a TCP listener instead of refusing")
	}
	if f != nil {
		f.Close()
	}

	s.SetSocketProtocol("")
	f, err = s.openOneSocket("tcp4:127.0.0.1:0", s.listenerAttrs(0))
	if err != nil {
		t.Fatal(err)
	}
	proto, _ = unix.GetsockoptInt(int(f.Fd()), unix.SOL_SOCKET, unix.SO_PROTOCOL)
	f.Close()
	if proto != unix.IPPROTO_TCP {
		t.Errorf("no socket-protocol: protocol %d, want TCP", proto)
	}
}
