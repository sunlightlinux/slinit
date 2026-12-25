// net-iface sends one packet over a network interface named in one of
// several ways, and tells over which interface packets left. For
// 591-interface-leaving; no tool of the test image can name one per packet.
//
//	net-iface send HOW DEST IFACE TOKEN   prints "sent" or the errno
//	net-iface watch                       prints "IFACE TOKEN" for each packet sent
//	net-iface vrf NAME TABLE              makes a VRF, which busybox ip cannot
//
// HOW: udp4, raw4, udp6, raw6: the kernel chooses the interface, unless IFACE
// is not "-": then the packet names it (IP_PKTINFO, IPV6_PKTINFO).
// rebind4, rebind6: a UDP socket bound to IFACE first (SO_BINDTODEVICE).
// packet: an AF_PACKET socket.
package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strconv"

	"golang.org/x/sys/unix"
)

// rawProto is a protocol number for experiments (RFC 3692).
const rawProto = 253

func main() {
	var err error
	switch a := os.Args[1:]; {
	case len(a) == 5 && a[0] == "send":
		if err = send(a[1], a[2], a[3], a[4]); err == nil {
			fmt.Println("sent")
		}
	case len(a) == 1 && a[0] == "watch":
		err = watch()
	case len(a) == 3 && a[0] == "vrf":
		err = makeVRF(a[1], a[2])
	default:
		fmt.Fprintln(os.Stderr, "usage: net-iface send HOW DEST IFACE TOKEN | watch | vrf NAME TABLE")
		os.Exit(2)
	}
	var errno unix.Errno
	if errors.As(err, &errno) {
		fmt.Println(unix.ErrnoName(errno))
	} else if err != nil {
		fmt.Println(err)
	}
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }

func send(how, dest, iface, token string) error {
	payload := []byte("t591:" + token + ";")
	index := 0
	if iface != "-" {
		i, err := net.InterfaceByName(iface)
		if err != nil {
			return err
		}
		index = i.Index
	}
	to, err := netip.ParseAddr(dest)
	if err != nil {
		return err
	}

	if how == "packet" {
		fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_DGRAM, 0)
		if err != nil {
			return err
		}
		ip := make([]byte, 20, 20+len(payload))
		ip[0], ip[8], ip[9] = 0x45, 64, rawProto
		binary.BigEndian.PutUint16(ip[2:], uint16(20+len(payload)))
		copy(ip[16:], to.AsSlice())
		return unix.Sendto(fd, append(ip, payload...), 0,
			&unix.SockaddrLinklayer{Protocol: htons(unix.ETH_P_IP), Ifindex: index, Halen: 6})
	}

	family, typ, proto := unix.AF_INET, unix.SOCK_DGRAM, 0
	var sa unix.Sockaddr
	if how == "raw4" || how == "raw6" {
		typ, proto = unix.SOCK_RAW, rawProto
	}
	port := 5910
	if typ == unix.SOCK_RAW {
		port = 0
	}
	if to.Is6() {
		family = unix.AF_INET6
		sa = &unix.SockaddrInet6{Port: port, Addr: to.As16()}
	} else {
		sa = &unix.SockaddrInet4{Port: port, Addr: to.As4()}
	}
	fd, err := unix.Socket(family, typ, proto)
	if err != nil {
		return err
	}
	var control []byte
	switch {
	case how == "rebind4" || how == "rebind6":
		if err := unix.BindToDevice(fd, iface); err != nil {
			return err
		}
	case index != 0 && to.Is6():
		control = unix.PktInfo6(&unix.Inet6Pktinfo{Ifindex: uint32(index)})
	case index != 0:
		control = unix.PktInfo4(&unix.Inet4Pktinfo{Ifindex: int32(index)})
	}
	return unix.Sendmsg(fd, payload, control, sa, 0)
}

func watch() error {
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_DGRAM, int(htons(unix.ETH_P_ALL)))
	if err != nil {
		return err
	}
	fmt.Println("watching")
	token := regexp.MustCompile(`t591:([^;]*);`)
	buf := make([]byte, 65536)
	for {
		n, from, err := unix.Recvfrom(fd, buf, 0)
		if err == unix.EINTR {
			continue
		} else if err != nil {
			return err
		}
		ll, ok := from.(*unix.SockaddrLinklayer)
		m := token.FindSubmatch(buf[:n])
		if !ok || ll.Pkttype != unix.PACKET_OUTGOING || m == nil {
			continue
		}
		name := "?"
		if i, err := net.InterfaceByIndex(ll.Ifindex); err == nil {
			name = i.Name
		}
		fmt.Printf("%s %s\n", name, m[1])
	}
}

func makeVRF(name, table string) error {
	id, err := strconv.ParseUint(table, 10, 32)
	if err != nil {
		return err
	}
	ne := binary.NativeEndian
	attr := func(typ uint16, data []byte) []byte {
		b := ne.AppendUint16(ne.AppendUint16(nil, uint16(4+len(data))), typ)
		b = append(b, data...)
		return append(b, make([]byte, (4-len(b)%4)%4)...)
	}
	const vrfTable = 1 // IFLA_VRF_TABLE
	info := append(attr(unix.IFLA_INFO_KIND, []byte("vrf")),
		attr(unix.IFLA_INFO_DATA, attr(vrfTable, ne.AppendUint32(nil, uint32(id))))...)
	body := make([]byte, unix.SizeofIfInfomsg)
	body = append(body, attr(unix.IFLA_IFNAME, append([]byte(name), 0))...)
	body = append(body, attr(unix.IFLA_LINKINFO, info)...)
	msg := ne.AppendUint32(nil, uint32(unix.SizeofNlMsghdr+len(body)))
	msg = ne.AppendUint16(msg, unix.RTM_NEWLINK)
	msg = ne.AppendUint16(msg, unix.NLM_F_REQUEST|unix.NLM_F_ACK|unix.NLM_F_CREATE|unix.NLM_F_EXCL)
	msg = append(append(msg, make([]byte, 8)...), body...)

	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW, unix.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	if err := unix.Sendto(fd, msg, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, 4096)
	n, _, err := unix.Recvfrom(fd, buf, 0)
	if err != nil {
		return err
	}
	if n < unix.SizeofNlMsghdr+4 {
		return errors.New("short netlink answer")
	}
	if code := int32(ne.Uint32(buf[unix.SizeofNlMsghdr:])); code != 0 {
		return unix.Errno(-code)
	}
	return nil
}
