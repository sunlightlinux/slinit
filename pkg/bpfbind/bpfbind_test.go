package bpfbind

import (
	"encoding/binary"
	"math/rand"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/ebpf"
	"golang.org/x/sys/unix"
)

// bind is one bind(2) the program judges.
type bind struct {
	userFamily, family int
	proto              int
	port               uint16
}

// run interprets the program over the subset of eBPF it emits, as the
// kernel runs it; it fails on anything else, a jump out of the program
// or a fall off its end. It returns whether the bind is let through.
func run(t *testing.T, p []ebpf.Insn, b bind) bool {
	t.Helper()
	reachable(t, p)
	ctx := map[int16]uint32{
		offUserFamily: uint32(b.userFamily),
		offFamily:     uint32(b.family),
		offProtocol:   uint32(b.proto),
	}
	// user_port: the be16 as the kernel loads it, zero-extended.
	var be [2]byte
	binary.BigEndian.PutUint16(be[:], b.port)
	ctx[offUserPort] = uint32(binary.NativeEndian.Uint16(be[:]))
	var r [11]uint64
	for pc, steps := 0, 0; ; pc, steps = pc+1, steps+1 {
		if pc < 0 || pc >= len(p) || steps > 10000 {
			t.Fatalf("pc %d out of the program (len %d)", pc, len(p))
		}
		in := p[pc]
		dst, src := in.Regs&0xf, in.Regs>>4
		switch in.Code {
		case 0xbf: // mov64 reg
			r[dst] = r[src]
		case 0x61: // ldxw
			v, ok := ctx[in.Off]
			if src != 6 || !ok {
				t.Fatalf("bad load %+v", in)
			}
			r[dst] = uint64(v)
		case 0xdc: // be16
			if in.Imm != 16 {
				t.Fatalf("bad endian %+v", in)
			}
			var b [2]byte
			binary.NativeEndian.PutUint16(b[:], uint16(r[dst]))
			r[dst] = uint64(binary.BigEndian.Uint16(b[:]))
		case 0x55: // jne imm
			if r[dst] != uint64(int64(in.Imm)) {
				pc += int(in.Off)
			}
		case 0x15: // jeq imm
			if r[dst] == uint64(int64(in.Imm)) {
				pc += int(in.Off)
			}
		case 0xa5: // jlt imm
			if r[dst] < uint64(int64(in.Imm)) {
				pc += int(in.Off)
			}
		case 0x25: // jgt imm
			if r[dst] > uint64(int64(in.Imm)) {
				pc += int(in.Off)
			}
		case 0x05:
			pc += int(in.Off)
		case 0xb7:
			r[dst] = uint64(int64(in.Imm))
		case 0x95:
			return r[0] == 1
		default:
			t.Fatalf("opcode %#x", in.Code)
		}
	}
}

// model is systemd's socket-bind.bpf.c, read over the rule lists as its
// maps hold them, but for an AF_UNSPEC address on an IPv4 socket, which
// the kernel binds as 0.0.0.0.
func model(b bind, hook int, allow, deny []Rule) bool {
	if hook == unix.AF_INET && b.userFamily == unix.AF_UNSPEC {
		b.userFamily = unix.AF_INET
	}
	if b.userFamily != hook || b.family != hook {
		return true
	}
	match := func(rules []Rule) bool {
		for _, r := range rules {
			if (r.Family == 0 || r.Family == b.userFamily) && (r.Proto == 0 || r.Proto == b.proto) &&
				(r.NrPorts == 0 || (uint32(b.port) >= uint32(r.PortMin) && uint32(b.port) < uint32(r.PortMin)+uint32(r.NrPorts))) {
				return true
			}
		}
		return false
	}
	if match(allow) {
		return true
	}
	return !match(deny)
}

func mustParse(t *testing.T, vals ...string) []Rule {
	t.Helper()
	rs, err := ParseList(vals)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// The man page's examples.
func TestProgramExamples(t *testing.T) {
	tcp4 := func(port uint16) bind { return bind{unix.AF_INET, unix.AF_INET, unix.IPPROTO_TCP, port} }
	udp6 := func(port uint16) bind { return bind{unix.AF_INET6, unix.AF_INET6, unix.IPPROTO_UDP, port} }
	for _, tc := range []struct {
		allow, deny []string
		b           bind
		want        bool
	}{
		{[]string{"ipv6:10000-65535"}, []string{"any"}, udp6(10000), true},
		{[]string{"ipv6:10000-65535"}, []string{"any"}, udp6(9999), false},
		{[]string{"ipv6:10000-65535"}, []string{"any"}, tcp4(20000), false},
		{[]string{"1234", "4321"}, []string{"any"}, tcp4(4321), true},
		{[]string{"1234", "4321"}, []string{"any"}, tcp4(1235), false},
		{nil, []string{"ipv6"}, udp6(53), false},
		{nil, []string{"ipv6"}, tcp4(53), true},
		{[]string{"tcp"}, []string{"any"}, udp6(53), false},
		{[]string{"tcp"}, []string{"any"}, tcp4(0), true},
		{nil, []string{"any"}, tcp4(0), false}, // any covers port 0 too, as systemd's nr_ports=0
		{nil, []string{"ipv4:udp:53"}, tcp4(53), true},
		{nil, []string{"0-65535"}, tcp4(1), false}, // wraps to any
		{nil, nil, tcp4(1), true},
		// A socket bound with another family's address is let through,
		// as systemd's hooks do.
		{nil, []string{"any"}, bind{unix.AF_INET6, unix.AF_INET, unix.IPPROTO_TCP, 80}, true},
		// But an AF_UNSPEC address, which the kernel binds an IPv4
		// socket to, is judged as the IPv4 one it is.
		{nil, []string{"any"}, bind{unix.AF_UNSPEC, unix.AF_INET, unix.IPPROTO_TCP, 80}, false},
		{[]string{"tcp:80"}, []string{"any"}, bind{unix.AF_UNSPEC, unix.AF_INET, unix.IPPROTO_TCP, 80}, true},
		{nil, []string{"ipv4:tcp:80"}, bind{unix.AF_UNSPEC, unix.AF_INET, unix.IPPROTO_TCP, 80}, false},
	} {
		allow, deny := mustParse(t, tc.allow...), mustParse(t, tc.deny...)
		hook := tc.b.family
		if got := run(t, program(hook, allow, deny), tc.b); got != tc.want {
			t.Errorf("allow %q deny %q, %+v: got %v, want %v", tc.allow, tc.deny, tc.b, got, tc.want)
		}
	}
}

// Random rule lists and binds: the program decides as systemd's does.
func TestProgramMatchesSystemd(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	fams := []int{0, unix.AF_INET, unix.AF_INET6}
	protos := []int{0, unix.IPPROTO_TCP, unix.IPPROTO_UDP}
	ports := []uint16{0, 1, 22, 53, 79, 80, 81, 443, 1023, 1024, 65535}
	rule := func() Rule {
		r := Rule{Family: fams[rnd.Intn(3)], Proto: protos[rnd.Intn(3)]}
		if rnd.Intn(3) > 0 {
			lo := ports[rnd.Intn(len(ports))]
			hi := lo + uint16(rnd.Intn(100))
			if hi < lo {
				hi = 65535
			}
			r.PortMin, r.NrPorts = lo, hi-lo+1
		}
		return r
	}
	for i := 0; i < 3000; i++ {
		var allow, deny []Rule
		for n := rnd.Intn(4); n > 0; n-- {
			allow = append(allow, rule())
		}
		for n := rnd.Intn(4); n > 0; n-- {
			deny = append(deny, rule())
		}
		for _, hook := range []int{unix.AF_INET, unix.AF_INET6} {
			p := program(hook, allow, deny)
			for j := 0; j < 20; j++ {
				b := bind{hook, hook, protos[rnd.Intn(3)], ports[rnd.Intn(len(ports))] + uint16(rnd.Intn(3))}
				if rnd.Intn(10) == 0 {
					b.userFamily = fams[rnd.Intn(3)]
				}
				if got, want := run(t, p, b), model(b, hook, allow, deny); got != want {
					t.Fatalf("allow %+v deny %+v, %+v: program %v, systemd %v", allow, deny, b, got, want)
				}
			}
		}
	}
}

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Rule
		bad  bool
	}{
		{in: "any", want: Rule{}},
		{in: "ipv4", want: Rule{Family: unix.AF_INET}},
		{in: "ipv6:tcp", want: Rule{Family: unix.AF_INET6, Proto: unix.IPPROTO_TCP}},
		{in: "udp:53", want: Rule{Proto: unix.IPPROTO_UDP, PortMin: 53, NrPorts: 1}},
		{in: "ipv4:tcp:80-89", want: Rule{Family: unix.AF_INET, Proto: unix.IPPROTO_TCP, PortMin: 80, NrPorts: 10}},
		{in: "ipv6:any", want: Rule{Family: unix.AF_INET6}},
		{in: "0", want: Rule{PortMin: 0, NrPorts: 1}}, // allow_zero, as systemd parses it
		{in: "0-65535", want: Rule{}},
		{in: "", bad: true},
		{in: "tcp:ipv4", bad: true},
		{in: "ipv4:tcp:80:x", bad: true},
		{in: "tcp:", bad: true},
		{in: ":80", bad: true},
		{in: "90-80", bad: true},
		{in: "65536", bad: true},
		{in: "sctp", bad: true},
		{in: "ipv4:ipv6", bad: true},
		{in: "-80", bad: true},
		{in: "+80", bad: true},
	} {
		got, err := Parse(tc.in)
		if tc.bad {
			if err == nil {
				t.Errorf("%q: accepted as %+v", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%q: %+v %v, want %+v", tc.in, got, err, tc.want)
		}
	}
	many := make([]string, MaxRules+1)
	for i := range many {
		many[i] = "any"
	}
	if _, err := ParseList(many); err == nil {
		t.Error("more than MaxRules accepted")
	}
}

// reachable fails on an instruction no path reaches, which the kernel's
// verifier refuses ("unreachable insn").
func reachable(t *testing.T, p []ebpf.Insn) {
	t.Helper()
	seen := make([]bool, len(p))
	var walk func(int)
	walk = func(pc int) {
		for pc >= 0 && pc < len(p) && !seen[pc] {
			seen[pc] = true
			in := p[pc]
			switch in.Code {
			case 0x95:
				return
			case 0x05:
				pc += int(in.Off) + 1
				continue
			case 0x15, 0x55, 0xa5, 0x25:
				walk(pc + int(in.Off) + 1)
			}
			pc++
		}
	}
	walk(0)
	for i, ok := range seen {
		if !ok {
			t.Fatalf("unreachable insn %d in %+v", i, p)
		}
	}
}
