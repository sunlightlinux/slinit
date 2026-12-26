package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sunlightlinux/slinit/pkg/autofs"
	"golang.org/x/sys/unix"
)

// slinit-mount automount [options] WHAT WHERE: the daemon for one direct
// mount point given on the command line, which is what a service read from
// a systemd .automount unit runs (pkg/config/systemd_mount.go). The mount
// itself is slinit-mount mount's, as the .mount unit's own start would do
// it, run in this process group so that the kernel lets it through.

type automountOptions struct {
	unit    *autofs.MountUnit
	expire  int // seconds between expiry sweeps
	readyFD int // the descriptor --ready-fd names, -1 for none
}

func parseAutomount(args []string) (*automountOptions, error) {
	flags, rest, err := oneshotFlags(args, "-t -o -m --mount-mode --idle --mount-timeout --device-timeout --ready-fd", "-s -w")
	if err != nil {
		return nil, err
	}
	if len(rest) != 2 {
		return nil, errors.New("usage: slinit-mount automount [-t TYPE] [-o OPTIONS] [-s] [-w] [-m MODE] [--mount-mode MODE] " +
			"[--idle SEC] [--mount-timeout SEC] [--device-timeout SEC] [--ready-fd N] WHAT WHERE")
	}
	what, where := rest[0], filepath.Clean(rest[1])
	if !filepath.IsAbs(where) || where == "/" {
		return nil, fmt.Errorf("%s: not a path an automount can be on", where)
	}
	number := func(name string, def int) int {
		v, ok := flags[name]
		if !ok {
			return def
		}
		n, e := strconv.ParseUint(v, 10, 31)
		if e != nil && err == nil {
			err = fmt.Errorf("%s %q: not a number", name, v)
		}
		return int(n)
	}
	idle, limit := number("--idle", 0), number("--mount-timeout", 0)
	o := &automountOptions{expire: max(idle/3, 1), readyFD: number("--ready-fd", -1)}
	mode, e := strconv.ParseUint(cmp.Or(flags["-m"], "0755"), 8, 12)
	if err == nil && e != nil {
		err = fmt.Errorf("-m %q: not an octal mode", flags["-m"])
	}
	if err != nil {
		return nil, err
	}

	mount := []string{"/proc/self/exe", "mount"}
	for _, f := range []string{"-s", "-w"} {
		if flags[f] != "" {
			mount = append(mount, f)
		}
	}
	for _, f := range [][2]string{{"-t", "-t"}, {"-o", "-o"}, {"--mount-mode", "-m"}, {"--device-timeout", "--device-timeout"}} {
		if v := flags[f[0]]; v != "" {
			mount = append(mount, f[1], v)
		}
	}
	o.unit = &autofs.MountUnit{
		Name: where, What: what, Where: where, Type: cmp.Or(flags["-t"], "auto"), Options: flags["-o"],
		Timeout: time.Duration(idle) * time.Second, AutofsType: autofs.TypeDirect, DirMode: os.FileMode(mode),
		Command: append(mount, "--", what, where), CommandTimeout: time.Duration(limit) * time.Second,
	}
	return o, nil
}

// claimMountPoint makes sure the mount point is free: it is not when a
// filesystem is mounted there, which systemd refuses too. An autofs of an
// slinit-mount that died, which nobody answers any more, is taken off.
func (o *automountOptions) claimMountPoint() error {
	on, err := mountedOn(o.unit.Where)
	if err != nil {
		return err
	}
	if on != nil {
		return fmt.Errorf("%s is a mount point already (%s, %s)", o.unit.Where, on.Spec, on.VFSType)
	}
	for range maxUmount {
		if stale, err := staleAutofs(o.unit.Where); err != nil || !stale {
			return err
		}
		if err := unix.Unmount(o.unit.Where, unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW); err != nil {
			return fmt.Errorf("unmount the autofs left on %s: %w", o.unit.Where, err)
		}
	}
	return nil
}

// ready tells slinit that the mount point is set up.
func (o *automountOptions) ready() error {
	if o.readyFD < 0 {
		return nil
	}
	f := os.NewFile(uintptr(o.readyFD), "ready-fd")
	if f == nil {
		return fmt.Errorf("--ready-fd %d: not a descriptor", o.readyFD)
	}
	defer f.Close()
	_, err := f.WriteString("\n")
	return err
}
