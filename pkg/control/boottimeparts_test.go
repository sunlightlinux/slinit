package control

import (
	"bufio"
	"bytes"
	"fmt"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A boot-time reply too large for one packet goes in parts and reads
// back whole; a small one is still the single RplyBootTime it was.
func TestBootTimePacketsRoundTrip(t *testing.T) {
	for _, n := range []int{3, 4000} {
		info := BootTimeInfo{BootSvcName: "boot", BootStartNs: 1, BootReadyNs: 2, SoftReboots: 1}
		for i := 0; i < n; i++ {
			info.Services = append(info.Services, BootTimeEntry{
				Name: fmt.Sprintf("a-fairly-long-service-name-%05d", i), StartupNs: int64(i),
				State: service.StateStarted, StartReqNs: int64(i), StartedNs: int64(i + 1),
			})
		}
		payload := EncodeBootTime(info)
		wire := BootTimePackets(payload)
		r := bufio.NewReader(bytes.NewReader(wire))
		var types []uint8
		got, err := ReadBootTime(func() (uint8, []byte, error) {
			t, p, err := ReadPacket(r)
			types = append(types, t)
			return t, p, err
		})
		if err != nil {
			t.Fatalf("%d services: %v", n, err)
		}
		if len(got.Services) != n || got.Services[n-1].Name != info.Services[n-1].Name ||
			got.Services[n-1].StartedNs != int64(n) || got.SoftReboots != 1 {
			t.Errorf("%d services: decoded %d, last %+v", n, len(got.Services), got.Services[len(got.Services)-1])
		}
		if wantParts := (len(payload) - 1) / MaxPayloadSize; len(types)-1 != wantParts || types[len(types)-1] != RplyBootTime {
			t.Errorf("%d services (%d bytes): replies %v", n, len(payload), types)
		}
		if n == 3 && len(types) != 1 {
			t.Errorf("a small reply in parts: %v", types)
		}
	}
}

// Over a real control connection: thousands of services, which closed
// the connection before (the single packet could not be written).
func TestBootTimeManyServices(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	for i := 0; i < 3500; i++ {
		server.services.AddService(service.NewInternalService(server.services, fmt.Sprintf("many-service-with-a-long-name-%05d", i)))
	}
	conn := connectTest(t, sockPath)
	defer conn.Close()
	if err := WritePacket(conn, CmdBootTime, nil); err != nil {
		t.Fatal(err)
	}
	info, err := ReadBootTime(func() (uint8, []byte, error) { return ReadPacket(conn) })
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Services) < 3500 {
		t.Errorf("%d services in the report, want 3500", len(info.Services))
	}
}
