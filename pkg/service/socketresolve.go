package service

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// Host names in socket-listen and socket-multicast-group.
//
// systemd's ListenStream= takes addresses alone. slinit's tcp: and udp:
// take what Go's net.Listen takes, a host name and a service name for the
// port included, and a multicast group may be a name too. The sockets are
// opened with queueMu held: looked up there, a name whose DNS server does
// not answer kept PID 1 from everything else, every start, stop and control
// request, for as long as the resolver tried. So the names of a start are
// looked up before it opens its sockets, off the lock (hookResolve), and the
// sockets are opened at the addresses found. One opened again later
// (reopenDeadSockets) gets the address it had.

// listenResolveTimeout bounds the look-up of a start's names.
const listenResolveTimeout = 30 * time.Second

// splitInetListen splits a tcp: or udp: socket-listen value. ok is false for
// any other, and for one net.Listen will refuse without a look-up.
func splitInetListen(v string) (network, host, port string, ok bool) {
	network, addr, _ := strings.Cut(v, ":")
	switch network {
	case "tcp", "tcp4", "tcp6", "udp", "udp4", "udp6":
	default:
		return "", "", "", false
	}
	host, port, err := net.SplitHostPort(addr)
	return network, host, port, err == nil
}

func isAddrLiteral(host string) bool {
	_, err := netip.ParseAddr(host)
	return host == "" || err == nil
}

func isPortNumber(port string) bool {
	_, err := strconv.Atoi(port)
	return port == "" || err == nil
}

// listenHasNames reports whether opening v takes a look-up.
func listenHasNames(v string) bool {
	_, host, port, ok := splitInetListen(v)
	return ok && (!isAddrLiteral(host) || !isPortNumber(port))
}

// socketsHaveNames reports whether opening the sockets at paths, joined to
// the multicast group, takes a look-up.
func socketsHaveNames(paths []string, group string) bool {
	if group != "" && net.ParseIP(group) == nil {
		return true
	}
	for _, p := range paths {
		if listenHasNames(p) {
			return true
		}
	}
	return false
}

// resolveListen is v with its names looked up: the address net.Listen would
// take, the first IPv4 one when there is one.
func resolveListen(ctx context.Context, v string) (string, error) {
	network, host, port, _ := splitInetListen(v)
	proto, family := network[:3], network[3:]
	if !isAddrLiteral(host) {
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip"+family, host)
		if err != nil {
			return "", fmt.Errorf("%s listen: %w", proto, err)
		}
		if len(ips) == 0 {
			return "", fmt.Errorf("%s listen: %s has no address", proto, host)
		}
		ip := ips[0].Unmap()
		for _, a := range ips {
			if a.Unmap().Is4() {
				ip = a.Unmap()
				break
			}
		}
		host = ip.String()
	}
	if !isPortNumber(port) {
		n, err := net.DefaultResolver.LookupPort(ctx, proto, port)
		if err != nil {
			return "", fmt.Errorf("%s listen: %w", proto, err)
		}
		port = strconv.Itoa(n)
	}
	return network + ":" + net.JoinHostPort(host, port), nil
}

// resolveSockets looks up the names in paths and group, within
// listenResolveTimeout.
func resolveSockets(ctx context.Context, paths []string, group string) ([]string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, listenResolveTimeout)
	defer cancel()
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = p
		if listenHasNames(p) {
			var err error
			if out[i], err = resolveListen(ctx, p); err != nil {
				return nil, "", fmt.Errorf("socket-listen[%d] %q: %w", i, p, err)
			}
		}
	}
	if group != "" {
		ip, err := resolveMulticastGroup(ctx, group)
		if err != nil {
			return nil, "", err
		}
		group = ip.String()
	}
	return out, group, nil
}

// listenPaths is the socket-listen of the service.
func (s *ProcessService) listenPaths() []string {
	if len(s.socketPaths) == 0 && s.socketPath != "" {
		return []string{s.socketPath}
	}
	return s.socketPaths
}

// resolveSocketsLocked looks the names of the sockets up off the lock, the
// service STARTING meanwhile; a stop ends it. The start goes on from there.
// Caller holds queueMu.
func (s *ProcessService) resolveSocketsLocked(paths []string, group string) {
	var addrs []string
	var ip string
	s.startStateHookLocked(hookResolve,
		func(ctx context.Context) func() error {
			return func() (err error) {
				addrs, ip, err = resolveSockets(ctx, paths, group)
				return err
			}
		},
		func(err error, cancelled bool) {
			switch s.state.Load() {
			case StateStarting:
				if err == nil && !cancelled && s.bringUpSocketsLocked(addrs, ip) {
					return
				}
				if err != nil {
					s.services.logger.Error("Service '%s': %v", s.serviceName, err)
				}
				s.discardStartEnv()
				s.state.Store(StateStopping)
				s.failedToStart(false, true)
			case StateStopping:
				// A stop came meanwhile, and waited for this.
				s.discardStartEnv()
				s.services.AddTransitionQueue(s)
			default:
				s.discardStartEnv()
			}
		})
}
