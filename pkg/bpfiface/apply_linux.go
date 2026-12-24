package bpfiface

import (
	"errors"
	"fmt"
	"slices"

	"github.com/sunlightlinux/slinit/pkg/ebpf"
	"golang.org/x/sys/unix"
)

// Program names, to replace slinit's own on a restart.
const (
	nameIn   = "slinit_if_in"
	nameOut  = "slinit_if_out"
	nameBind = "slinit_if_bind"
)

// Filter is what the two settings come to for one activation of a
// service: the interfaces they name, by index. A name says something else
// once an interface is renamed or removed, so the names are looked up once,
// at the start; a command run beside the service gets the same Filter.
type Filter struct {
	restrict, deny bool
	indexes        []int
	bindTo         int // 0: no binding
}

// On reports whether there is anything to attach.
func (f *Filter) On() bool { return f.restrict || f.bindTo != 0 }

// Resolve looks up the interfaces of l and the one called bind ("" for
// none). missing are those of the list that do not exist, which the filter
// does not know: systemd goes on without them, with a warning. One to bind
// to that does not exist is an error: the service would talk on every
// interface.
func Resolve(l List, bind string) (f Filter, missing []string, err error) {
	names := l.Names
	if !l.On {
		names = nil
	}
	if bind != "" {
		names = append(slices.Clone(names), bind)
	}
	found, err := lookUp(names)
	if err != nil {
		return Filter{}, nil, err
	}
	f = Filter{restrict: l.On, deny: l.Deny}
	if bind != "" {
		if f.bindTo = found[len(found)-1]; f.bindTo == 0 {
			return Filter{}, nil, fmt.Errorf("bind-network-interface: network interface %s: %w", bind, unix.ENODEV)
		}
		names, found = names[:len(names)-1], found[:len(found)-1]
	}
	for i, n := range names {
		if found[i] == 0 {
			missing = append(missing, n)
		} else {
			f.indexes = append(f.indexes, found[i])
		}
	}
	return f, missing, nil
}

// Attach puts the filter on the cgroup open at cgroupFD, in place of the
// one an earlier start attached.
func (f *Filter) Attach(cgroupFD int) error {
	if f.restrict {
		p := restrictProgram(f.deny, f.indexes)
		for _, d := range skbHooks {
			if err := attach(cgroupFD, unix.BPF_PROG_TYPE_CGROUP_SKB, d.at, d.name, p); err != nil {
				return fmt.Errorf("restrict-network-interfaces: %w", err)
			}
		}
	}
	if f.bindTo != 0 {
		if err := attach(cgroupFD, unix.BPF_PROG_TYPE_CGROUP_SOCK, unix.BPF_CGROUP_INET_SOCK_CREATE, nameBind, bindProgram(f.bindTo)); err != nil {
			return fmt.Errorf("bind-network-interface: %w", err)
		}
	}
	return nil
}

// Attached reports whether every program of the filter, of whatever
// interfaces, is on the cgroup.
func (f *Filter) Attached(cgroupFD int) bool {
	has := func(at uint32, name string) bool {
		ok, err := ebpf.Attached(cgroupFD, at, name)
		return ok && err == nil
	}
	if f.restrict {
		for _, d := range skbHooks {
			if !has(d.at, d.name) {
				return false
			}
		}
	}
	return f.bindTo == 0 || has(unix.BPF_CGROUP_INET_SOCK_CREATE, nameBind)
}

// DetachOthers takes away the programs of an earlier start that the
// filter has none of its own for.
func (f *Filter) DetachOthers(cgroupFD int) error {
	var errs []error
	if !f.restrict {
		for _, d := range skbHooks {
			errs = append(errs, ebpf.Detach(cgroupFD, d.at, d.name))
		}
	}
	if f.bindTo == 0 {
		errs = append(errs, ebpf.Detach(cgroupFD, unix.BPF_CGROUP_INET_SOCK_CREATE, nameBind))
	}
	return errors.Join(errs...)
}

var skbHooks = []struct {
	at   uint32
	name string
}{{unix.BPF_CGROUP_INET_INGRESS, nameIn}, {unix.BPF_CGROUP_INET_EGRESS, nameOut}}

func attach(cgroupFD int, progType, at uint32, name string, p []ebpf.Insn) error {
	fd, err := ebpf.Load(progType, at, name, p)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return ebpf.Replace(cgroupFD, at, name, fd)
}
