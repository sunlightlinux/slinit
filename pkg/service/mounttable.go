package service

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/fstab"
	"github.com/sunlightlinux/slinit/pkg/mounts"
)

// mountTablePath is the mount table readMountTable reads; tests replace it.
var mountTablePath = "/proc/self/mountinfo"

// mountTable is the mount table as a tree.
type mountTable struct {
	root     tableMount              // without an id when the table lists none
	children map[string][]tableMount // by the id of the parent mount
	n        int
	// mayNotAnswer: one of the mounts is of a type that may not.
	mayNotAnswer bool
}

type tableMount struct{ id, at, fstype string }

// readMountTable reads the table, or returns nil.
func readMountTable() *mountTable {
	f, err := os.Open(mountTablePath)
	if err != nil {
		return nil
	}
	defer f.Close()

	t := &mountTable{children: make(map[string][]tableMount)}
	ids := make(map[string]bool)
	// One space ends a field. Other white space the kernel leaves as it is,
	// in a name too, and an overlay's line may be of any length.
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadString('\n')
		if fields := strings.Split(line, " "); len(fields) >= 5 {
			m := tableMount{id: fields[0], at: fstab.Unescape(fields[4])}
			if _, rest, ok := strings.Cut(line, " - "); ok {
				m.fstype, _, _ = strings.Cut(rest, " ")
			}
			t.children[fields[1]] = append(t.children[fields[1]], m)
			t.mayNotAnswer = t.mayNotAnswer || mounts.MayNotAnswer(m.fstype)
			ids[m.id] = true
			t.n++
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil
		}
	}
	// The root mount is the one whose parent is not listed.
	for parent, ms := range t.children {
		for _, m := range ms {
			if m.at == "/" && (!ids[parent] || parent == m.id) {
				t.root = m
			}
		}
	}
	return t
}

// readSlowMountTable is readMountTable, or nil when no mount is of a type
// that may not answer: most often, and told without building the tree.
func readSlowMountTable() *mountTable {
	b, err := os.ReadFile(mountTablePath)
	if err != nil {
		return nil
	}
	for len(b) > 0 {
		var line []byte
		line, b, _ = bytes.Cut(b, []byte("\n"))
		_, rest, _ := bytes.Cut(line, []byte(" - "))
		fstype, _, _ := bytes.Cut(rest, []byte(" "))
		if mounts.MayNotAnswer(string(fstype)) {
			return readMountTable()
		}
	}
	return nil
}

// on returns the mount path, absolute, clean and without symbolic links,
// is on. It walks from the root as the kernel walks the path: a mount
// listed at path is not at path any more once another one covers a
// directory above it.
func (t *mountTable) on(path string) tableMount {
	cur := t.root
	for range t.n { // a torn read cannot make it go round for ever
		// Of the mounts on cur that lead to path, the walk meets the one
		// nearest to the root first.
		var next tableMount
		for _, m := range t.children[cur.id] {
			if m.id != cur.id && len(m.at) >= len(cur.at) &&
				(m.at == path || m.at == "/" || strings.HasPrefix(path, m.at+"/")) &&
				(next.id == "" || len(m.at) < len(next.at)) {
				next = m
			}
		}
		if next.id == "" {
			break
		}
		cur = next
	}
	return cur
}

// inMountTable reports whether the mount table says that path, absolute
// and clean, is a mount point. False also stands for "cannot tell from the
// table": a symbolic link on the way, a table that cannot be read, a root
// directory that is not a mount.
func inMountTable(path string) bool {
	t := readMountTable()
	return t != nil && t.root.id != "" && t.on(path).at == path
}

// mayNotAnswerAt reports whether looking at path may wait for a server or a
// daemon that does not answer: whether a file system of such a type
// (mounts.MayNotAnswer) is on the way, behind symbolic links too. It looks
// at no such file system itself: it stops at the first.
func (t *mountTable) mayNotAnswerAt(path string) bool {
	id, _ := t.slowMountAt(path)
	return id != ""
}

// slowMountAt names the mount mayNotAnswerAt is about, or returns "": by its
// id, and that of the mount path itself is on, which may be another one
// mounted below. A mount that takes the place of one of them has an id of its
// own, as long as something waits on the old one. resolved is path without
// the symbolic links, up to such a mount.
func (t *mountTable) slowMountAt(path string) (id, resolved string) {
	if !t.mayNotAnswer || !filepath.IsAbs(path) {
		return "", path
	}
	if t.root.id == "" {
		return "?", path // a chroot without a mount at its root: no telling
	}
	at := "/" // resolved so far
	slow := func(p string, rest []string) bool {
		m := t.on(p)
		if !mounts.MayNotAnswer(m.fstype) {
			return false
		}
		resolved = filepath.Join(p, filepath.Join(rest...))
		id = m.id + ">" + t.on(resolved).id
		return true
	}
	if slow(at, strings.Split(path, "/")) {
		return id, resolved
	}
	todo := strings.Split(path, "/")
	for links := 0; len(todo) > 0; {
		c := todo[0]
		todo = todo[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, c)
		if slow(next, todo) {
			return id, resolved
		}
		target, err := os.Readlink(next)
		if err != nil {
			at = next // no link; or nothing there, and then nothing below
			continue
		}
		if links++; links > 40 {
			return "", path // ELOOP, at once
		}
		if filepath.IsAbs(target) {
			at = "/"
		}
		todo = append(strings.Split(target, "/"), todo...)
	}
	return "", at
}

// slowMounts is slowMountAt for all of paths: pathCall.on.
func (t *mountTable) slowMounts(paths ...string) string {
	var ids []string
	for _, p := range paths {
		if id, _ := t.slowMountAt(p); id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return strings.Join(ids, " ")
}

// slowMountsOf is slowMounts for a pattern, which may match on any mount
// below the directory its fixed part names.
func (t *mountTable) slowMountsOf(pattern string) string {
	dir := pattern
	if i := strings.IndexAny(pattern, `*?[\`); i >= 0 {
		dir = pattern[:strings.LastIndexByte(pattern[:i], '/')+1]
	}
	id, dir := t.slowMountAt(dir)
	ids := []string{id}
	for _, ms := range t.children {
		for _, m := range ms {
			if mounts.MayNotAnswer(m.fstype) && strings.HasPrefix(m.at, strings.TrimSuffix(dir, "/")+"/") {
				ids = append(ids, m.id)
			}
		}
	}
	slices.Sort(ids)
	return strings.Join(ids, " ")
}
