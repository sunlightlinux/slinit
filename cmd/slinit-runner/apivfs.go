package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// apiVFSMount is one of the API file systems systemd's MountAPIVFS= puts
// into a service's root directory (namespace.c's apivfs_table, and
// apivfs_run_table for a separate root).
type apiVFSMount struct {
	name   string // the directory in the jail
	source string
	fstype string
	flags  uintptr
	data   string
}

var apiVFSMounts = []apiVFSMount{
	// A procfs of its own, as MOUNT_PROCFS mounts one.
	{"proc", "proc", "proc", unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC, ""},
	// The host's /dev and /sys, bound in (MOUNT_BIND_DEV, MOUNT_BIND_SYSFS).
	{"dev", "/dev", "", unix.MS_BIND | unix.MS_REC, ""},
	{"sys", "/sys", "", unix.MS_BIND | unix.MS_REC, ""},
	// An empty /run, private to the service, with systemd's limits.
	{"run", "tmpfs", "tmpfs", unix.MS_NOSUID | unix.MS_NODEV | unix.MS_STRICTATIME, "mode=0755,size=20%,nr_inodes=800k"},
}

// mountAPIVFS puts /proc, /dev, /sys and a private /run into the jail the
// service is about to enter, in a mount namespace of its own so the host
// sees none of it: mount-api-vfs, systemd's MountAPIVFS=. Called as root,
// before the chroot and the credential drop.
//
// The jail may be writable by the service's user, who could replace a
// mount point with a symbolic link to a host directory and have the
// mount land there. So each mount point is created and opened relative
// to the jail without following links (O_NOFOLLOW, refused when it is
// one), and the mount is made on the open directory through its
// /proc/self/fd path: what is mounted on is what was checked.
func mountAPIVFS(jail string) error {
	if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
		return fmt.Errorf("mount-api-vfs: unshare mount namespace: %w", err)
	}
	// Nothing mounted here travels back to the host's namespace.
	if err := unix.Mount("", "/", "", unix.MS_SLAVE|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("mount-api-vfs: make / slave: %w", err)
	}
	root, err := unix.Open(jail, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("mount-api-vfs: open %s: %w", jail, err)
	}
	defer unix.Close(root)
	for _, m := range apiVFSMounts {
		if err := mountAt(root, jail, m); err != nil {
			return err
		}
	}
	return nil
}

func mountAt(root int, jail string, m apiVFSMount) error {
	where := jail + "/" + m.name
	if err := unix.Mkdirat(root, m.name, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("mount-api-vfs: create %s: %w", where, err)
	}
	fd, err := unix.Openat(root, m.name, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return fmt.Errorf("mount-api-vfs: %s is not a directory (a symbolic link is refused)", where)
		}
		return fmt.Errorf("mount-api-vfs: open %s: %w", where, err)
	}
	defer unix.Close(fd)
	target := fmt.Sprintf("/proc/self/fd/%d", fd)
	if err := unix.Mount(m.source, target, m.fstype, m.flags, m.data); err != nil {
		return fmt.Errorf("mount-api-vfs: mount %s on %s: %w", m.source, where, err)
	}
	return nil
}

// applyPrivateMounts is namespace-mount, systemd's PrivateMounts=: the
// runner was cloned into a mount namespace of its own (CLONE_NEWNS from
// slinit, never set without it), whose mounts kept the propagation they
// have in the host's. Where / is shared there, a mount the service made
// appeared on the host. As systemd's setup_namespace does, / is made a
// slave first, which cuts propagation towards the host for good, then
// shared again, the propagation systemd ends with when MountFlags= is
// not set: mounts still come in from the host, and the namespace's own
// reach the namespaces the service creates, never the host's.
//
// Without CAP_SYS_ADMIN over the namespace — a namespace-user whose map
// leaves out host root — the remount is refused with EPERM. The kernel
// has then already made every shared mount a slave, as it does for a
// mount namespace created with a new user namespace; that is checked in
// mountinfo rather than assumed, and the start fails if a mount is still
// shared or the table cannot be read. The namespace stays slave in that
// case: making it shared again needs the capability that is missing.
func applyPrivateMounts() error {
	if err := unix.Mount("", "/", "", unix.MS_SLAVE|unix.MS_REC, ""); err != nil {
		if err != unix.EPERM {
			return fmt.Errorf("namespace-mount: make / slave: %w", err)
		}
		f, oerr := os.Open("/proc/self/mountinfo")
		if oerr != nil {
			return fmt.Errorf("namespace-mount: make / slave: %w, and cannot check the mounts: %v", err, oerr)
		}
		defer f.Close()
		shared, rerr := stillSharedMount(f)
		if rerr != nil {
			return fmt.Errorf("namespace-mount: make / slave: %w, and cannot check the mounts: %v", err, rerr)
		}
		if shared != "" {
			return fmt.Errorf("namespace-mount: make / slave: %w, and %s is still shared with the host", err, shared)
		}
		return nil
	}
	if err := unix.Mount("", "/", "", unix.MS_SHARED|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("namespace-mount: make / shared in the namespace: %w", err)
	}
	return nil
}

// stillSharedMount reads a mountinfo table and returns the mount point
// (as mountinfo escapes it) of the first mount still in a shared peer
// group — "shared:N" among its optional fields, with or without a
// "master:M" — or "" when there is none. An empty table is an error: it
// cannot say that nothing is shared.
func stillSharedMount(r io.Reader) (string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	n := 0
	for sc.Scan() {
		// id parent major:minor root mountpoint options [optional...] - fstype ...
		// One space ends a field; other white space can be in a name.
		fields := strings.Split(sc.Text(), " ")
		if len(fields) < 7 {
			continue
		}
		n++
		for _, opt := range fields[6:] {
			if opt == "-" {
				break
			}
			if strings.HasPrefix(opt, "shared:") {
				return fields[4], nil
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if n == 0 {
		return "", fmt.Errorf("no mounts in mountinfo")
	}
	return "", nil
}

// mountPrivateProc mounts a procfs on /proc in a mount namespace of the
// runner's own: private-pids, systemd's PrivatePIDs=. The runner was
// cloned into the service's PID namespace, so the new instance shows only
// that namespace's processes. Unsharing here rather than relying on a
// CLONE_NEWNS from slinit keeps the host's /proc out of reach whatever
// the service's other namespace settings say.
func mountPrivateProc() error {
	if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
		return fmt.Errorf("private-pids: unshare mount namespace: %w", err)
	}
	if err := unix.Mount("", "/", "", unix.MS_SLAVE|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("private-pids: make / slave: %w", err)
	}
	if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("private-pids: mount /proc: %w", err)
	}
	return nil
}
