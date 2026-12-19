package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/internal/safepath"
	"golang.org/x/sys/unix"
)

// POSIX ACLs for a/a+ and A/A+, written as the kernel's xattrs
// (system.posix_acl_access, system.posix_acl_default) without libacl.

const (
	aclVersion  = 2
	aclUserObj  = 0x01
	aclUser     = 0x02
	aclGroupObj = 0x04
	aclGroup    = 0x08
	aclMask     = 0x10
	aclOther    = 0x20
	aclNoID     = 0xFFFFFFFF

	xattrACLAccess  = "system.posix_acl_access"
	xattrACLDefault = "system.posix_acl_default"
)

type aclEntry struct {
	tag  uint16
	perm uint16
	id   uint32
	// execIfDir is a perm written with X: execute only on a directory or
	// a file some class may already execute, decided per file.
	execIfDir bool
}

// aclSpec is a/A's argument, split into the access and the default ACL.
type aclSpec struct {
	access, def []aclEntry
}

// parseACL reads tmpfiles.d(5)'s ACL text: comma-separated entries
// [d[efault]:]TAG:QUALIFIER:PERMS, TAG u[ser], g[roup], m[ask] or
// o[ther], QUALIFIER a name or number for u and g (empty for the owner's
// and the group's own entry), PERMS of r, w, x, X and -.
func parseACL(text string) (aclSpec, error) {
	var spec aclSpec
	for _, raw := range strings.Split(text, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		f := strings.Split(raw, ":")
		def := false
		if len(f) == 4 && (f[0] == "d" || f[0] == "default") {
			def, f = true, f[1:]
		}
		if len(f) == 2 && (f[0] == "m" || f[0] == "mask" || f[0] == "o" || f[0] == "other") {
			f = []string{f[0], "", f[1]} // m::rwx may be written m:rwx
		}
		if len(f) != 3 {
			return spec, fmt.Errorf("ACL entry %q is not TAG:QUALIFIER:PERMS", raw)
		}
		var e aclEntry
		e.id = aclNoID
		switch f[0] {
		case "u", "user":
			e.tag = aclUserObj
			if f[1] != "" {
				uid, err := lookupUID(f[1])
				if err != nil {
					return spec, err
				}
				e.tag, e.id = aclUser, uint32(uid)
			}
		case "g", "group":
			e.tag = aclGroupObj
			if f[1] != "" {
				gid, err := lookupGID(f[1])
				if err != nil {
					return spec, err
				}
				e.tag, e.id = aclGroup, uint32(gid)
			}
		case "m", "mask":
			e.tag = aclMask
		case "o", "other":
			e.tag = aclOther
		default:
			return spec, fmt.Errorf("ACL entry %q: unknown tag %q", raw, f[0])
		}
		if (e.tag == aclMask || e.tag == aclOther) && f[1] != "" {
			return spec, fmt.Errorf("ACL entry %q: %s takes no qualifier", raw, f[0])
		}
		for _, c := range f[2] {
			switch c {
			case 'r':
				e.perm |= 4
			case 'w':
				e.perm |= 2
			case 'x':
				e.perm |= 1
			case 'X':
				e.execIfDir = true
			case '-':
			default:
				return spec, fmt.Errorf("ACL entry %q: bad permission %q", raw, c)
			}
		}
		if def {
			spec.def = append(spec.def, e)
		} else {
			spec.access = append(spec.access, e)
		}
	}
	if len(spec.access) == 0 && len(spec.def) == 0 {
		return spec, errors.New("empty ACL")
	}
	return spec, nil
}

// aclFromMode is the minimal ACL a mode stands for.
func aclFromMode(mode uint32) []aclEntry {
	return []aclEntry{
		{tag: aclUserObj, perm: uint16(mode>>6) & 7, id: aclNoID},
		{tag: aclGroupObj, perm: uint16(mode>>3) & 7, id: aclNoID},
		{tag: aclOther, perm: uint16(mode) & 7, id: aclNoID},
	}
}

func decodeACL(b []byte) ([]aclEntry, error) {
	if len(b) < 4 || binary.LittleEndian.Uint32(b) != aclVersion || (len(b)-4)%8 != 0 {
		return nil, errors.New("not a POSIX ACL")
	}
	var out []aclEntry
	for off := 4; off < len(b); off += 8 {
		out = append(out, aclEntry{
			tag:  binary.LittleEndian.Uint16(b[off:]),
			perm: binary.LittleEndian.Uint16(b[off+2:]),
			id:   binary.LittleEndian.Uint32(b[off+4:]),
		})
	}
	return out, nil
}

func encodeACL(es []aclEntry) []byte {
	sort.SliceStable(es, func(i, j int) bool {
		if es[i].tag != es[j].tag {
			return es[i].tag < es[j].tag
		}
		return es[i].id < es[j].id
	})
	b := make([]byte, 4+8*len(es))
	binary.LittleEndian.PutUint32(b, aclVersion)
	for i, e := range es {
		off := 4 + 8*i
		binary.LittleEndian.PutUint16(b[off:], e.tag)
		binary.LittleEndian.PutUint16(b[off+2:], e.perm)
		binary.LittleEndian.PutUint32(b[off+4:], e.id)
	}
	return b
}

// getxattrAll reads an xattr of any size.
func getxattrAll(path, attr string) ([]byte, error) {
	for {
		n, err := unix.Getxattr(path, attr, nil)
		if err != nil {
			return nil, err
		}
		buf := make([]byte, n)
		m, err := unix.Getxattr(path, attr, buf)
		if err == unix.ERANGE {
			continue // it grew in between
		}
		if err != nil {
			return nil, err
		}
		return buf[:m], nil
	}
}

// mergeACL puts each entry of add into acl, replacing one with the same
// tag and qualifier (a+'s modify).
func mergeACL(acl, add []aclEntry) []aclEntry {
	out := append([]aclEntry{}, acl...)
next:
	for _, a := range add {
		for i := range out {
			if out[i].tag == a.tag && out[i].id == a.id {
				out[i] = a
				continue next
			}
		}
		out = append(out, a)
	}
	return out
}

// baseACL is what the entries the text left out come from: the ACL the
// file has, with the owning group cut by the mask (the mask is dropped
// when the new ACL is stored, so the group keeps only what it effectively
// had), or the file's mode when it has no ACL (systemd's
// add_base_acls_if_needed).
func baseACL(mode uint32, old []aclEntry) []aclEntry {
	if old == nil {
		return aclFromMode(mode)
	}
	mask := uint16(7)
	for _, e := range old {
		if e.tag == aclMask {
			mask = e.perm
		}
	}
	var out []aclEntry
	for _, e := range old {
		switch e.tag {
		case aclUserObj, aclOther:
			out = append(out, e)
		case aclGroupObj:
			e.perm &= mask
			out = append(out, e)
		}
	}
	return out
}

// effectiveExec reports whether anything can execute under the ACL: the
// owner or others have x, or an entry the mask applies to has x and the
// mask has it too (systemd's acl_has_effective_execute).
func effectiveExec(es []aclEntry) bool {
	mask := uint16(1)
	for _, e := range es {
		if e.tag == aclMask {
			mask = e.perm & 1
		}
	}
	for _, e := range es {
		if e.perm&1 == 0 {
			continue
		}
		switch e.tag {
		case aclUserObj, aclOther:
			return true
		case aclUser, aclGroupObj, aclGroup:
			if mask != 0 {
				return true
			}
		}
	}
	return false
}

// completeACL resolves X, adds the owner, group and other entries the
// text left out (baseACL), and computes the mask an ACL with named
// entries needs (acl_calc_mask: the union of the named entries and the
// group's), unless one was given and recompute is false. base is the
// ACL a+ adds to (nil for a replace), add the entries of the line, and
// old the access ACL the file has, nil when it has none.
func completeACL(base, add []aclEntry, mode uint32, recompute bool, old []aclEntry) []aclEntry {
	// X executes on a directory, or when something may execute the file
	// already or will by this ACL. As systemd's parse_acl_cond_exec, the
	// check looks at the ACL the file has, or gets, from the entries
	// that are not conditional: the X entries are left out of it, or an
	// entry could grant itself the x that decides on it.
	isDir := mode&unix.S_IFMT == unix.S_IFDIR
	fill := baseACL(mode, old)
	var check []aclEntry
	for _, e := range add {
		if !e.execIfDir {
			check = append(check, e)
		}
	}
	if base != nil {
		check = mergeACL(base, check)
	} else {
		have := map[uint16]bool{}
		for _, e := range check {
			have[e.tag] = true
		}
		for _, f := range fill {
			if !have[f.tag] {
				check = append(check, f)
			}
		}
	}
	anyExec := effectiveExec(check)
	resolved := make([]aclEntry, 0, len(add))
	for _, e := range add {
		if e.execIfDir && (isDir || anyExec) {
			e.perm |= 1
		}
		e.execIfDir = false
		resolved = append(resolved, e)
	}
	out := mergeACL(base, resolved)
	have := map[uint16]bool{}
	for _, e := range out {
		have[e.tag] = true
	}
	for _, b := range fill {
		if !have[b.tag] {
			out = append(out, b)
			have[b.tag] = true
		}
	}
	if !have[aclUser] && !have[aclGroup] && !have[aclMask] {
		return out
	}
	if have[aclMask] && !recompute {
		return out
	}
	var mask uint16
	kept := out[:0]
	for _, e := range out {
		switch e.tag {
		case aclUser, aclGroup, aclGroupObj:
			mask |= e.perm
		}
		if e.tag != aclMask {
			kept = append(kept, e)
		}
	}
	return append(kept, aclEntry{tag: aclMask, perm: mask, id: aclNoID})
}

// negativeACL reports an ACL in which a named user, the owning group or a
// named group gets less, after the mask, than everyone else (systemd's
// acl_has_negative_permissions).
func negativeACL(es []aclEntry) bool {
	mask, other := uint16(7), uint16(0)
	for _, e := range es {
		switch e.tag {
		case aclMask:
			mask = e.perm
		case aclOther:
			other = e.perm
		}
	}
	for _, e := range es {
		switch e.tag {
		case aclUser, aclGroupObj, aclGroup:
			if other&^(e.perm&mask) != 0 {
				return true
			}
		}
	}
	return false
}

// applyACL is a (set the ACL) and A (and below a directory), with + to
// modify the ACL there instead of replacing it. The file is opened
// without following a symlink and the xattr written through
// /proc/self/fd, so the inode checked is the one changed. A file system
// without ACLs skips the line, as systemd treats it.
func applyACL(e entry, recursive bool) error {
	spec, err := parseACL(e.arg)
	if graceful && errors.As(err, new(errUnknownName)) {
		return errSkipped{err.Error()}
	}
	if err != nil {
		return err
	}
	pfd, name, err := safepath.OpenParent(e.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	return aclAt(pfd, name, e.path, spec, e.plus, recursive)
}

func aclAt(dirfd int, name, path string, spec aclSpec, modify, recursive bool) error {
	fd, err := unix.Openat(dirfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT {
		return nil
	}
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return nil // a symlink has no ACL of its own
	}
	// A hard link to /etc/shadow planted where a line grants a user
	// access must not get the grant (systemd's hardlink_vulnerable).
	if err := checkHardlink(&st, path); err != nil {
		return err
	}
	isDir := st.Mode&unix.S_IFMT == unix.S_IFDIR
	inode := "/proc/self/fd/" + strconv.Itoa(fd)
	set := func(attr string, add []aclEntry) error {
		if len(add) == 0 {
			return nil
		}
		base := []aclEntry(nil)
		if modify {
			// The ACL there, whatever its size: a read that fails
			// must fail the line, not leave a+ to write the ACL over
			// with the new entries alone.
			old, err := getxattrAll(inode, attr)
			switch {
			case err == unix.ENODATA:
			case err != nil:
				return &os.PathError{Op: "getxattr " + attr, Path: path, Err: err}
			default:
				if base, err = decodeACL(old); err != nil {
					return fmt.Errorf("%s: %s: %w", path, attr, err)
				}
			}
			if base == nil && attr == xattrACLAccess {
				base = aclFromMode(st.Mode)
			}
		}
		// The ACL there matters to a replace too: the owning group
		// keeps what the old mask let it have.
		var oldACL []aclEntry
		if attr == xattrACLAccess {
			if modify {
				oldACL = base
			} else if old, err := getxattrAll(inode, attr); err == nil {
				if oldACL, err = decodeACL(old); err != nil {
					return fmt.Errorf("%s: %s: %w", path, attr, err)
				}
			} else if err != unix.ENODATA && err != unix.EOPNOTSUPP && err != unix.ENOTSUP {
				return &os.PathError{Op: "getxattr " + attr, Path: path, Err: err}
			}
		}
		// A mask there or on the line is kept, as systemd's
		// calc_acl_mask_if_needed keeps one; it is computed only when
		// named entries need one and there is none.
		acl := completeACL(base, add, st.Mode, false, oldACL)
		if negativeACL(acl) {
			kind := "access"
			if attr == xattrACLDefault {
				kind = "default"
			}
			warnf("%q: the %s ACL gives a user or group it names less than others (negative permissions)", path, kind)
		}
		if err := unix.Setxattr(inode, attr, encodeACL(acl), 0); err != nil {
			if err == unix.EOPNOTSUPP || err == unix.ENOTSUP {
				return errSkipped{fmt.Sprintf("%s: the file system has no ACLs", path)}
			}
			return &os.PathError{Op: "setxattr " + attr, Path: path, Err: err}
		}
		return nil
	}
	first := set(xattrACLAccess, spec.access)
	if isDir {
		if err := set(xattrACLDefault, spec.def); err != nil && first == nil {
			first = err
		}
	}
	if !recursive || !isDir {
		return first
	}
	dfd, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	d := os.NewFile(uintptr(dfd), path)
	names, rerr := d.Readdirnames(-1)
	d.Close()
	if rerr != nil {
		return rerr
	}
	for _, n := range names {
		if err := aclAt(fd, n, filepath.Join(path, n), spec, modify, true); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// applyXattrs is t (this path) and T (and below a directory): set
// extended attributes, each NAME=VALUE of the argument, through a
// descriptor that never follows a symlink. A file system that refuses
// the namespace skips the line.
func applyXattrs(e entry, recursive bool) error {
	type kv struct{ name, value string }
	var attrs []kv
	for _, f := range e.xargs {
		n, v, ok := strings.Cut(f, "=")
		if !ok || n == "" {
			return fmt.Errorf("%q is not namespace.attribute=value", f)
		}
		if !strings.Contains(n, ".") {
			// systemd warns and ignores this one attribute.
			fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %s: %s has no namespace, skipping it\n", e.path, n)
			continue
		}
		if v == "" {
			fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %s: %s has no value, skipping it\n", e.path, n)
			continue
		}
		attrs = append(attrs, kv{n, v})
	}
	if len(attrs) == 0 {
		return errors.New("t needs namespace.attribute=value")
	}
	pfd, name, err := safepath.OpenParent(e.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	var walk func(dirfd int, name, path string) error
	walk = func(dirfd int, name, path string) error {
		fd, err := unix.Openat(dirfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.ENOENT {
			return nil
		}
		if err != nil {
			return &os.PathError{Op: "open", Path: path, Err: err}
		}
		defer unix.Close(fd)
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT == unix.S_IFLNK {
			return err
		}
		// A hard link to /etc/shadow planted under a T line's tree must
		// not get root's xattrs.
		if err := checkHardlink(&st, path); err != nil {
			return err
		}
		inode := "/proc/self/fd/" + strconv.Itoa(fd)
		var first error
		for _, a := range attrs {
			if err := unix.Setxattr(inode, a.name, []byte(a.value), 0); err != nil && first == nil {
				if err == unix.EOPNOTSUPP || err == unix.ENOTSUP {
					first = errSkipped{fmt.Sprintf("%s: the file system takes no %s", path, a.name)}
				} else {
					first = &os.PathError{Op: "setxattr " + a.name, Path: path, Err: err}
				}
			}
		}
		if !recursive || st.Mode&unix.S_IFMT != unix.S_IFDIR {
			return first
		}
		dfd, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return &os.PathError{Op: "open", Path: path, Err: err}
		}
		d := os.NewFile(uintptr(dfd), path)
		names, rerr := d.Readdirnames(-1)
		d.Close()
		if rerr != nil {
			return rerr
		}
		for _, n := range names {
			if err := walk(fd, n, filepath.Join(path, n)); err != nil && first == nil {
				first = err
			}
		}
		return first
	}
	return walk(pfd, name, e.path)
}
