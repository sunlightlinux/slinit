package control

import (
	"bytes"
	"errors"
	"math/rand"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// pidService says it has a PID, for the replies that must not carry it.
type pidService struct{ *service.InternalService }

func (pidService) PID() int { return 0x5EC2E7 }

// FuzzReadOnlySocket sends a byte stream of the fuzzer's to the socket any
// local user may connect to. Whatever it is, the connection ends, without a
// panic, after at most roMaxRequests answers of the few kinds there are; no
// answer holds a PID; and no service is loaded, started, stopped or changed.
func FuzzReadOnlySocket(f *testing.F) {
	pkt := func(cmd uint8, payload []byte) []byte { return appendPacket(nil, cmd, payload) }
	find := pkt(CmdFindService, EncodeServiceName("up"))
	for _, seed := range [][]byte{
		nil,
		{CmdFindService},                   // half a header
		{CmdFindService, 0xff, 0xff, 1, 2}, // the largest length, two bytes of it
		pkt(CmdListServices, nil),
		pkt(CmdListServices5, nil),
		pkt(CmdBootTime, nil),
		bytes.Repeat(pkt(CmdQueryVersion, nil), roMaxRequests+2),
		append(bytes.Clone(find), pkt(CmdServiceStatus5, EncodeHandle(1))...),
		append(bytes.Clone(find), pkt(CmdQueryDescription, EncodeHandle(1))...),
		append(bytes.Clone(find), pkt(CmdServiceStatus5, EncodeHandle(0xffffffff))...),
		append(bytes.Clone(find), pkt(CmdStopService, EncodeHandle(1))...),
		append(bytes.Clone(find), pkt(CmdServiceStatus, EncodeHandle(1))...),
		pkt(CmdFindService, EncodeServiceName("on-disk")),
		pkt(CmdLoadService, EncodeServiceName("on-disk")),
		pkt(CmdFindService, []byte{0xff, 0xff, 'u', 'p'}),
		pkt(CmdFindService, EncodeServiceName(strings.Repeat("x", 4000))),
	} {
		f.Add(seed)
	}
	f.Fuzz(runROFuzz)
}

// TestReadOnlySocketRandomStreams is the same over streams from a fixed
// seed, built mostly of whole packets, so that `go test` covers it.
func TestReadOnlySocketRandomStreams(t *testing.T) {
	rng := rand.New(rand.NewSource(20261224))
	names := []string{"up", "down", "on-disk", "", "../up", "up\x00"}
	for range 300 {
		var stream []byte
		for range 1 + rng.Intn(roMaxRequests+2) {
			cmds := []uint8{CmdQueryVersion, CmdBootTime, CmdListServices, CmdListServices5,
				CmdFindService, CmdServiceStatus5, CmdQueryDescription, uint8(rng.Intn(256))}
			payload := make([]byte, rng.Intn(9))
			rng.Read(payload)
			switch rng.Intn(4) {
			case 0:
				payload = EncodeServiceName(names[rng.Intn(len(names))])
			case 1:
				payload = EncodeHandle(uint32(rng.Intn(4)))
			}
			stream = appendPacket(stream, cmds[rng.Intn(len(cmds))], payload)
		}
		runROFuzz(t, stream[:len(stream)-rng.Intn(2)*rng.Intn(len(stream))])
	}
}

// streamConn is a client that has sent in and hung up its side.
type streamConn struct {
	net.Conn
	in  *bytes.Reader
	out bytes.Buffer
}

func (c *streamConn) Read(p []byte) (int, error)  { return c.in.Read(p) }
func (c *streamConn) Write(p []byte) (int, error) { return c.out.Write(p) }
func (c *streamConn) SetDeadline(time.Time) error { return nil }

func runROFuzz(t *testing.T, stream []byte) {
	loader := &refusingLoader{}
	ss := service.NewServiceSet(&testLogger{})
	ss.SetLoader(loader)
	up := pidService{service.NewInternalService(ss, "up")}
	down := service.NewInternalService(ss, "down")
	ss.AddService(up)
	ss.AddService(down)
	ss.StartService(up)
	before := []service.ServiceState{up.State(), up.TargetState(), down.State(), down.TargetState()}

	conn := &streamConn{in: bytes.NewReader(stream)}
	serveReadOnly(NewServer(ss, "", logging.New(logging.LevelError)), conn)

	answers := 0
	for conn.out.Len() > 0 {
		rply, payload, err := ReadPacket(&conn.out)
		if err != nil {
			t.Fatalf("a reply that is not whole: %v", err)
		}
		answers++
		switch rply {
		case RplySvcInfo: // one of a list, which RplyListDone ends
			answers--
			// The v5 entry has no PID; read as the older one it is too
			// short, or ends in what is no PID either.
			if e, _, err := DecodeSvcInfo(payload); err == nil && e.PID == int32(up.PID()) {
				t.Errorf("the list holds a PID: %+v", e)
			}
		case RplyBootTime:
			info, err := DecodeBootTime(payload)
			if err != nil {
				t.Errorf("boot report: %v", err)
			}
			for _, e := range info.Services {
				if e.PID != 0 {
					t.Errorf("the boot report holds a PID: %+v", e)
				}
			}
		case RplyCPVersion, RplyListDone, RplyNoService, RplyServiceRecord, RplyServiceStatus, RplyDescription:
		case RplyBadReq:
			if conn.out.Len() > 0 {
				t.Errorf("%d bytes after the refusal that ends the connection", conn.out.Len())
			}
		default:
			t.Errorf("reply %d, which this socket has no command for", rply)
		}
	}
	if answers > roMaxRequests {
		t.Errorf("%d answers, want at most %d", answers, roMaxRequests)
	}
	if loader.asked != nil {
		t.Errorf("services were loaded: %q", loader.asked)
	}
	after := []service.ServiceState{up.State(), up.TargetState(), down.State(), down.TargetState()}
	if !slices.Equal(after, before) || len(ss.ListServices()) != 2 {
		t.Errorf("services changed: %v, before %v; %d of them", after, before, len(ss.ListServices()))
	}
}

// refusingLoader notes what it is asked to load.
type refusingLoader struct{ asked []string }

func (l *refusingLoader) LoadService(name string) (service.Service, error) {
	l.asked = append(l.asked, name)
	return nil, errors.New("not here")
}

func (l *refusingLoader) ReloadService(svc service.Service) (service.Service, error) {
	return l.LoadService(svc.Name())
}

func (l *refusingLoader) ServiceDirs() []string { return nil }
