// Package bpfbind is slinit's socket-bind-allow / socket-bind-deny,
// systemd's SocketBindAllow= / SocketBindDeny=: a cgroup/bind4 and a
// cgroup/bind6 program that let a bind(2) of the service's processes
// through or refuse it with EPERM, by address family, transport protocol
// and port. The rules are systemd's (parse_socket_bind_item) and so is
// the decision (socket-bind.bpf.c): a bind an allow rule matches is let
// through, else one a deny rule matches is refused, else it is let
// through. One bind systemd lets through unseen is judged here: an IPv4
// socket given an AF_UNSPEC address, which bind(2) takes for 0.0.0.0.
// systemd keeps the rules in BPF maps its program loops over;
// slinit knows them at start and writes them into the program itself,
// one compare-and-jump block per rule.
package bpfbind

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/ebpf"
	"golang.org/x/sys/unix"
)

// MaxRules is systemd's SOCKET_BIND_MAX_RULES: per list.
const MaxRules = 128

// Rule is one bind rule. Family is 0 (any), AF_INET or AF_INET6; Proto 0
// (any), IPPROTO_TCP or IPPROTO_UDP; NrPorts 0 means any port, else the
// rule covers PortMin .. PortMin+NrPorts-1. As in systemd, the range
// 0-65535 wraps NrPorts to 0, which is any port too.
type Rule struct {
	Family  int
	Proto   int
	NrPorts uint16
	PortMin uint16
}

// Parse reads a rule: [ipv4|ipv6:][tcp|udp:][port[-port]] or any, as
// parse_socket_bind_item does: the tokens in that order, each optional,
// and any (for the ports) matching every port.
func Parse(s string) (Rule, error) {
	var r Rule
	bad := func() (Rule, error) { return Rule{}, fmt.Errorf("invalid socket bind rule %q", s) }
	if s == "" {
		return bad()
	}
	parsers := []func(string) bool{
		func(t string) bool {
			switch t {
			case "ipv4":
				r.Family = unix.AF_INET
			case "ipv6":
				r.Family = unix.AF_INET6
			default:
				return false
			}
			return true
		},
		func(t string) bool {
			switch t {
			case "tcp":
				r.Proto = unix.IPPROTO_TCP
			case "udp":
				r.Proto = unix.IPPROTO_UDP
			default:
				return false
			}
			return true
		},
		func(t string) bool {
			if t == "any" {
				r.NrPorts, r.PortMin = 0, 0
				return true
			}
			lo, hi, ok := portRange(t)
			if !ok {
				return false
			}
			r.NrPorts, r.PortMin = uint16(hi-lo+1), uint16(lo)
			return true
		},
	}
	tokens := strings.Split(s, ":")
	next := 0
	for i, t := range tokens {
		if t == "" {
			return bad()
		}
		ok := false
		for next < len(parsers) && !ok {
			ok = parsers[next](t)
			next++
		}
		if !ok || (next == len(parsers) && i < len(tokens)-1) {
			return bad()
		}
	}
	return r, nil
}

// portRange is parse_ip_port_range with zero allowed: N or N-M, both
// within 0..65535 and N <= M.
func portRange(t string) (int, int, bool) {
	lo, hi, isRange := strings.Cut(t, "-")
	if !isRange {
		hi = lo
	}
	l, err1 := strconv.ParseUint(lo, 10, 32)
	h, err2 := strconv.ParseUint(hi, 10, 32)
	if err1 != nil || err2 != nil || l > 65535 || h > 65535 || h < l {
		return 0, 0, false
	}
	return int(l), int(h), true
}

// ParseList parses each value, refusing more than MaxRules.
func ParseList(vals []string) ([]Rule, error) {
	if len(vals) > MaxRules {
		return nil, fmt.Errorf("%d socket bind rules, at most %d", len(vals), MaxRules)
	}
	out := make([]Rule, 0, len(vals))
	for _, v := range vals {
		r, err := Parse(v)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// struct bpf_sock_addr.
const (
	offUserFamily = 0
	offUserPort   = 24
	offFamily     = 28
	offProtocol   = 36
)

// program assembles the bind program for one address family.
func program(family int, allow, deny []Rule) []ebpf.Insn {
	r := ebpf.Regs
	p := []ebpf.Insn{
		{Code: 0xbf, Regs: r(6, 1)},                     // r6 = ctx
		{Code: 0x61, Regs: r(2, 6), Off: offFamily},     // w2 = ctx->family
		{Code: 0x55, Regs: r(2, 0), Imm: int32(family)}, // if r2 != family: allow
		{Code: 0x61, Regs: r(2, 6), Off: offUserFamily}, // w2 = ctx->user_family
	}
	toAllow := []int{2} // jumps resolved to the allow exit
	if family == unix.AF_INET {
		// The kernel binds an IPv4 socket to an AF_UNSPEC address too
		// (__inet_bind, when the address is 0.0.0.0): it is judged, or
		// it would pass every deny rule. IPv6 refuses one itself.
		p = append(p, ebpf.Insn{Code: 0x15, Regs: r(2, 0), Imm: unix.AF_UNSPEC, Off: 1}) // if r2 == AF_UNSPEC: judge
	}
	toAllow = append(toAllow, len(p))
	p = append(p, []ebpf.Insn{
		{Code: 0x55, Regs: r(2, 0), Imm: int32(family)}, // if r2 != family: allow
		{Code: 0x61, Regs: r(7, 6), Off: offUserPort},   // w7 = ctx->user_port
		{Code: 0xdc, Regs: r(7, 0), Imm: 16},            // r7 = ntohs(r7)
		{Code: 0x61, Regs: r(8, 6), Off: offProtocol},   // w8 = ctx->protocol
	}...)
	var toDeny []int
	// The kernel's verifier refuses an instruction nothing reaches: no
	// rule after one that matches everything is emitted, nor the final
	// jump after it, nor the deny exit when nothing jumps there.
	done := false
	emit := func(rules []Rule, deny bool) {
		for _, ru := range rules {
			if done {
				return
			}
			if ru.Family != 0 && ru.Family != family {
				continue
			}
			var block []ebpf.Insn
			if ru.Proto != 0 {
				block = append(block, ebpf.Insn{Code: 0x55, Regs: r(8, 0), Imm: int32(ru.Proto)}) // if r8 != proto: next
			}
			if ru.NrPorts != 0 {
				hi := int32(ru.PortMin) + int32(ru.NrPorts) - 1
				block = append(block,
					ebpf.Insn{Code: 0xa5, Regs: r(7, 0), Imm: int32(ru.PortMin)}, // if r7 < min: next
					ebpf.Insn{Code: 0x25, Regs: r(7, 0), Imm: hi})                // if r7 > max: next
			}
			for i := range block {
				block[i].Off = int16(len(block) - i) // past the ja below
			}
			p = append(p, block...)
			if deny {
				toDeny = append(toDeny, len(p))
			} else {
				toAllow = append(toAllow, len(p))
			}
			p = append(p, ebpf.Insn{Code: 0x05}) // ja verdict
			done = len(block) == 0
		}
	}
	emit(allow, false)
	emit(deny, true)
	if !done {
		toAllow = append(toAllow, len(p))
		p = append(p, ebpf.Insn{Code: 0x05}) // ja allow: nothing matched
	}
	denyAt := len(p)
	if len(toDeny) > 0 {
		p = append(p,
			ebpf.Insn{Code: 0xb7, Regs: r(0, 0), Imm: 0}, // r0 = refuse (EPERM)
			ebpf.Insn{Code: 0x95},
		)
	}
	allowAt := len(p)
	p = append(p,
		ebpf.Insn{Code: 0xb7, Regs: r(0, 0), Imm: 1}, // r0 = let through
		ebpf.Insn{Code: 0x95},
	)
	for _, i := range toAllow {
		p[i].Off = int16(allowAt - i - 1)
	}
	for _, i := range toDeny {
		p[i].Off = int16(denyAt - i - 1)
	}
	return p
}
