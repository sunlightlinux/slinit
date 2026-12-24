package bpfiface

import (
	"encoding/binary"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/ebpf"
	"golang.org/x/sys/unix"
)

func list(t *testing.T, lines ...string) List {
	t.Helper()
	var l List
	for _, v := range lines {
		if err := l.Add(v); err != nil {
			t.Fatalf("%q: %v", v, err)
		}
	}
	return l
}

// The lines add up as systemd's config_parse_restrict_network_interfaces.
func TestListAdd(t *testing.T) {
	for _, tc := range []struct {
		lines []string
		on    bool
		want  string
	}{
		{nil, false, ""},
		{[]string{"eth1", "eth2"}, true, "eth1 eth2"},
		{[]string{"eth1,eth2 eth1"}, true, "eth1 eth2"},
		{[]string{"~eth1 eth2"}, true, "~eth1 eth2"},
		{[]string{"eth1 eth2", "~eth1"}, true, "eth2"},
		{[]string{"~eth1 eth2", "eth1"}, true, "~eth2"},
		{[]string{"eth1", ""}, false, ""},
		// The last name taken away leaves a list that allows nothing.
		{[]string{"eth1", "~eth1"}, true, ""},
		// systemd takes the kind anew for an empty set.
		{[]string{"eth1", "~eth1", "~eth2"}, true, "~eth2"},
	} {
		l := list(t, tc.lines...)
		if l.On != tc.on || l.String() != tc.want {
			t.Errorf("%q: on %v %q, want %v %q", tc.lines, l.On, l, tc.on, tc.want)
		}
	}
}

func TestListRefuses(t *testing.T) {
	for _, v := range []string{"~", ",", "eth0 a/b", "a:1", "eth%d", "12", "all", "default", ".", "..", strings.Repeat("a", 128), "\x01x", "ethé"} {
		l := list(t, "lo")
		if err := l.Add(v); err == nil {
			t.Errorf("%q accepted: %q", v, l)
		}
		if l.String() != "lo" {
			t.Errorf("%q changed the list to %q", v, l)
		}
	}
	for _, v := range []string{"lo", "eth0.100", "enp0s31f6", "wg-mgmt", strings.Repeat("a", 127), "br0@x"} {
		if err := ValidName(v); err != nil {
			t.Error(err)
		}
	}
}

// run interprets the program for a context whose word at off is val, as
// the verifier and the kernel would: it fails on an instruction nothing
// reaches and on a jump out of the program. It returns r0 and the word
// afterwards.
func run(t *testing.T, p []ebpf.Insn, off int16, val uint32) (uint64, uint32) {
	t.Helper()
	reached := make([]bool, len(p))
	var walk func(pc int)
	walk = func(pc int) {
		for {
			if pc < 0 || pc >= len(p) {
				t.Fatalf("pc %d out of %+v", pc, p)
			}
			if reached[pc] {
				return
			}
			reached[pc] = true
			switch p[pc].Code {
			case insnExit:
				return
			case insnJumpEqImm:
				walk(pc + 1 + int(p[pc].Off))
			}
			pc++
		}
	}
	walk(0)
	for i, ok := range reached {
		if !ok {
			t.Fatalf("unreachable insn %d in %+v", i, p)
		}
	}
	var r [11]uint64
	for pc := 0; ; pc++ {
		in := p[pc]
		dst, src := in.Regs&0xf, in.Regs>>4
		switch in.Code {
		case insnLoadW:
			if src != 1 || in.Off != off {
				t.Fatalf("bad load %+v", in)
			}
			r[dst] = uint64(val)
		case insnStoreRegW:
			if dst != 1 || in.Off != off {
				t.Fatalf("bad store %+v", in)
			}
			val = uint32(r[src])
		case insnMovImm:
			r[dst] = uint64(int64(in.Imm))
		case insnJumpEqImm:
			if r[dst] == uint64(int64(in.Imm)) {
				pc += int(in.Off)
			}
		case insnExit:
			return r[0], val
		default:
			t.Fatalf("opcode %#x", in.Code)
		}
	}
}

func TestRestrictProgram(t *testing.T) {
	for _, deny := range []bool{false, true} {
		for _, idx := range [][]int{nil, {1}, {7, 3}, {3, 3, 9, 1}} {
			p := restrictProgram(deny, idx)
			for i := 0; i < 12; i++ {
				listed := false
				for _, n := range idx {
					listed = listed || n == i
				}
				// struct __sk_buff's ifindex is its eleventh word.
				got, _ := run(t, p, 40, uint32(i))
				if want := listed != deny; (got == 1) != want || got > 1 {
					t.Errorf("deny %v %v: a packet over %d gives %d, want pass %v", deny, idx, i, got, want)
				}
			}
		}
	}
	many := make([]int, MaxNames)
	for i := range many {
		many[i] = i + 1
	}
	if got, _ := run(t, restrictProgram(false, many), 40, 1); got != 1 {
		t.Error("the first of the most interfaces is not let through")
	}
}

func TestBindProgram(t *testing.T) {
	if r0, bound := run(t, bindProgram(42), 0, 0); r0 != 1 || bound != 42 {
		t.Errorf("r0 %d, bound to %d", r0, bound)
	}
}

// An interface that does not exist is named, and kept out of the filter;
// another failure is an error, not a shorter list.
func TestResolve(t *testing.T) {
	if i, err := index("lo"); err != nil || i < 1 {
		t.Errorf("lo: %d %v", i, err)
	}
	if _, err := index("slinit-none0"); err != unix.ENODEV {
		t.Errorf("an interface that is not there: %v", err)
	}
	defer func(f func(string) (int, error)) { index = f }(index)
	index = func(n string) (int, error) {
		switch n {
		case "eth0":
			return 2, nil
		case "broken":
			return 0, unix.EMFILE
		}
		return 0, unix.ENODEV
	}
	f, missing, err := Resolve(list(t, "~eth0 wlan0"), "")
	if want := (Filter{restrict: true, deny: true, indexes: []int{2}}); err != nil || !reflect.DeepEqual(f, want) || strings.Join(missing, " ") != "wlan0" {
		t.Errorf("found %+v missing %v: %v", f, missing, err)
	}
	if _, _, err := Resolve(list(t, "eth0 broken"), ""); err == nil {
		t.Error("a lookup that failed passed for a missing interface")
	}
	f, missing, err = Resolve(list(t, "wlan0"), "eth0")
	if want := (Filter{restrict: true, bindTo: 2}); err != nil || !reflect.DeepEqual(f, want) || len(missing) != 1 {
		t.Errorf("found %+v missing %v: %v", f, missing, err)
	}
	if _, _, err := Resolve(List{}, "wlan0"); err == nil || !strings.Contains(err.Error(), "wlan0") {
		t.Errorf("bind to an interface that is not there: %v", err)
	}
	if f, _, err := Resolve(List{}, ""); err != nil || f.On() {
		t.Errorf("nothing set: %+v %v", f, err)
	}
}

// A kernel that does not answer does not hold the start for good.
func TestLookupIsBounded(t *testing.T) {
	free := make(chan struct{})
	defer func(f func(string) (int, error), d time.Duration) { index, lookupTimeout = f, d }(index, lookupTimeout)
	index = func(string) (int, error) { <-free; return 1, nil }
	lookupTimeout = 10 * time.Millisecond
	if _, _, err := Resolve(list(t, "eth0"), ""); err == nil || !strings.Contains(err.Error(), "within") {
		t.Errorf("a lookup without an answer: %v", err)
	}
	close(free)
}

// The request names the interface in the attribute that holds it.
func TestLinkRequest(t *testing.T) {
	for name, typ := range map[string]byte{"eth0": unix.IFLA_IFNAME, strings.Repeat("a", 15): unix.IFLA_IFNAME, strings.Repeat("a", 16): unix.IFLA_ALT_IFNAME} {
		b := linkRequest(name)
		at := unix.SizeofNlMsghdr + unix.SizeofIfInfomsg
		if len(b)%4 != 0 || binary.NativeEndian.Uint16(b[at+2:]) != uint16(typ) ||
			string(b[at+4:at+int(binary.NativeEndian.Uint16(b[at:]))]) != name+"\x00" {
			t.Errorf("%s: %x", name, b)
		}
	}
	if _, err := index(strings.Repeat("x", 40)); err != unix.ENODEV {
		t.Errorf("a long name that is not there: %v", err)
	}
	for _, b := range [][]byte{nil, make([]byte, 16), linkRequest("lo")[:20]} {
		if i, err := linkIndex(b); err == nil {
			t.Errorf("%x read as interface %d", b, i)
		}
	}
}
