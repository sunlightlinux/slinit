package dbusservice

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

const introspectIface = "org.freedesktop.DBus.Introspectable"

// introspectPath is where Introspect calls are sent (route). It answers
// nothing to a peer that names it, and no introspection lists it.
const introspectPath = dbus.ObjectPath("/org/slinit/introspect")

// noObject is the member at introspectPath that a call to a path without an
// object is sent to. godbus itself answers UnknownInterface, or
// NoSuchObject, which nobody else does.
const noObject = "NoObject"

// objects is what a connection has exported, kept beside godbus's own
// table for the sake of its lock.
//
// godbus (5.2.4) guards its table of objects in some places only. Export
// looks a path up in it without the lock, so two of them must not run at
// once. Introspect on a path with no object of its own walks the whole
// table without it, and a call to such a path walks the interfaces of the
// nearest object above it, so neither may run beside an Export at all.
// The Go runtime ends a process it catches at that ("concurrent map
// iteration and map write"), which nothing can recover from.
//
// So Export and ExportProps, here, take turns, and an incoming call
// never reaches those two walks: route has every Introspect answered from
// this table, and a call to a path that is not in it refused by it, with
// org.freedesktop.DBus.Error.UnknownObject as from sd-bus and GDBus. For
// that to hold
//
//   - every export of a connection goes through this package
//     (TestExportsAreLocked), and none is on "/" or for a subtree;
//   - an object is exported before those below it and stays as it is
//     while they exist, since a call routed to an object may find it gone
//     and look above. An export that breaks this is refused.
//
// A connection made without CloseReceivedFDs's options has the turns but
// not the routing; that is for tests.
type objects struct {
	conn *dbus.Conn
	fds  *fdCloser // nil without CloseReceivedFDs's options

	mu     sync.Mutex
	ready  bool // introspectPath is exported
	byPath map[dbus.ObjectPath]map[string]any
}

// tables has the objects of each connection. A daemon has one connection
// for its life, so none is taken out again.
var tables = struct {
	mu sync.Mutex
	m  map[*dbus.Conn]*objects
}{m: map[*dbus.Conn]*objects{}}

func objectsOf(conn *dbus.Conn) *objects {
	tables.mu.Lock()
	defer tables.mu.Unlock()
	o := tables.m[conn]
	if o == nil {
		o = &objects{conn: conn, byPath: map[dbus.ObjectPath]map[string]any{}}
		tables.m[conn] = o
	}
	return o
}

// Export is conn.Export for a connection that may be answering calls, or
// exporting something else, at the same time: see objects.
func Export(conn *dbus.Conn, v any, path dbus.ObjectPath, iface string) error {
	o := objectsOf(conn)
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.export(v, path, iface)
}

// export is Export with o.mu held.
func (o *objects) export(v any, path dbus.ObjectPath, iface string) error {
	if err := o.mayChange(path); err != nil {
		return err
	}
	if err := o.conn.Export(v, path, iface); err != nil {
		return err
	}
	o.note(v, path, iface)
	return nil
}

// mayChange refuses a change of the object at path once there are others
// below it: see objects.
func (o *objects) mayChange(path dbus.ObjectPath) error {
	if path == "/" {
		return errors.New("dbusservice: an object at / is not supported")
	}
	for p := range o.byPath {
		if strings.HasPrefix(string(p), string(path)+"/") {
			return fmt.Errorf("dbusservice: the object at %s cannot change while there is one at %s", path, p)
		}
	}
	return nil
}

// ExportProps is prop.Export, as Export is conn.Export. With a wrap that is
// not nil it is what wrap returns that answers the calls, from the first one
// on; wrap must not export anything.
func ExportProps(conn *dbus.Conn, path dbus.ObjectPath, props prop.Map, wrap func(*prop.Properties) any) (*prop.Properties, error) {
	o := objectsOf(conn)
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.mayChange(path); err != nil {
		return nil, err
	}
	// No call gets through to p before this returns: route sends those to
	// a path not noted yet elsewhere.
	p, err := prop.Export(conn, path, props)
	if err != nil {
		return nil, err
	}
	o.note(p, path, PropIface)
	if wrap != nil {
		if err := o.export(wrap(p), path, PropIface); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// note records an export, or the end of one when v is nil; o.mu is held.
func (o *objects) note(v any, path dbus.ObjectPath, iface string) {
	if v == nil {
		delete(o.byPath[path], iface)
		if len(o.byPath[path]) == 0 {
			delete(o.byPath, path)
		}
		return
	}
	if o.byPath[path] == nil {
		o.byPath[path] = map[string]any{}
	}
	o.byPath[path][iface] = v
}

// route changes where a method call goes, before godbus looks it up. It
// runs on the reader goroutine.
func (o *objects) route(msg *dbus.Message) {
	path, ok := msg.Headers[dbus.FieldPath].Value().(dbus.ObjectPath)
	if !ok {
		return
	}
	member, _ := msg.Headers[dbus.FieldMember].Value().(string)
	iface, _ := msg.Headers[dbus.FieldInterface].Value().(string)

	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.ready {
		o.ready = o.conn.ExportMethodTable(map[string]any{"Introspect": o.introspect, noObject: unknownObject},
			introspectPath, introspectIface) == nil
	}
	if member == "Introspect" && (iface == "" || iface == introspectIface) {
		// The path goes along as an argument. A call that has arguments
		// already is refused for them, there as anywhere.
		msg.Headers[dbus.FieldPath] = dbus.MakeVariant(introspectPath)
		msg.Body = append(msg.Body[:len(msg.Body):len(msg.Body)], path)
		return
	}
	if iface == "org.freedesktop.DBus.Peer" {
		return // godbus answers for every path, before it looks for an object
	}
	if _, ok := o.byPath[path]; !ok {
		msg.Headers[dbus.FieldPath] = dbus.MakeVariant(introspectPath)
		msg.Headers[dbus.FieldInterface] = dbus.MakeVariant(introspectIface)
		msg.Headers[dbus.FieldMember] = dbus.MakeVariant(noObject)
		msg.Body = []any{path}
	}
}

func unknownObject(path dbus.ObjectPath) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.UnknownObject", []any{fmt.Sprintf("Unknown object '%s'.", path)})
}

// PropError gives an error of godbus's prop package the name the D-Bus
// specification has for it. godbus makes up its own, which clients that
// look for UnknownProperty, and GDBus's error domain, do not know.
func PropError(err *dbus.Error, iface, name string) *dbus.Error {
	switch err {
	case prop.ErrIfaceNotFound:
		return dbus.NewError("org.freedesktop.DBus.Error.UnknownInterface", []any{fmt.Sprintf("Unknown interface '%s'.", iface)})
	case prop.ErrPropNotFound:
		return dbus.NewError("org.freedesktop.DBus.Error.UnknownProperty", []any{fmt.Sprintf("Unknown interface %s or property %s.", iface, name)})
	case prop.ErrReadOnly:
		return dbus.NewError("org.freedesktop.DBus.Error.PropertyReadOnly", []any{fmt.Sprintf("Property '%s' is not writable.", name)})
	case prop.ErrInvalidArg:
		return InvalidArgs("Invalid value for property '%s'.", name)
	}
	return err
}

// introspect answers for path: with the object's own description, or,
// where there is no object, with the nodes below, as godbus does.
func (o *objects) introspect(path dbus.ObjectPath) (string, *dbus.Error) {
	o.mu.Lock()
	obj, exported := o.byPath[path]
	own, _ := obj[introspectIface].(interface {
		Introspect() (string, *dbus.Error)
	})
	var below map[string]bool
	if !exported {
		below = map[string]bool{}
		prefix := strings.TrimSuffix(string(path), "/") + "/"
		for p := range o.byPath {
			if rest, ok := strings.CutPrefix(string(p), prefix); ok {
				name, _, _ := strings.Cut(rest, "/")
				below[name] = true
			}
		}
	}
	o.mu.Unlock()

	if own != nil {
		return own.Introspect()
	}
	if exported {
		err := dbus.MakeUnknownInterfaceError(introspectIface)
		return "", &err
	}
	names := make([]string, 0, len(below))
	for name := range below {
		names = append(names, name)
	}
	sort.Strings(names)
	var xml strings.Builder
	xml.WriteString("<node>")
	for _, name := range names {
		xml.WriteString("\n\t<node name=\"" + name + "\"/>")
	}
	xml.WriteString("\n</node>")
	return xml.String(), nil
}
