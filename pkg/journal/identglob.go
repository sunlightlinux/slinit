package journal

import (
	"fmt"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/posixglob"
)

const (
	// MaxIdentGlobBytes bounds the patterns of a query's identifiers, all
	// of -t together and all of -T: PID 1 tries them on every identifier in
	// its ring, and those are the senders' to choose. Names without a
	// wildcard cost nothing and are not counted.
	MaxIdentGlobBytes = 1024
	// maxGlobIdent is the longest identifier a pattern is tried on. A file
	// name has at most 255 bytes, and an identifier is one, or a few parts
	// of a name.
	maxGlobIdent = 512
)

// identSet is the names of -t or of -T prepared by CompileIdentifiers.
type identSet struct {
	exact map[string]bool
	globs []string
}

func compileIdentSet(names []string) (*identSet, error) {
	if len(names) == 0 {
		return nil, nil
	}
	s := &identSet{exact: make(map[string]bool, len(names))}
	size := 0
	for _, n := range names {
		s.exact[n] = true // a pattern too: "[x]" may be the identifier
		if strings.ContainsAny(n, "*?[") {
			s.globs = append(s.globs, n)
			size += len(n)
		}
	}
	if size > MaxIdentGlobBytes {
		return nil, fmt.Errorf("identifier patterns of %d bytes (max %d)", size, MaxIdentGlobBytes)
	}
	return s, nil
}

func (s *identSet) match(ident string) bool {
	if s.exact[ident] {
		return true
	}
	if len(s.globs) == 0 || len(ident) > maxGlobIdent {
		return false
	}
	for _, g := range s.globs {
		if identGlob(g, ident) {
			return true
		}
	}
	return false
}

// identGlob is fnmatch(3) with FNM_NOESCAPE, as journalctl matches
// identifiers: unlike in a unit's name, a wildcard takes a slash, or
// "postfix*" would leave out "postfix/smtpd".
func identGlob(pattern, ident string) bool {
	noSlash := func(s string) string { return strings.ReplaceAll(s, "/", "\x01") }
	return posixglob.Match(noSlash(pattern), noSlash(ident))
}

// CompileIdentifiers checks the patterns among Identifiers and
// ExcludeIdentifiers against MaxIdentGlobBytes and prepares the names for
// Match. A filter left uncompiled still matches.
func (q *QueryFilter) CompileIdentifiers() (err error) {
	if q.idents, err = compileIdentSet(q.Identifiers); err != nil {
		return err
	}
	q.notIdents, err = compileIdentSet(q.ExcludeIdentifiers)
	return err
}

// matchIdentifier applies Identifiers and ExcludeIdentifiers.
func (q *QueryFilter) matchIdentifier(e *Event) bool {
	if len(q.Identifiers) == 0 && len(q.ExcludeIdentifiers) == 0 {
		return true
	}
	ident := ResolveIdentifier(e)
	in := func(s *identSet, names []string) bool {
		if s != nil {
			return s.match(ident)
		}
		for _, n := range names {
			if n == ident || strings.ContainsAny(n, "*?[") && identGlob(n, ident) {
				return true
			}
		}
		return false
	}
	if len(q.Identifiers) > 0 && !in(q.idents, q.Identifiers) {
		return false
	}
	return !in(q.notIdents, q.ExcludeIdentifiers)
}
