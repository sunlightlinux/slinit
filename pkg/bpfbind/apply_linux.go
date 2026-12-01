package bpfbind

import (
	"github.com/sunlightlinux/slinit/pkg/ebpf"
	"golang.org/x/sys/unix"
)

// Program names, to replace slinit's own on a restart.
const (
	name4 = "slinit_bind4"
	name6 = "slinit_bind6"
)

// Apply attaches the bind programs for the allow and deny rules to the
// cgroup open at cgroupFD, replacing the ones a previous start attached.
// Both lists empty: the previous programs, if any, are taken away.
func Apply(cgroupFD int, allow, deny []Rule) error {
	if len(allow) == 0 && len(deny) == 0 {
		err := ebpf.Detach(cgroupFD, unix.BPF_CGROUP_INET4_BIND, name4)
		if err2 := ebpf.Detach(cgroupFD, unix.BPF_CGROUP_INET6_BIND, name6); err == nil {
			err = err2
		}
		return err
	}
	for _, h := range []struct {
		family int
		at     uint32
		name   string
	}{{unix.AF_INET, unix.BPF_CGROUP_INET4_BIND, name4}, {unix.AF_INET6, unix.BPF_CGROUP_INET6_BIND, name6}} {
		fd, err := ebpf.Load(unix.BPF_PROG_TYPE_CGROUP_SOCK_ADDR, h.at, h.name, program(h.family, allow, deny))
		if err != nil {
			return err
		}
		err = ebpf.Replace(cgroupFD, h.at, h.name, fd)
		unix.Close(fd)
		if err != nil {
			return err
		}
	}
	return nil
}
