package service

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path/filepath"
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
	if !t.mayNotAnswer || !filepath.IsAbs(path) {
		return false
	}
	if t.root.id == "" {
		return true // a chroot without a mount at its root: no telling
	}
	blocks := func(p string) bool { return mounts.MayNotAnswer(t.on(p).fstype) }
	at := "/" // resolved so far
	if blocks(at) {
		return true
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
		if blocks(next) {
			return true
		}
		target, err := os.Readlink(next)
		if err != nil {
			at = next // no link; or nothing there, and then nothing below
			continue
		}
		if links++; links > 40 {
			return false // ELOOP, at once
		}
		if filepath.IsAbs(target) {
			at = "/"
		}
		todo = append(strings.Split(target, "/"), todo...)
	}
	return false
}
