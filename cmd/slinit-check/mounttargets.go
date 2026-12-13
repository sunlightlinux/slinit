package main

import (
	"fmt"
	"path/filepath"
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
// the mount, but can still make the start fail, and a directory root
// creates there for a missing target stays behind in the user's
// directory. The check is static: it reads the configuration and the
// owners of the directories that exist now.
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
			targets = append(targets, target{setting, filepath.Clean(p)})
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
			src, dst, _ := strings.Cut(e, ":")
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
