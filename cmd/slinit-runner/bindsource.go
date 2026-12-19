package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// optionalPath takes the "-" off an entry of read-only-paths,
// read-write-paths, no-exec-paths, exec-paths, bind-paths or
// bind-read-only-paths: the entry is skipped when its path (the source, of
// a bind) does not exist when the service starts, as systemd skips one.
func optionalPath(entry string) (path string, optional bool) {
	return strings.CutPrefix(entry, "-")
}

// isMissing reports whether err says that the configured path does not
// exist, and nothing else.
func isMissing(err error) bool {
	var missing *missingError
	return errors.As(err, &missing)
}

// bindSource is one entry of bind-paths or bind-read-only-paths.
type bindSource struct {
	src, dst string // as configured
	ro       bool
	optional bool // "-src": skipped when src does not exist
	// tree is the source as the host has it, a detached copy taken
	// before the sandbox mounted anything, or -1: the source is then
	// looked up when its turn comes.
	tree int
	dir  bool // tree is of a directory
}

// openBindSources reads the bind entries of s and takes, before the first
// mount, the sources that a mount of this sandbox is about to hide: what
// lies below a temporary-filesystem, below /tmp and /var/tmp with
// private-tmp, below the directories protect-home = tmpfs empties, and what
// a private /dev does not have. systemd binds all of these from the host's
// tree, which is what makes TemporaryFileSystem=/var with
// BindPaths=/var/lib/x, or ProtectHome=tmpfs with BindPaths=/home/x, show
// the service x and nothing beside it; looked up in the empty tmpfs, x did
// not exist and the start failed.
//
// Every other source is looked up when it is bound, so that an entry can
// go on from the destination of one before it. So is every source on a
// kernel without open_tree(2) (before 5.2).
func (s sandboxSpec) openBindSources() (binds []*bindSource, closeAll func(), err error) {
	closeAll = func() {
		for _, b := range binds {
			b.close()
		}
	}
	var covers []string
	cover := func(p string) error {
		real, ok, err := resolveExisting(p)
		if err == nil && ok {
			covers = append(covers, real)
		}
		return err
	}
	for _, e := range s.temporaryFilesystem {
		p, _, _ := strings.Cut(e, ":")
		if err := cover(p); err != nil {
			return nil, closeAll, fmt.Errorf("temporary-filesystem %s: %w", p, err)
		}
	}
	var replaced []string
	if s.privateTmp {
		replaced = append(replaced, "/tmp", "/var/tmp")
	}
	if s.protectHome == "tmpfs" {
		replaced = append(replaced, "/home", "/root", "/run/user")
	}
	for _, p := range replaced {
		if err := cover(p); err != nil {
			return nil, closeAll, fmt.Errorf("%s: %w", p, err)
		}
	}

	add := func(entry string, ro bool) error {
		entry, optional := optionalPath(entry)
		src, dst, ok := strings.Cut(entry, ":")
		if !ok {
			return fmt.Errorf("bind entry missing ':' delimiter: %q", entry)
		}
		b := &bindSource{src: src, dst: dst, ro: ro, optional: optional, tree: -1}
		binds = append(binds, b)
		real, ok, err := resolveExisting(src)
		if err != nil {
			return fmt.Errorf("bind source %s: %w", src, err)
		}
		if !ok {
			return nil // perhaps made by an entry before it
		}
		hidden := s.privateDevices && under(real, "/dev") && !privateDevHas(real)
		for _, c := range covers {
			hidden = hidden || under(real, c)
		}
		if !hidden {
			return nil
		}
		if err := b.take(real); err != nil {
			return fmt.Errorf("bind source %s: %w", src, err)
		}
		return nil
	}
	for _, e := range s.bindPaths {
		if err := add(e, false); err != nil {
			return binds, closeAll, err
		}
	}
	for _, e := range s.bindROPaths {
		if err := add(e, true); err != nil {
			return binds, closeAll, err
		}
	}
	return binds, closeAll, nil
}

// openTree is open_tree(2); a test makes it fail as a kernel before 5.2
// does.
var openTree = unix.OpenTree

// take copies the mounts at the link-free path real into b.tree.
func (b *bindSource) take(real string) error {
	dir, err := isDirAt(real)
	if err != nil {
		return err
	}
	fd, err := openNoFollow(real)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	tree, err := openTree(fd, "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_EMPTY_PATH|unix.AT_RECURSIVE)
	if err == unix.ENOSYS {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open_tree: %w", err)
	}
	b.tree, b.dir = tree, dir
	return nil
}

func (b *bindSource) close() {
	if b.tree >= 0 {
		unix.Close(b.tree)
		b.tree = -1
	}
}

// mount binds b and returns its destination, free of links, or "" when the
// entry is skipped. Both sides go through the rule of mounttarget.go: a
// link the service's user planted in the source would bind a tree of the
// user's choosing into the sandbox, past what inaccessible-paths and
// protect-home hide. own are the service's own directories, which a
// read-only bind above them leaves writable.
func (b *bindSource) mount(own []string) (string, error) {
	src, dir := b.src, b.dir
	if b.tree < 0 {
		var err error
		src, err = resolvePath(b.src, false)
		if b.optional && isMissing(err) {
			return "", nil
		}
		if err == nil {
			dir, err = isDirAt(src)
		}
		if err != nil {
			return "", fmt.Errorf("bind source %s: %w", b.src, err)
		}
	}
	dst, err := bindTarget(b.dst, dir)
	if err != nil {
		return "", fmt.Errorf("bind destination %s: %w", b.dst, err)
	}
	if dst == "/" {
		return "", fmt.Errorf("bind destination %s: %w", b.dst, errRootTarget)
	}
	if b.tree < 0 {
		return dst, bindMount(src, dst, b.ro, ownBelow(dst, own)...)
	}
	fd, err := openNoFollow(dst)
	if err != nil {
		return "", fmt.Errorf("bind destination %s: %w", b.dst, err)
	}
	defer unix.Close(fd)
	if err := unix.MoveMount(b.tree, "", fd, "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH); err != nil {
		return "", fmt.Errorf("bind %s -> %s: %w", b.src, dst, err)
	}
	if b.ro {
		return dst, remountTreeRO(dst, ownBelow(dst, own))
	}
	return dst, nil // with the flags the host's mounts have
}

// bindTarget resolves the destination of a bind, making it when it is
// missing, as systemd does: a directory, or for a source that is none an
// empty file. The directories above it are made too.
func bindTarget(path string, dir bool) (string, error) {
	if dir {
		return resolvePath(path, true)
	}
	real, err := resolvePath(path, false)
	if !isMissing(err) {
		return real, err
	}
	parent, err := resolvePath(filepath.Dir(path), true)
	if err != nil {
		return "", err
	}
	pfd, err := openNoFollow(parent)
	if err != nil {
		return "", err
	}
	defer unix.Close(pfd)
	name := filepath.Base(path)
	fd, err := unix.Openat(pfd, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return "", &walkError{name, err}
	}
	unix.Close(fd)
	real = filepath.Join(parent, name)
	trackCreatedFile(pfd, name, real)
	return real, nil
}

// privateDevHas reports whether the private /dev built for the service has
// something at path, which is then what is bound.
func privateDevHas(path string) bool {
	name, _, _ := strings.Cut(strings.TrimPrefix(path, "/dev/"), "/")
	return slices.Contains(privateDevNodes, name) || slices.Contains(privateDevDirs, name) ||
		slices.Contains([]string{"ptmx", "log", "fd", "stdin", "stdout", "stderr"}, name)
}
