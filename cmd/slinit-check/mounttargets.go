package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// checkMountTargets warns about a sandbox path of a service with a
// run-as user that lies below a directory that user can write: one of
// the service's own state-, cache-, logs- or runtime-directories, or a
// directory on this machine the user owns. slinit-runner resolves such
// a path as root and refuses a link the user put in it (slinit-service
// (5), "Where the paths may lie"), so the user can no longer redirect
// the mount, but can still make the start fail. The check is static:
// it reads the configuration and the owners of the directories that
// exist now.
func checkMountTargets(desc *config.ServiceDescription, name string) int {
	user, _, _ := strings.Cut(desc.RunAs, ":")
	user = strings.TrimSpace(user)
	if !desc.DynamicUser && (user == "" || user == "root" || user == "0") {
		return 0
	}
	uid, haveUID := uint32(0), false
	if user != "" {
		if u, _, err := process.ResolveRunAs(desc.RunAs); err == nil && u != 0 {
			uid, haveUID = u, true
		}
	}
	var own []string
	for root, names := range map[string][]string{
		"/var/lib": desc.StateDirs, "/var/cache": desc.CacheDirs,
		"/var/log": desc.LogsDirs, "/run": desc.RuntimeDirs,
	} {
		for _, n := range names {
			own = append(own, filepath.Join(root, n))
		}
	}

	type target struct{ setting, path string }
	var targets []target
	add := func(setting string, paths ...string) {
		for _, p := range paths {
			targets = append(targets, target{setting, filepath.Clean(strings.TrimPrefix(p, "-"))})
		}
	}
	for _, e := range desc.TemporaryFileSystem {
		p, _, _ := strings.Cut(e, ":")
		add("temporary-filesystem", p)
	}
	for setting, entries := range map[string][]string{
		"bind-paths": desc.BindPaths, "bind-read-only-paths": desc.BindReadOnlyPaths,
	} {
		for _, e := range entries {
			src, dst, _ := strings.Cut(strings.TrimPrefix(e, "-"), ":")
			add(setting, dst)
			if src != dst {
				add(setting+" source", src)
			}
		}
	}
	add("read-write-paths", desc.ReadWritePaths...)
	add("read-only-paths", desc.ReadOnlyPaths...)
	add("inaccessible-paths", desc.InaccessiblePaths...)
	add("no-exec-paths", desc.NoExecPaths...)
	add("exec-paths", desc.ExecPaths...)

	warnings := 0
	for _, t := range targets {
		above, why := "", ""
		for _, o := range own {
			if strings.HasPrefix(t.path, o+"/") {
				above, why = o, "one of the service's own directories"
				break
			}
		}
		if above == "" && haveUID {
			if dir := userOwnedAncestor(t.path, uid); dir != "" {
				above, why = dir, fmt.Sprintf("which the service's user (uid %d) owns", uid)
			}
		}
		if above == "" {
			continue
		}
		fmt.Fprintf(stderr, "  WARNING [%s]: %s %s lies below %s, %s: the service's user can put a symbolic link "+
			"in that path, and slinit-runner then refuses the start (before 4.18.0 it mounted where the link led); "+
			"keep mount targets out of directories the service's user can write\n",
			name, t.setting, t.path, above, why)
		warnings++
	}
	return warnings
}

// userOwnedAncestor is the first directory strictly above path that uid
// owns, "" when there is none among those that exist.
func userOwnedAncestor(path string, uid uint32) string {
	comps := strings.Split(strings.Trim(path, "/"), "/")
	dir := "/"
	for _, c := range comps[:len(comps)-1] {
		dir = filepath.Join(dir, c)
		var st unix.Stat_t
		if err := unix.Lstat(dir, &st); err != nil {
			return ""
		}
		if st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Uid == uid {
			return dir
		}
	}
	return ""
}

// checkHiddenPathParents warns about an inaccessible-paths or
// read-only-paths entry whose parent directory someone other than root
// can write. Both settings act on what is at the path when the service
// starts, and inaccessible-paths skips a path that is not there: a
// user who can rename the entry away, or put another in its place,
// decides what is hidden or read-only, whatever user the service runs
// as. The check reads the owner and mode of the directory as it is on
// the machine checked.
func checkHiddenPathParents(desc *config.ServiceDescription, name string) int {
	warnings := 0
	for _, set := range []struct {
		setting string
		paths   []string
	}{
		{"inaccessible-paths", desc.InaccessiblePaths},
		{"read-only-paths", desc.ReadOnlyPaths},
	} {
		for _, p := range set.paths {
			p = filepath.Clean(strings.TrimPrefix(p, "-"))
			why := writableParent(p)
			if why == "" {
				continue
			}
			fmt.Fprintf(stderr, "  WARNING [%s]: %s %s: the directory holding it, %s, is %s: who can write that "+
				"directory can rename the entry away or put another in its place, and the setting then applies to "+
				"what is there (inaccessible-paths skips a path that does not exist)\n",
				name, set.setting, p, filepath.Dir(p), why)
			warnings++
		}
	}
	return warnings
}

// writableParent says why someone other than root can replace the entry
// at path in its directory, "" when nobody can or the directory is not
// there to look at: the directory is not root's, or group or others
// can write it and it is not a sticky directory of root's holding an
// entry of root's.
func writableParent(path string) string {
	if path == "/" {
		return ""
	}
	var dir, st unix.Stat_t
	if err := unix.Stat(filepath.Dir(path), &dir); err != nil {
		return ""
	}
	if !rootsOwn(dir.Uid) {
		return fmt.Sprintf("owned by uid %d", dir.Uid)
	}
	if dir.Mode&0o022 == 0 {
		return ""
	}
	if dir.Mode&unix.S_ISVTX != 0 && unix.Lstat(path, &st) == nil && rootsOwn(st.Uid) {
		return ""
	}
	return fmt.Sprintf("writable by group or others (mode %04o)", dir.Mode&0o7777)
}

// rootsOwn reports whether uid is root, or, when the check runs in a
// user namespace, the overflow uid the host's root is shown as there
// (a container's /etc is not a directory "of a user's"). A user nobody
// that the namespace maps is taken for the host's root too: this is a
// lint, and the runner decides for itself.
func rootsOwn(uid uint32) bool {
	if uid == 0 {
		return true
	}
	m, err := os.ReadFile("/proc/self/uid_map")
	if err != nil || strings.Join(strings.Fields(string(m)), " ") == "0 0 4294967295" {
		return false
	}
	overflow := uint64(65534)
	if b, err := os.ReadFile("/proc/sys/kernel/overflowuid"); err == nil {
		if n, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 32); err == nil {
			overflow = n
		}
	}
	return uint64(uid) == overflow
}
