package journal

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Field matches are journalctl's FIELD=VALUE arguments. A query carries
// them as groups of "FIELD=VALUE" terms: an event passes a group when,
// for every field the group names, one of the group's values for that
// field is a value the event has for it (different fields AND, the same
// field ORs); it passes the matches when it passes any group (journalctl
// separates groups with "+"). The matches AND with every other filter
// of the query.
//
// A field's values are what `slinit-journalctl -o export` prints for
// it, from EachExportField, so `-o export | grep -x FIELD=VALUE` and a
// FIELD=VALUE match agree. A field the event does not have, or has
// empty, matches nothing: export omits it too.

// MaxMatchTerms bounds the FIELD=VALUE terms of one query, whatever its
// groups. journalctl has no such limit; a request comes over a socket
// that PID 1 serves, and every term costs a comparison per buffered
// event.
const MaxMatchTerms = 256

// coreField is a field the journal stores outside Event.Fields.
type coreField struct {
	name  string
	value func(*Event) string
	// num, for the ids, gives the number itself, -1 when the event has
	// none, so a match compares ints rather than formatting one per
	// event.
	num func(*Event) int
}

// exportFields are the fields `-o export` prints, besides its two
// __ timestamps and the freeform Fields, in the order it prints them.
var exportFields = []coreField{
	{"PRIORITY", func(e *Event) string { return strconv.Itoa(int(e.Prio)) }, nil},
	{"MESSAGE", func(e *Event) string { return e.Msg }, nil},
	{"SYSLOG_IDENTIFIER", func(e *Event) string { return e.SyslogIdentifier }, nil},
	{"_TRANSPORT", func(e *Event) string { return string(e.Transport) }, nil},
	{"_SLINIT_UNIT", func(e *Event) string { return e.Unit }, nil},
	{"_SLINIT_USER_UNIT", func(e *Event) string { return e.UserUnit }, nil},
	{"_PID", func(e *Event) string { return idText(e.pidNum()) }, (*Event).pidNum},
	{"_UID", func(e *Event) string { return idText(e.UIDNum()) }, (*Event).UIDNum},
	{"_GID", func(e *Event) string { return idText(e.GIDNum()) }, (*Event).GIDNum},
	{"_COMM", func(e *Event) string { return e.Comm }, nil},
	{"_EXE", func(e *Event) string { return e.Exe }, nil},
	{"_CMDLINE", func(e *Event) string { return e.Cmdline }, nil},
	{"_HOSTNAME", func(e *Event) string { return e.Hostname }, nil},
	{"_BOOT_ID", func(e *Event) string { return e.BootID }, nil},
	{"_MACHINE_ID", func(e *Event) string { return e.MachineID }, nil},
	{"_NAMESPACE", func(e *Event) string { return e.Namespace }, nil},
}

// coreFieldByName indexes exportFields for matching. The names only
// -o verbose and --fields use (UNIT, TRANSPORT, TS_NSEC, MTS_NSEC) are
// not in it: export does not print them, so they match only a sender's
// field of that name, as export shows it. A sender may also send a
// PRIORITY, MESSAGE or SYSLOG_IDENTIFIER field of its own; export
// prints it beside the computed one, and a match finds either. The
// trusted forms are the _ fields (_SLINIT_UNIT, _TRANSPORT, ...), which
// no sender can set.
var coreFieldByName = func() map[string]*coreField {
	m := make(map[string]*coreField, len(exportFields))
	for i := range exportFields {
		m[exportFields[i].name] = &exportFields[i]
	}
	return m
}()

func (e *Event) pidNum() int {
	if e.Pid <= 0 {
		return -1
	}
	return e.Pid
}

// UIDNum is the event's _UID, -1 when it has none. A zero Uid is root's
// when the event has a process: the three ids are recorded together.
func (e *Event) UIDNum() int { return e.withPid(e.Uid) }

// GIDNum is the event's _GID, as UIDNum.
func (e *Event) GIDNum() int { return e.withPid(e.Gid) }

func (e *Event) withPid(id int) int {
	if id < 0 || id == 0 && e.Pid <= 0 {
		return -1
	}
	return id
}

func idText(n int) string {
	if n < 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// EachExportField calls fn with every field `-o export` prints for e,
// in its order: the stored fields, then e.Fields sorted by name. A
// value may be empty; export skips those, and a match never finds one.
func (e *Event) EachExportField(fn func(name, value string)) {
	for _, f := range exportFields {
		fn(f.name, f.value(e))
	}
	keys := make([]string, 0, len(e.Fields))
	for k := range e.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fn(k, e.Fields[k])
	}
}

// match reports whether e has one of a's values for a's field: the
// stored field of that name or the freeform one, either may match.
func (a *matchAlt) match(e *Event) bool {
	switch {
	case a.core == nil:
	case a.core.num != nil:
		if n := a.core.num(e); n >= 0 && containsInt(a.ints, n) {
			return true
		}
	default:
		if v := a.core.value(e); v != "" && containsString(a.values, v) {
			return true
		}
	}
	if v, ok := e.Fields[a.name]; ok && v != "" && containsString(a.values, v) {
		return true
	}
	return false
}

func containsInt(list []int, n int) bool {
	for _, v := range list {
		if v == n {
			return true
		}
	}
	return false
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// matchAlt is one field of a group and the values that satisfy it.
type matchAlt struct {
	name   string
	values []string
	core   *coreField // the stored field of that name, if any
	ints   []int      // for a numeric core field: values in export's form
}

// matchGroup is the AND of its fields.
type matchGroup []matchAlt

func (g matchGroup) match(e *Event) bool {
	for i := range g {
		if !g[i].match(e) {
			return false
		}
	}
	return true
}

// compileGroups folds each group's terms by field, keeping the order
// in which fields first appear. Terms are not checked here.
func compileGroups(groups [][]string) []matchGroup {
	out := make([]matchGroup, 0, len(groups))
	for _, terms := range groups {
		var g matchGroup
		for _, term := range terms {
			name, value, _ := strings.Cut(term, "=")
			i := 0
			for i < len(g) && g[i].name != name {
				i++
			}
			if i == len(g) {
				g = append(g, matchAlt{name: name})
			}
			g[i].values = append(g[i].values, value)
		}
		for i := range g {
			g[i].core = coreFieldByName[g[i].name]
			if g[i].core == nil || g[i].core.num == nil {
				continue
			}
			// Only the form export prints can match: "7", never
			// "007" or "+7".
			for _, v := range g[i].values {
				if n, err := strconv.Atoi(v); err == nil && n >= 0 && strconv.Itoa(n) == v {
					g[i].ints = append(g[i].ints, n)
				}
			}
		}
		out = append(out, g)
	}
	return out
}

// matchAny reports whether e passes any group.
func matchAny(groups []matchGroup, e *Event) bool {
	for _, g := range groups {
		if g.match(e) {
			return true
		}
	}
	return false
}

// checkMatchTerm checks one FIELD=VALUE term as journalctl does
// (sd-journal's match_is_valid: a name of A-Z, 0-9 and _, not starting
// with "__", then "="), and bounds its name and value by the longest the
// journal stores.
func checkMatchTerm(term string) error {
	name, value, ok := strings.Cut(term, "=")
	if !ok || !validMatchName(name) {
		return fmt.Errorf("invalid match %q: want FIELD=VALUE, FIELD of A-Z, 0-9 and _ not starting with __", term)
	}
	if len(name) > MaxFieldNameLen {
		return fmt.Errorf("invalid match: field name longer than %d bytes", MaxFieldNameLen)
	}
	if len(value) > MaxMessageLen {
		return fmt.Errorf("invalid match %s=: value longer than %d bytes", name, MaxMessageLen)
	}
	return nil
}

// IsMatchTerm reports whether s has the form of a FIELD=VALUE match,
// bounds aside: what a CLI peeking for an option's optional argument
// must leave to the matches.
func IsMatchTerm(s string) bool {
	name, _, ok := strings.Cut(s, "=")
	return ok && validMatchName(name)
}

func validMatchName(name string) bool {
	if name == "" || strings.HasPrefix(name, "__") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'A' && c <= 'Z') && !(c >= '0' && c <= '9') && c != '_' {
			return false
		}
	}
	return true
}

// errPlusPlacement is journalctl's message for a "+" with no term on
// one side of it.
var errPlusPlacement = errors.New(`"+" can only be used between terms`)

// ParseMatchArgs splits journalctl's match arguments into groups at each
// "+" and checks every term. Absolute paths are the caller's to turn
// into terms first: they name a file on the caller's side.
func ParseMatchArgs(args []string) ([][]string, error) {
	var groups [][]string
	var cur []string
	for _, a := range args {
		if a == "+" {
			if len(cur) == 0 {
				return nil, errPlusPlacement
			}
			groups = append(groups, cur)
			cur = nil
			continue
		}
		cur = append(cur, a)
	}
	if len(cur) == 0 {
		if len(groups) == 0 {
			return nil, nil
		}
		return nil, errPlusPlacement
	}
	groups = append(groups, cur)
	if err := checkMatches(groups); err != nil {
		return nil, err
	}
	return groups, nil
}

// checkMatches checks groups as a client sent them: no empty group,
// every term valid, at most MaxMatchTerms terms in all.
func checkMatches(groups [][]string) error {
	n := 0
	for _, g := range groups {
		if len(g) == 0 {
			return errPlusPlacement
		}
		n += len(g)
		if n > MaxMatchTerms {
			return fmt.Errorf("more than %d match terms", MaxMatchTerms)
		}
		for _, term := range g {
			if err := checkMatchTerm(term); err != nil {
				return err
			}
		}
	}
	return nil
}

// CompileMatches checks q.Matches (they may come from a client over a
// socket) and prepares them, so Match does not regroup the terms for
// every event. A query that uses Matches calls it before Match.
func (q *QueryFilter) CompileMatches() error {
	q.matchGroups = nil
	if len(q.Matches) == 0 {
		return nil
	}
	if err := checkMatches(q.Matches); err != nil {
		return err
	}
	q.matchGroups = compileGroups(q.Matches)
	return nil
}
