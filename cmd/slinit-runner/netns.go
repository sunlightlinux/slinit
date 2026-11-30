package main

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// joinNetworkNamespace is systemd's NetworkNamespacePath=: the service
// joins the network namespace the path names (/proc/PID/ns/net, or a
// bind mount of one such as `ip netns add` makes under /run/netns), and
// gets a /sys of its own that shows that namespace's interfaces, as
// systemd remounts /sys for it.
//
// setns(2) refuses a descriptor that is not a network namespace, so a
// path to anything else fails the start rather than leaving the service
// in the host's namespace. The runner's thread is locked (init), so the
// namespace is the one the service's exec runs in.
func joinNetworkNamespace(path string) error {
	if err := setnsNet(path); err != nil {
		return err
	}
	if err := remountSysForNetns(); err != nil {
		return fmt.Errorf("network-namespace-path %q: %w", path, err)
	}
	return nil
}

// setnsNet joins the network namespace path names, and nothing else.
func setnsNet(path string) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOCTTY, 0)
	if err != nil {
		return fmt.Errorf("network-namespace-path %q: %w", path, err)
	}
	defer unix.Close(fd)
	if err := unix.Setns(fd, unix.CLONE_NEWNET); err != nil {
		return fmt.Errorf("network-namespace-path %q: setns: %w (not a network namespace?)", path, err)
	}
	return nil
}

// remountSysForNetns replaces /sys with a sysfs mounted from inside the
// joined namespace (sysfs shows the network devices of the namespace
// that mounts it), keeping what was mounted below the old /sys —
// cgroup2, securityfs, bpf, debugfs — bound into the new one, as
// systemd's mount_private_apivfs does. It runs in the service's private
// mount namespace, after / was made private.
func remountSysForNetns() error {
	old, err := mountTree("/sys")
	if err != nil {
		return fmt.Errorf("/sys: %w", err)
	}
	tmp, err := os.MkdirTemp("/run", "slinit-runner-sys.")
	if err != nil {
		// /run not writable (a user namespace): the temporary directory
		// can be anywhere, as mountPrivateDev's falls back.
		if tmp, err = os.MkdirTemp("", "slinit-runner-sys."); err != nil {
			return err
		}
	}
	defer os.Remove(tmp)
	if err := unix.Mount("sysfs", tmp, "sysfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		if err == unix.EPERM || err == unix.EACCES {
			// Not allowed a sysfs of our own (a namespace another user
			// namespace owns): the host's /sys stays, as systemd falls
			// back to it. The service is in the namespace all the same.
			fmt.Fprintf(os.Stderr, "slinit-runner: network-namespace-path: no sysfs of the namespace's own (%v); /sys is the host's\n", err)
			return nil
		}
		return fmt.Errorf("mount a sysfs for the namespace: %w", err)
	}
	moved := false
	defer func() {
		if !moved {
			_ = unix.Unmount(tmp, unix.MNT_DETACH)
		}
	}()
	// The old submounts, outermost first (mountTree's order), each onto
	// the same place in the new sysfs. One whose directory the new sysfs
	// lacks is left out: nothing in the namespace could reach it there.
	var bound []string
	for _, m := range old[1:] {
		if underAny(m.point, bound) {
			continue // came along with a recursive bind above it
		}
		rel := strings.TrimPrefix(m.point, "/sys")
		if err := unix.Mount(m.point, tmp+rel, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
			// systemd ignores these too (bind_mount_submounts): one the
			// runner cannot reach (debugfs in a user namespace) or whose
			// directory the new sysfs lacks is left out.
			continue
		}
		bound = append(bound, m.point)
	}
	// A /sys locked by a parent user namespace cannot be detached
	// (EINVAL); the new one goes on top of it then, as systemd ignores
	// the unmount failing.
	_ = unix.Unmount("/sys", unix.MNT_DETACH)
	if err := unix.Mount(tmp, "/sys", "", unix.MS_MOVE, ""); err != nil {
		return fmt.Errorf("move the new sysfs to /sys: %w", err)
	}
	moved = true
	return nil
}

// joinIPCNamespace is systemd's IPCNamespacePath=: the service joins the
// IPC namespace path names and, as systemd mounts it, gets the POSIX
// message queues of that namespace at /dev/mqueue (an mqueue instance
// belongs to the namespace that mounts it). Without a /dev/mqueue, or
// without the right to mount one, the join alone stands.
func joinIPCNamespace(path string) error {
	if err := setnsIPC(path); err != nil {
		return err
	}
	if fi, err := os.Stat("/dev/mqueue"); err != nil || !fi.IsDir() {
		return nil
	}
	if err := unix.Mount("mqueue", "/dev/mqueue", "mqueue", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		if err == unix.EPERM || err == unix.EACCES {
			fmt.Fprintf(os.Stderr, "slinit-runner: ipc-namespace-path: no mqueue of the namespace's own (%v)\n", err)
			return nil
		}
		return fmt.Errorf("ipc-namespace-path %q: mount /dev/mqueue: %w", path, err)
	}
	return nil
}

// setnsIPC joins the IPC namespace path names, and nothing else.
func setnsIPC(path string) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOCTTY, 0)
	if err != nil {
		return fmt.Errorf("ipc-namespace-path %q: %w", path, err)
	}
	defer unix.Close(fd)
	if err := unix.Setns(fd, unix.CLONE_NEWIPC); err != nil {
		return fmt.Errorf("ipc-namespace-path %q: setns: %w (not an IPC namespace?)", path, err)
	}
	return nil
}
