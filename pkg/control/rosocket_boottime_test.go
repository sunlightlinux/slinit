package control

import (
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

func roBootTime(t testing.TB, conn net.Conn) BootTimeInfo {
	t.Helper()
	if err := WritePacket(conn, CmdBootTime, nil); err != nil {
		t.Fatal(err)
	}
	info, err := ReadBootTime(func() (uint8, []byte, error) { return ReadPacket(conn) })
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// The boot report on the read-only socket, which any local user may
// ask for, is encoded once per roListTTL like the two lists: every
// request used to walk all services under the graph lock.
func TestReadOnlySocketBootTimeIsCached(t *testing.T) {
	_, ss, ro := setupROServer(t)
	ss.AddService(service.NewInternalService(ss, "one"))

	conn := connectTest(t, ro)
	defer conn.Close()
	first := roBootTime(t, conn)
	ss.AddService(service.NewInternalService(ss, "two"))
	second := roBootTime(t, conn)
	if len(second.Services) != len(first.Services) {
		t.Errorf("second request within %v was computed afresh: %d then %d services",
			roListTTL, len(first.Services), len(second.Services))
	}
	time.Sleep(roListTTL + 50*time.Millisecond)
	if third := roBootTime(t, conn); len(third.Services) != len(first.Services)+1 {
		t.Errorf("reply after %v is stale: %d services, want %d", roListTTL, len(third.Services), len(first.Services)+1)
	}
}

// BenchmarkReadOnlyBootTime is the cost of one CmdBootTime request with
// 2000 services loaded, as a peer of the read-only socket sees it.
func BenchmarkReadOnlyBootTime(b *testing.B) {
	_, ss, ro := setupROServerB(b)
	for i := 0; i < 2000; i++ {
		ss.AddService(service.NewInternalService(ss, fmt.Sprintf("svc-%04d", i)))
	}
	b.ResetTimer()
	for i := 0; i < b.N; {
		conn, err := net.Dial("unix", ro)
		if err != nil {
			b.Fatal(err)
		}
		for n := 0; n < roMaxRequests && i < b.N; n, i = n+1, i+1 {
			roBootTime(b, conn)
		}
		conn.Close()
	}
}
