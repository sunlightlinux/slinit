// Package bpfiface is slinit's restrict-network-interfaces and
// bind-network-interface, systemd's RestrictNetworkInterfaces= and
// BindNetworkInterface=.
//
// The first is a cgroup/skb program on ingress and egress that passes or
// drops each packet of the service's sockets by the interface it goes
// over (restrict-ifaces.bpf.c). The second is a cgroup/sock_create
// program that binds every IP socket the service's processes make to one
// interface, as "ip vrf exec" does (bind-iface.bpf.c). systemd keeps the
// interface indexes in a BPF map; slinit knows them at the start and
// writes them into the program.
package bpfiface

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/ebpf"
)

// MaxNames bounds a List: each name is an instruction, and the verdict
// must stay in a jump's reach.
const MaxNames = 1024

// maxName is the length of the longest alternative name (ALTIFNAMSIZ).
const maxName = 127

// List is what the restrict-network-interfaces lines of a service add up
// to. On is false when there was none, which filters nothing; a list
// that is On with no name left lets no packet through (allow-list) or
// every one (deny-list).
type List struct {
	On    bool
	Deny  bool
	Names []string
}

// ValidName reports why s cannot be an interface's name (systemd's
// ifname_valid_full), or nil. An interface's own name is at most 15 bytes,
// an alternative one at most 127.
func ValidName(s string) error {
	bad := func(why string) error { return fmt.Errorf("%q is not a network interface name: %s", s, why) }
	switch {
	case s == "":
		return bad("empty")
	case len(s) > maxName:
		return bad(fmt.Sprintf("longer than %d bytes", maxName))
	case s == "." || s == ".." || s == "all" || s == "default":
		return bad("reserved")
	case strings.Trim(s, "0123456789") == "":
		return bad("only digits")
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c >= 0x7f || c == ':' || c == '/' || c == '%' {
			return bad(fmt.Sprintf("holds %q", c))
		}
	}
	return nil
}

// Words splits a restrict-network-interfaces value into its names,
// separated by blanks or commas, and whether they are after a "~".
func Words(value string) (deny bool, names []string) {
	value = strings.TrimSpace(value)
	value, deny = strings.CutPrefix(value, "~")
	return deny, strings.FieldsFunc(value, func(r rune) bool { return strings.ContainsRune(", \t\n\r", r) })
}

// Add merges one line into the list, as
// config_parse_restrict_network_interfaces does: the first line says
// whether the list allows or denies, a later one of the same kind adds
// its names and one of the other kind takes them away. An empty value
// starts the list over. The list is left as it was when it fails.
func (l *List) Add(value string) error {
	if strings.TrimSpace(value) == "" {
		*l = List{}
		return nil
	}
	deny, names := Words(value)
	if len(names) == 0 {
		return errors.New("no interface named")
	}
	for _, n := range names {
		if err := ValidName(n); err != nil {
			return err
		}
	}
	out := List{On: true, Deny: l.Deny, Names: slices.Clone(l.Names)}
	if len(out.Names) == 0 {
		out.Deny = deny
	}
	for _, n := range names {
		at := slices.Index(out.Names, n)
		switch {
		case deny != out.Deny && at >= 0:
			out.Names = slices.Delete(out.Names, at, at+1)
		case deny == out.Deny && at < 0:
			out.Names = append(out.Names, n)
		}
	}
	if len(out.Names) > MaxNames {
		return fmt.Errorf("more than %d interfaces", MaxNames)
	}
	*l = out
	return nil
}

// String is the list as one line's value.
func (l List) String() string {
	if l.Deny {
		return "~" + strings.Join(l.Names, " ")
	}
	return strings.Join(l.Names, " ")
}

const (
	skbIfindex    = 40 // struct __sk_buff.ifindex
	sockBoundIf   = 0  // struct bpf_sock.bound_dev_if
	verdictDrop   = 0
	verdictPass   = 1
	insnLoadW     = 0x61 // dst = *(u32 *)(src + off)
	insnStoreRegW = 0x63 // *(u32 *)(dst + off) = src
	insnMovImm    = 0xb7
	insnJumpEqImm = 0x15
	insnExit      = 0x95
)

// restrictProgram passes the packets over one of the interfaces and
// drops the others, or the reverse with deny.
func restrictProgram(deny bool, ifindexes []int) []ebpf.Insn {
	r := ebpf.Regs
	hit, miss := int32(verdictPass), int32(verdictDrop)
	if deny {
		hit, miss = miss, hit
	}
	idx := slices.Clone(ifindexes)
	slices.Sort(idx)
	idx = slices.Compact(idx)
	p := []ebpf.Insn{{Code: insnLoadW, Regs: r(2, 1), Off: skbIfindex}}
	for i, n := range idx {
		// To the hit verdict, past the comparisons left and the miss.
		p = append(p, ebpf.Insn{Code: insnJumpEqImm, Regs: r(2, 0), Off: int16(len(idx) - i - 1 + 2), Imm: int32(n)})
	}
	p = append(p, ebpf.Insn{Code: insnMovImm, Regs: r(0, 0), Imm: miss}, ebpf.Insn{Code: insnExit})
	if len(idx) > 0 { // else nothing reaches it, which the verifier refuses
		p = append(p, ebpf.Insn{Code: insnMovImm, Regs: r(0, 0), Imm: hit}, ebpf.Insn{Code: insnExit})
	}
	return p
}

// bindProgram binds each new socket to the interface.
func bindProgram(ifindex int) []ebpf.Insn {
	r := ebpf.Regs
	return []ebpf.Insn{
		{Code: insnMovImm, Regs: r(2, 0), Imm: int32(ifindex)},
		{Code: insnStoreRegW, Regs: r(1, 2), Off: sockBoundIf},
		{Code: insnMovImm, Regs: r(0, 0), Imm: verdictPass},
		{Code: insnExit},
	}
}
