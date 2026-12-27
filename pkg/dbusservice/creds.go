package dbusservice

import (
	"context"
	"errors"
	"reflect"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// Credentials is what the bus daemon says of the process behind a bus
// name: GetConnectionCredentials.
type Credentials struct {
	UID, PID       uint32
	HasUID, HasPID bool
	// ProcessFD is a pidfd of the process that connected, which the caller
	// closes; -1 where the bus daemon gives none. dbus-broker and
	// dbus-daemon since 1.15.8 do, on a kernel with SO_PEERPIDFD (6.5).
	// It names that process for good, where PID may be another's by the
	// time it is read.
	ProcessFD int
}

// Close closes the pidfd, if there is one.
func (c *Credentials) Close() {
	if c.ProcessFD >= 0 {
		_ = unix.Close(c.ProcessFD)
		c.ProcessFD = -1
	}
}

// ConnectionCredentials asks the bus daemon who has name, until ctx is
// done. An error of the bus daemon's is returned as it came (dbus.Error).
//
// The descriptors in a reply are closed on arrival on a connection made
// with CloseReceivedFDs, and the reply's body dropped. This is the one call
// whose reply is let through.
func ConnectionCredentials(ctx context.Context, conn *dbus.Conn, name string) (Credentials, error) {
	none := Credentials{ProcessFD: -1}
	msg := &dbus.Message{
		Type: dbus.TypeMethodCall,
		Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldDestination: dbus.MakeVariant("org.freedesktop.DBus"),
			dbus.FieldPath:        dbus.MakeVariant(dbus.ObjectPath("/org/freedesktop/DBus")),
			dbus.FieldInterface:   dbus.MakeVariant("org.freedesktop.DBus"),
			dbus.FieldMember:      dbus.MakeVariant("GetConnectionCredentials"),
			dbus.FieldSignature:   dbus.MakeVariant(dbus.SignatureOf(name)),
		},
		Body: []any{name},
	}
	c := objectsOf(conn).fds
	var want *wantedReply
	if c != nil {
		want = c.want(msg)
	}
	call := <-conn.SendWithContext(ctx, msg, make(chan *dbus.Call, 1)).Done
	var fds []int
	if want != nil {
		fds = c.take(want)
	} else if call.Err == nil {
		fds = collectFDs(reflect.ValueOf(call.Body), nil)
	}
	var said map[string]dbus.Variant
	if err := call.Store(&said); err != nil {
		closeFDs(fds)
		return none, err
	}
	creds := none
	creds.UID, creds.HasUID = said["UnixUserID"].Value().(uint32)
	creds.PID, creds.HasPID = said["ProcessID"].Value().(uint32)
	if fd, ok := said["ProcessFD"].Value().(dbus.UnixFD); ok {
		creds.ProcessFD = int(fd)
	}
	for _, fd := range fds {
		if fd != creds.ProcessFD {
			_ = unix.Close(fd)
		}
	}
	if !creds.HasUID && !creds.HasPID && creds.ProcessFD < 0 {
		return none, errors.New("the bus daemon does not say whose the name is")
	}
	return creds, nil
}

// wantedReply is a call whose reply's descriptors its caller takes.
type wantedReply struct {
	msg    *dbus.Message
	serial uint32 // 0 until the call is sent
	fds    []int  // the reply's, once it is here
}

// want has the descriptors in the reply to msg, a call about to be sent,
// kept for take, which must follow whatever becomes of the call.
func (c *fdCloser) want(msg *dbus.Message) *wantedReply {
	w := &wantedReply{msg: msg}
	c.mu.Lock()
	c.wanted = append(c.wanted, w)
	c.mu.Unlock()
	return w
}

// take ends want and returns the descriptors that came. A reply that comes
// later, the caller having given up, has its descriptors closed on arrival
// as any other.
func (c *fdCloser) take(w *wantedReply) []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, have := range c.wanted {
		if have == w {
			c.wanted = append(c.wanted[:i], c.wanted[i+1:]...)
			break
		}
	}
	return w.fds
}
