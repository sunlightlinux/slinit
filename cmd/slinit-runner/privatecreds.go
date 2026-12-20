package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// credentialsTree holds every service's $CREDENTIALS_DIRECTORY, each a
// tmpfs of its own (pkg/process, credentialsRoot).
const credentialsTree = "/run/credentials"

// applyPrivateCredentials leaves the service its own credentials
// directory, own, and covers those of the other services, as systemd does
// for every unit with a mount namespace: a service that runs as the same
// user, or as root, could read them. own is "none" for a service that has
// no credentials: then nothing is left.
//
// It runs before the sandbox, so that what the description says of these
// paths is applied on top. A credentials directory mounted later does not
// show either: it would appear below the mount made here. Nothing is
// covered when one of the sandbox's paths, named, lies in the directory
// (namesCredentials).
//
// In a jail that has the host's directory as its own, the one seen there
// is covered too.
func applyPrivateCredentials(own, chroot string, named []string) error {
	tree, ok, err := resolveExisting(credentialsTree)
	if err != nil || !ok {
		return err
	}
	rel, ownFD := "", -1
	if own != "none" {
		if rel, ok = strings.CutPrefix(filepath.Clean(own), credentialsTree+"/"); !ok {
			return fmt.Errorf("%s is not below %s", own, credentialsTree)
		}
	}
	if namesCredentials(tree, rel, named) {
		return nil
	}
	if rel != "" {
		if ownFD, err = openNoFollow(filepath.Join(tree, rel)); err != nil {
			return err
		}
		defer unix.Close(ownFD)
	}
	// Found before the first mount, which would make it another directory.
	jail := jailCredentials(chroot, tree)
	if err := coverCredentials(tree, rel, ownFD); err != nil {
		return privateCredentialsError(err)
	}
	if jail == "" {
		return nil
	}
	return privateCredentialsError(coverCredentials(jail, rel, ownFD))
}

// coverCredentials covers tree, leaving rel in it, which ownFD is.
func coverCredentials(tree, rel string, ownFD int) error {
	if rel == "" {
		return mountInaccessible(tree)
	}
	const flags = unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC
	if err := mountOn("tmpfs", tree, "tmpfs", flags, "mode=0755"); err != nil {
		return err
	}
	umask := unix.Umask(0) // a name with a "/": its user has to pass
	dir, _, err := walk(tree, rel, walkOpts{mkdir: true, dir: true})
	unix.Umask(umask)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	if err := mountFD(ownFD, "", dir, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	return mountOn("", tree, "", unix.MS_REMOUNT|unix.MS_RDONLY|flags, "mode=0755")
}

// namesCredentials reports whether one of paths lies below tree, under
// whatever name: the administrator arranges there what the service sees,
// and the path would be missing, or could not be made, once tree is
// covered. A path that does not exist yet is told by the directories
// above it. The service's own directory, rel, stays and does not count.
func namesCredentials(tree, rel string, paths []string) bool {
	for _, p := range paths {
		rest := ""
		for p = filepath.Clean(p); strings.HasPrefix(p, "/"); p = filepath.Dir(p) {
			real, ok, err := resolveExisting(p)
			if err != nil {
				break // the sandbox says why it refuses it
			}
			if ok {
				real = filepath.Join(real, rest)
				if under(real, tree) && (rel == "" || !underAny(real, []string{filepath.Join(tree, rel)})) {
					return true
				}
				break
			}
			rest = filepath.Join(filepath.Base(p), rest)
		}
	}
	return false
}

// credentialPaths lists the paths of the sandbox that have to exist, or
// are made, when it is set up; a missing inaccessible-path is skipped.
func (s sandboxSpec) credentialPaths() []string {
	var out []string
	for _, e := range append(append([]string{}, s.bindPaths...), s.bindROPaths...) {
		e, _ = optionalPath(e)
		src, dst, _ := strings.Cut(e, ":")
		out = append(out, src, dst)
	}
	for _, e := range s.temporaryFilesystem {
		p, _, _ := strings.Cut(e, ":")
		out = append(out, p)
	}
	for _, l := range [][]string{s.readOnlyPaths, s.readWritePaths, s.noExecPaths, s.execPaths} {
		for _, e := range l {
			p, _ := optionalPath(e)
			out = append(out, p)
		}
	}
	return out
}

// jailCredentials is the path of tree inside the jail, "" when the jail
// has another directory there or none. No link is followed below the
// jail's root: one there is not the host's.
func jailCredentials(chroot, tree string) string {
	if chroot == "" {
		return ""
	}
	root, ok, err := resolveExisting(chroot)
	if err != nil || !ok {
		return "" // entering it fails
	}
	in := filepath.Join(root, credentialsTree)
	var host, jail unix.Stat_t
	for _, d := range []struct {
		path string
		st   *unix.Stat_t
	}{{tree, &host}, {in, &jail}} {
		fd, err := openNoFollow(d.path)
		if err != nil {
			return ""
		}
		err = unix.Fstat(fd, d.st)
		unix.Close(fd)
		if err != nil {
			return ""
		}
	}
	if in == tree || host.Dev != jail.Dev || host.Ino != jail.Ino {
		return ""
	}
	return in
}

// privateCredentialsError lets a service start where the runner has no
// right to mount: under a namespace-user whose map has no ID 0. There the
// service is a user of its own on the host, and the modes of the others'
// directories keep it out.
func privateCredentialsError(err error) error {
	if errors.Is(err, unix.EPERM) && ownUserNS {
		fmt.Fprintf(os.Stderr, "slinit-runner: warn: the credentials of other services stay visible in %s: "+
			"no right to mount in this user namespace\n", credentialsTree)
		return nil
	}
	return err
}
