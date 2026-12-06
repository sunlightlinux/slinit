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
// empty, matches nothing: export omits it too (and so _UID=0, _PID=0).

// MaxMatchTerms bounds the FIELD=VALUE terms of one query, whatever its
// groups. journalctl has no such limit; a request comes over a socket
// that PID 1 serves, and every term costs a comparison per buffered
// event.
const MaxMatchTerms = 256

// coreField is a field the journal stores outside Event.Fields.
type coreField struct {
	name  string
	value func(*Event) string
}

// exportFields are the fields `-o export` prints, besides its two
// __ timestamps and the freeform Fields, in the order it prints them.
var exportFields = []coreField{
	{"PRIORITY", func(e *Event) string { return strconv.Itoa(int(e.Prio)) }},
	{"MESSAGE", func(e *Event) string { return e.Msg }},
	{"SYSLOG_IDENTIFIER", func(e *Event) string { return e.SyslogIdentifier }},
	{"_TRANSPORT", func(e *Event) string { return string(e.Transport) }},
	{"_SLINIT_UNIT", func(e *Event) string { return e.Unit }},
	{"_PID", func(e *Event) string { return positiveInt(e.Pid) }},
	{"_UID", func(e *Event) string { return positiveInt(e.Uid) }},
	{"_GID", func(e *Event) string { return positiveInt(e.Gid) }},
	{"_COMM", func(e *Event) string { return e.Comm }},
	{"_EXE", func(e *Event) string { return e.Exe }},
	{"_CMDLINE", func(e *Event) string { return e.Cmdline }},
	{"_HOSTNAME", func(e *Event) string { return e.Hostname }},
	{"_BOOT_ID", func(e *Event) string { return e.BootID }},
	{"_MACHINE_ID", func(e *Event) string { return e.MachineID }},
}

// verboseOnlyFields are the names `-o verbose` (and `--fields`) use
// where export has another, with the value verbose prints. Verbose's
// PRIORITY is the level's name; a match takes export's number, as
// journalctl's PRIORITY= does.
var verboseOnlyFields = []coreField{
	{"TS_NSEC", func(e *Event) string { return strconv.FormatInt(e.Ts, 10) }},
	{"MTS_NSEC", func(e *Event) string { return strconv.FormatInt(e.Mts, 10) }},
	{"TRANSPORT", func(e *Event) string { return string(e.Transport) }},
	{"UNIT", func(e *Event) string { return e.Unit }},
}

// coreFieldByName indexes both tables for matching.
var coreFieldByName = func() map[string]func(*Event) string {
	m := make(map[string]func(*Event) string, len(exportFields)+len(verboseOnlyFields))
	for _, f := range exportFields {
		m[f.name] = f.value
	}
	for _, f := range verboseOnlyFields {
		m[f.name] = f.value
	}
	return m
}()

func positiveInt(n int) string {
	if n <= 0 {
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

// hasFieldValue reports whether e has value for the field name: the
// stored field of that name or the freeform one, either may match.
func (e *Event) hasFieldValue(name string, values []string) bool {
	if get, ok := coreFieldByName[name]; ok {
		if v := get(e); v != "" && containsString(values, v) {
			return true
		}
	}
	if v, ok := e.Fields[name]; ok && v != "" && containsString(values, v) {
		return true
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
}

// matchGroup is the AND of its fields.
type matchGroup []matchAlt

func (g matchGroup) match(e *Event) bool {
	for _, a := range g {
		if !e.hasFieldValue(a.name, a.values) {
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
