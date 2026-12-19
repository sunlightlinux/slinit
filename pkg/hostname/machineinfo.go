// machineinfo.go — read/write /etc/machine-info in systemd(5) format.
//
// The file is os-release(5)-style: KEY=value or KEY="value" per line,
// blank lines and `#` comments allowed. Values with whitespace, `$`,
// backslashes, or quotes require double-quoting; simple values can
// stay bare. See machine-info(5) for the full grammar.
//
// The parser keeps the text of what it reads, ordering and comments, across
// round-trips so operator-authored files aren't reformatted when
// hostnamectl touches only one key.

package hostname

import (
	"bufio"
	"fmt"
	"os"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/sunlightlinux/slinit/pkg/envfile"
)

// MachineInfoPath is the canonical location; overridable in tests.
var MachineInfoPath = "/etc/machine-info"

// MachineInfo holds the parsed representation of the file. Lines
// preserve their original text; keys is a lookup index by canonical
// name pointing back into lines[].
type MachineInfo struct {
	lines []miLine
	path  string // the file it was loaded from and is saved to
	err   error  // a value Set refused, reported by Save
}

type miLine struct {
	raw    string // original text (blank, comment, or KEY=VALUE, which can be several lines)
	key    string // upper-case KEY when this is an assignment, else ""
	value  string // decoded value (quotes stripped, escapes resolved)
	prefix string // what stood before KEY in a shell file: indentation, "export "
}

// LoadMachineInfo reads the file; missing file yields an empty struct
// so the setter path can freely create it.
func LoadMachineInfo() (*MachineInfo, error) { return LoadEnvFile(MachineInfoPath) }

// LoadEnvFile reads any file in the same KEY=VALUE grammar (os-release(5),
// vconsole.conf(5), locale.conf(5)), keeping comments and every line it
// does not change; Save writes it back to the same path.
//
// Values are read as systemd reads them, see envfile.Split: an unquoted one
// may have spaces and apostrophes in it, and a quoted one may go over
// several lines. A file that ends within a quote is read line by line, so
// that a missing quote costs one line and not the rest of the file.
func LoadEnvFile(path string) (*MachineInfo, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &MachineInfo{path: path}, nil
	}
	if err != nil {
		return nil, err
	}
	entries, closed := envfile.Split(b)
	if !closed {
		return loadLines(path, false)
	}
	mi := &MachineInfo{path: path}
	for _, e := range entries {
		v := stripNUL(e.Value)
		if !utf8.ValidString(v) {
			v = "" // as unset: it cannot go on the bus, and systemd ignores it too
		}
		mi.lines = append(mi.lines, miLine{raw: e.Raw, key: strings.ToUpper(e.Key), value: v})
	}
	return mi, nil
}

// LoadShellEnvFile is LoadEnvFile for a file sourced by a shell, such as
// Void's /etc/rc.conf: an assignment may be preceded by "export ", and
// Set keeps that, and the line's indentation, when it rewrites one. The
// files systemd reads keep the plain grammar, where "export KEY=" is not
// an assignment of KEY.
func LoadShellEnvFile(path string) (*MachineInfo, error) { return loadLines(path, true) }

// loadLines reads a file line by line, an assignment being one line.
func loadLines(path string, shell bool) (*MachineInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &MachineInfo{path: path}, nil
		}
		return nil, err
	}
	defer f.Close()

	mi := &MachineInfo{path: path}
	s := bufio.NewScanner(f)
	// os-release lines are typically short but be generous.
	s.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for s.Scan() {
		raw := s.Text()
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			mi.lines = append(mi.lines, miLine{raw: raw})
			continue
		}
		prefix := raw[:len(raw)-len(strings.TrimLeft(raw, " \t"))]
		if shell && strings.HasPrefix(trimmed, "export ") {
			rest := strings.TrimLeft(trimmed[len("export "):], " \t")
			prefix += trimmed[:len(trimmed)-len(rest)]
			trimmed = rest
		}
		eq := strings.IndexByte(trimmed, '=')
		if eq <= 0 {
			mi.lines = append(mi.lines, miLine{raw: raw})
			continue
		}
		key := strings.ToUpper(strings.TrimSpace(trimmed[:eq]))
		val := decodeValue(strings.TrimSpace(trimmed[eq+1:]))
		if !utf8.ValidString(val) {
			val = "" // as unset: it cannot go on the bus, and systemd ignores it too
		}
		if !shell {
			prefix = ""
		}
		mi.lines = append(mi.lines, miLine{raw: raw, key: key, value: val, prefix: prefix})
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	return mi, nil
}

// get returns the decoded value for KEY (last-wins if repeated).
func (mi *MachineInfo) Get(key string) string {
	key = strings.ToUpper(key)
	var v string
	for _, l := range mi.lines {
		if l.key == key {
			v = l.value
		}
	}
	return v
}

// set rewrites the first occurrence of KEY in-place; missing keys are
// appended. Passing an empty value deletes the key (matches systemd's
// "set to empty string clears" semantics).
//
// A value holding a control character other than a tab is refused: in a
// line-oriented file it could add a second assignment. Save then reports
// the refusal and writes nothing.
func (mi *MachineInfo) Set(key, value string) {
	key = strings.ToUpper(key)
	if strings.IndexFunc(value, func(r rune) bool { return r != '\t' && (r < 0x20 || r == 0x7f) }) >= 0 {
		mi.err = fmt.Errorf("%s: value contains a control character", key)
		return
	}
	if value == "" {
		mi.Delete(key)
		return
	}
	line := fmt.Sprintf("%s=%s", key, encodeValue(value))
	for i, l := range mi.lines {
		if l.key == key {
			mi.lines[i] = miLine{raw: l.prefix + line, key: key, value: value, prefix: l.prefix}
			// Drop later duplicates so a single key = single line.
			mi.lines = removeDupes(mi.lines, key, i)
			return
		}
	}
	mi.lines = append(mi.lines, miLine{raw: line, key: key, value: value})
}

// delete removes every assignment for KEY (blank/comment lines are
// kept in place).
func (mi *MachineInfo) Delete(key string) {
	key = strings.ToUpper(key)
	out := mi.lines[:0]
	for _, l := range mi.lines {
		if l.key == key {
			continue
		}
		out = append(out, l)
	}
	mi.lines = out
}

// save writes the file back atomically (tmp + rename), creating parent
// dirs if needed. A new file has mode 0644, systemd's tmpfiles-installed
// default; one that exists keeps its own.
func (mi *MachineInfo) Save() error {
	if mi.err != nil {
		return mi.err
	}
	path := mi.path
	if path == "" {
		path = MachineInfoPath
	}
	dir := "/etc"
	if idx := strings.LastIndex(path, "/"); idx > 0 {
		dir = path[:idx]
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".envfile.")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
		// Only root can; for another user the file is their own anyway.
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			_ = tmp.Chown(int(sys.Uid), int(sys.Gid))
		}
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	w := bufio.NewWriter(tmp)
	for _, l := range mi.lines {
		if _, err := fmt.Fprintln(w, l.raw); err != nil {
			tmp.Close()
			return err
		}
	}
	if err := w.Flush(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// decodeValue strips os-release(5) quoting: double-quoted values
// interpret \" \\ \$ \` as literals; single-quoted values are literal;
// bare values pass through. Whitespace outside quotes is discarded.
//
// NUL bytes are dropped from the result. They cannot occur in a
// well-formed file, but these values reach consumers that hand them to
// filesystem and exec APIs, where an embedded NUL truncates silently —
// so a malformed /etc/machine-info or /etc/os-release must not be able to
// smuggle one through. Dropped rather than rejected: a stray byte should
// not cost the operator every other field in the file.
//
// Found by FuzzDecodeValue and FuzzParseOSRelease in under a fifth of a
// second, the first time anything ever ran them — they went unnoticed
// because no CI job existed to run a fuzz target.
func decodeValue(raw string) string {
	return stripNUL(decodeQuoting(raw))
}

func stripNUL(s string) string {
	if !strings.ContainsRune(s, 0) {
		return s
	}
	return strings.ReplaceAll(s, "\x00", "")
}

// decodeQuoting is decodeValue's quoting logic, kept separate so the NUL
// guard above cannot be bypassed by a future early return added here.
func decodeQuoting(raw string) string {
	if raw == "" {
		return ""
	}
	if raw[0] == '"' {
		end := strings.LastIndexByte(raw, '"')
		if end <= 0 {
			return raw
		}
		return unescapeDouble(raw[1:end])
	}
	if raw[0] == '\'' {
		end := strings.LastIndexByte(raw, '\'')
		if end <= 0 {
			return raw
		}
		return raw[1:end]
	}
	// Bare token: cut at inline comment.
	if i := strings.IndexAny(raw, " \t#"); i >= 0 {
		raw = raw[:i]
	}
	return raw
}

func unescapeDouble(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			nx := s[i+1]
			switch nx {
			case '"', '\\', '$', '`':
				b.WriteByte(nx)
				i++
				continue
			}
		}
		b.WriteByte(c)
	}
	return b.String()
}

// encodeValue quotes a value if needed, using the minimal form that
// round-trips through decodeValue. Empty values are the caller's
// problem (set() handles empty as delete).
func encodeValue(v string) string {
	if needsQuoting(v) {
		esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`").Replace(v)
		return `"` + esc + `"`
	}
	return v
}

func needsQuoting(v string) bool {
	if v == "" {
		return true
	}
	for _, r := range v {
		switch {
		case r == ' ', r == '\t', r == '\n', r == '#':
			return true
		case r == '"', r == '\'', r == '\\', r == '$', r == '`':
			return true
		case r == '=', r == '&', r == '|', r == ';', r == '<', r == '>':
			return true
		case r == '(', r == ')', r == '{', r == '}':
			return true
		case r == '*', r == '?', r == '~':
			return true
		}
	}
	return false
}

func removeDupes(lines []miLine, key string, keep int) []miLine {
	out := lines[:0]
	for i, l := range lines {
		if i != keep && l.key == key {
			continue
		}
		out = append(out, l)
	}
	return out
}

// Pairs returns the assignments as KEY=VALUE, last value per key winning,
// sorted, the shape systemd's Describe reports machine-info in.
func (mi *MachineInfo) Pairs() []string {
	seen := map[string]string{}
	for _, l := range mi.lines {
		if l.key != "" {
			seen[l.key] = l.value
		}
	}
	out := make([]string, 0, len(seen))
	for k, v := range seen {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}
