package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// io.systemd.Shutdown and io.systemd.service, the other two interfaces
// systemd-logind serves on its Varlink socket (logind-varlink.c).
//
// The shutdown methods decide with what PowerOffWithFlags and the rest
// decide with (shutdownFlags: the same inhibitor checks, the same polkit
// actions, the same refusal when polkitd fails), for a caller named by a
// pseudo sender that carries the peer's SO_PEERCRED uid and pid. One
// thing differs: systemd asks polkitd about a Varlink peer as a
// unix-process subject, and pkg/polkit asks about bus names only. A
// pseudo sender is no bus name, and polkitd answering that nobody owns it
// would read as polkitd being absent and hand the decision to the
// built-in rule. So only root may call them for now
// (varlinkPeerPrivileged); everyone else is refused, which is narrower
// than systemd and never wider than D-Bus.

// varlinkSenderPrefix starts a Varlink peer's pseudo sender. A bus name
// cannot contain '/', so none is mistaken for one.
const varlinkSenderPrefix = "varlink/"

// varlinkSender names a Varlink peer for the D-Bus decision functions.
func varlinkSender(p *varlinkPeer) dbus.Sender {
	return dbus.Sender(fmt.Sprintf("%s%d/%d", varlinkSenderPrefix, p.uid, p.pid))
}

func isVarlinkSender(s dbus.Sender) bool {
	return strings.HasPrefix(string(s), varlinkSenderPrefix)
}

// parseVarlinkSender reads the uid and pid back.
func parseVarlinkSender(s dbus.Sender) (uid, pid uint32, ok bool) {
	if !isVarlinkSender(s) {
		return 0, 0, false
	}
	u, p, found := strings.Cut(string(s[len(varlinkSenderPrefix):]), "/")
	if !found {
		return 0, 0, false
	}
	uv, err1 := strconv.ParseUint(u, 10, 32)
	pv, err2 := strconv.ParseUint(p, 10, 32)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	uid, pid = uint32(uv), uint32(pv)
	return uid, pid, true
}

// callerUIDOf is the caller's uid: a Varlink peer's from its pseudo
// sender, a bus name's from the bus.
func (m *manager) callerUIDOf(s dbus.Sender) (uint32, error) {
	if isVarlinkSender(s) {
		uid, _, ok := parseVarlinkSender(s)
		if !ok {
			return 0, fmt.Errorf("bad Varlink sender %q", s)
		}
		return uid, nil
	}
	return m.callerUID(string(s))
}

// callerProcOf is callerUIDOf for the process, which the caller closes.
func (m *manager) callerProcOf(s dbus.Sender) (callerProc, error) {
	if isVarlinkSender(s) {
		_, pid, ok := parseVarlinkSender(s)
		if !ok {
			return callerProc{}, fmt.Errorf("bad Varlink sender %q", s)
		}
		return callerProc{pid: pid}, nil
	}
	return m.callerProc(string(s))
}

// shutdownParams reads the shutdown methods' parameters: skipInhibitors
// and allowInteractiveAuthentication, both ?bool.
func shutdownParams(params map[string]json.RawMessage) (skip, interactive bool, verr *varlinkError) {
	for k, v := range params {
		var dst *bool
		switch k {
		case "skipInhibitors":
			dst = &skip
		case "allowInteractiveAuthentication":
			dst = &interactive
		default:
			return false, false, vlInvalidParameter(k)
		}
		if isJSONNull(v) {
			continue
		}
		if err := json.Unmarshal(v, dst); err != nil {
			return false, false, vlInvalidParameter(k)
		}
	}
	return skip, interactive, nil
}

// shutdownMethod is io.systemd.Shutdown.<verb>.
func (s *varlinkServer) shutdownMethod(verb string) varlinkMethod {
	return func(c *varlinkCall) (map[string]any, *varlinkError) {
		skip, interactive, verr := shutdownParams(c.Params)
		if verr != nil {
			return nil, verr
		}
		if !varlinkPeerPrivileged(c.peer) {
			return nil, vlError(vlErrPermissionDenied)
		}
		var flags uint64
		if skip {
			flags |= sdLogindSkipInhibitors
		}
		if interactive {
			flags |= sdLogindInteractive
		}
		sender := varlinkSender(c.peer)
		derr := s.m.shutdownFlags(sender, verb, flags)
		if derr == nil {
			fmt.Fprintf(os.Stderr, "slinit-logind: %s requested over Varlink by uid %d pid %d\n", verb, c.peer.uid, c.peer.pid)
			return nil, nil
		}
		switch {
		case derr.Name == "org.freedesktop.login1.BlockedByInhibitorLock":
			who, why := "", ""
			if in := s.m.blockingLock(sender, verb, skip, false); in != nil {
				who, why = in.Who, in.Why
			}
			return nil, &varlinkError{Name: "io.systemd.Shutdown.BlockedByInhibitor",
				Params: map[string]any{"who": who, "why": why}}
		case isShutdownBusy(derr):
			return nil, vlError("io.systemd.Shutdown.AlreadyInProgress")
		case derr.Name == "org.freedesktop.DBus.Error.AccessDenied",
			derr.Name == "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired":
			return nil, vlError(vlErrPermissionDenied)
		case derr.Name == "org.freedesktop.login1.OperationInProgress":
			// The other OperationInProgress: no slinit-shutdown.
			return nil, vlSystemError(unix.ENOENT)
		}
		return nil, vlSystemError(unix.EIO)
	}
}

// ping is io.systemd.service.Ping.
func (s *varlinkServer) ping(c *varlinkCall) (map[string]any, *varlinkError) {
	return nil, noParams(c)
}

// getEnvironment is io.systemd.service.GetEnvironment: the daemon's
// environment, for root alone, as systemd hands it to root and its own
// uid (which is root's here).
func (s *varlinkServer) getEnvironment(c *varlinkCall) (map[string]any, *varlinkError) {
	if verr := noParams(c); verr != nil {
		return nil, verr
	}
	if !varlinkPeerPrivileged(c.peer) {
		return nil, vlError(vlErrPermissionDenied)
	}
	return map[string]any{"environment": os.Environ()}, nil
}

// notImplemented answers for a method of an interface this server has
// that it does not implement: Reload, which systemd-logind does not bind
// either.
func notImplemented(method string) varlinkMethod {
	return func(*varlinkCall) (map[string]any, *varlinkError) {
		return nil, &varlinkError{Name: vlErrMethodNotImplemented, Params: map[string]any{"method": method}}
	}
}
