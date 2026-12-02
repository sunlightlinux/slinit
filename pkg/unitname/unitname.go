// Package unitname escapes strings and paths for unit names the way
// systemd does (src/basic/unit-name.c), so a script that builds an
// instance name with systemd-escape gets the same name from
// slinit-escape: "/dev/sda1" is "dev-sda1", "a b" is "a\x20b".
//
// The functions follow systemd's one for one, errors included: what
// systemd refuses (an unescape of a bad \x, a path that is not
// normalized) is refused here with ErrInvalid.
package unitname

import (
	"encoding/binary"
	"errors"
	"strings"
)

// ErrInvalid is systemd's -EINVAL: the input cannot be escaped,
// unescaped or mangled as asked.
var ErrInvalid = errors.New("invalid argument")

// MaxLen is UNIT_NAME_MAX: a unit name is shorter than this.
const MaxLen = 256

// pathMax and nameMax are Linux's PATH_MAX and NAME_MAX, which
// path_is_valid checks against.
const (
	pathMax = 4096
	nameMax = 255
)

const (
	alphanumerical = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	validChars     = alphanumerical + ":-_.\\"
	validCharsAt   = "@" + validChars
	validCharsGlob = validCharsAt + "[]!-*?"
	globChars      = "*?["
	hexDigits      = "0123456789abcdef"
)

// Types are the unit types, the suffixes a unit name may end in.
var Types = []string{"service", "socket", "target", "device", "mount", "automount", "swap", "timer", "path", "slice", "scope"}

// Flags say which forms of name IsValid accepts.
type Flags uint8

const (
	Plain    Flags = 1 << iota // foo.service
	Instance                   // foo@bar.service
	Template                   // foo@.service
	Any      = Plain | Instance | Template
)

// IsType reports whether t is a unit type.
func IsType(t string) bool {
	for _, x := range Types {
		if x == t {
			return true
		}
	}
	return false
}

func inCharset(s, set string) bool {
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(set, s[i]) < 0 {
			return false
		}
	}
	return true
}

// IsValid is unit_name_is_valid.
func IsValid(n string, flags Flags) bool {
	if flags == 0 || n == "" || len(n) >= MaxLen {
		return false
	}
	e := strings.LastIndexByte(n, '.')
	if e <= 0 || !IsType(n[e+1:]) {
		return false
	}
	at := -1
	for i := 0; i < e; i++ {
		if n[i] == '@' && at < 0 {
			at = i
		}
		if strings.IndexByte(validCharsAt, n[i]) < 0 {
			return false
		}
	}
	if at == 0 {
		return false
	}
	if flags&Plain != 0 && at < 0 {
		return true
	}
	if flags&Instance != 0 && at >= 0 && e > at+1 {
		return true
	}
	if flags&Template != 0 && at >= 0 && e == at+1 {
		return true
	}
	return false
}

// instanceIsValid is unit_instance_is_valid.
func instanceIsValid(i string) bool { return i != "" && inCharset(i, "@"+validChars) }

func escapeChar(b *strings.Builder, c byte) {
	b.WriteString(`\x`)
	b.WriteByte(hexDigits[c>>4])
	b.WriteByte(hexDigits[c&15])
}

// Escape is unit_name_escape: '/' becomes '-', a leading '.' and every
// byte outside [a-zA-Z0-9:_.] (and '-', '\') becomes \xNN.
func Escape(f string) string {
	var b strings.Builder
	if strings.HasPrefix(f, ".") {
		escapeChar(&b, '.')
		f = f[1:]
	}
	for i := 0; i < len(f); i++ {
		c := f[i]
		switch {
		case c == '/':
			b.WriteByte('-')
		case c == '-' || c == '\\' || strings.IndexByte(validChars, c) < 0:
			escapeChar(&b, c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func unhex(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// Unescape is unit_name_unescape: '-' becomes '/', \xNN the byte (not
// NUL); any other backslash is refused.
func Unescape(f string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(f); i++ {
		switch c := f[i]; c {
		case '-':
			b.WriteByte('/')
		case '\\':
			// \xNN, all of it there (systemd reads the NUL past the end
			// as a bad hex digit).
			if i+3 >= len(f) || f[i+1] != 'x' {
				return "", ErrInvalid
			}
			a, d := unhex(f[i+2]), unhex(f[i+3])
			if a < 0 || d < 0 {
				return "", ErrInvalid
			}
			v := byte(a<<4 | d)
			if v == 0 {
				return "", ErrInvalid
			}
			b.WriteByte(v)
			i += 3
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), nil
}

// skipSlashOrDot is path-util.c's skip_slash_or_dot.
func skipSlashOrDot(p string) string {
	for p != "" {
		if p[0] == '/' {
			p = p[1:]
			continue
		}
		if strings.HasPrefix(p, "./") {
			p = p[2:]
			continue
		}
		break
	}
	return p
}

// firstComponent is path_find_first_component: the first component of p
// (ok false when there is none), what follows it, and whether the path
// is invalid there (a component longer than NAME_MAX, or ".." when
// acceptDotDot is false).
func firstComponent(p string, acceptDotDot bool) (comp, rest string, ok, invalid bool) {
	first := skipSlashOrDot(p)
	if first == "" {
		return "", "", false, false
	}
	if first == "." {
		return "", "", false, false
	}
	end := strings.IndexByte(first, '/')
	if end < 0 {
		end = len(first)
	}
	if end > nameMax {
		return "", "", false, true
	}
	comp = first[:end]
	if !acceptDotDot && comp == ".." {
		return "", "", false, true
	}
	next := skipSlashOrDot(first[end:])
	if next == "." {
		next = ""
	}
	return comp, next, true, false
}

// pathIsValidFull is path_is_valid_full.
func pathIsValidFull(p string, acceptDotDot bool) bool {
	if p == "" {
		return false
	}
	consumed := 0
	rest := p
	for {
		_, next, ok, invalid := firstComponent(rest, acceptDotDot)
		if invalid {
			return false
		}
		if !ok {
			next = ""
		}
		consumed = len(p) - len(next)
		if consumed >= pathMax {
			return false
		}
		if next == "" {
			return true
		}
		rest = next
	}
}

// PathIsValid is path_is_valid.
func PathIsValid(p string) bool { return pathIsValidFull(p, true) }

// pathIsNormalized is path_is_normalized.
func pathIsNormalized(p string) bool {
	if !pathIsValidFull(p, false) {
		return false
	}
	if p == "." || strings.HasPrefix(p, "./") || strings.HasSuffix(p, "/.") || strings.Contains(p, "/./") {
		return false
	}
	return !strings.Contains(p, "//")
}

// PathIsNormalized is path_is_normalized, for messages.
func PathIsNormalized(p string) bool { return pathIsNormalized(p) }

// simplify is path_simplify (without PATH_SIMPLIFY_KEEP_TRAILING_SLASH).
func simplify(path string) string {
	if path == "" {
		return path
	}
	absolute := path[0] == '/'
	var b strings.Builder
	if absolute {
		b.WriteByte('/')
	}
	rest := path
	if absolute {
		rest = path[1:]
	}
	addSlash, beginning := false, true
	for {
		comp, next, ok, invalid := firstComponent(rest, true)
		if !ok && !invalid {
			break
		}
		if !invalid && absolute && beginning && comp == ".." {
			rest = next
			continue
		}
		beginning = false
		if addSlash {
			b.WriteByte('/')
		}
		if invalid {
			// Refuse to simplify the rest of an invalid path.
			b.WriteString(rest)
			return b.String()
		}
		b.WriteString(comp)
		addSlash = true
		rest = next
	}
	if b.Len() == 0 {
		return "."
	}
	return b.String()
}

// emptyOrRoot is empty_or_root.
func emptyOrRoot(p string) bool {
	return p == "" || strings.Trim(p, "/") == "" || simplify(p) == "/"
}

// PathEscape is unit_name_path_escape: the path simplified, its leading
// and trailing slashes dropped, escaped; the root is "-". A path that is
// not normalized once simplified ("..") is refused.
func PathEscape(f string) (string, error) {
	p := simplify(f)
	if emptyOrRoot(p) {
		return "-", nil
	}
	if !pathIsNormalized(p) {
		return "", ErrInvalid
	}
	p = strings.TrimRight(p, "/")
	return Escape(strings.TrimLeft(p, "/")), nil
}

// PathUnescape is unit_name_path_unescape.
func PathUnescape(f string) (string, error) {
	if f == "" {
		return "", ErrInvalid
	}
	if f == "-" {
		return "/", nil
	}
	w, err := Unescape(f)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(w, "/") || strings.HasSuffix(w, "/") {
		return "", ErrInvalid
	}
	s := "/" + w
	if !pathIsNormalized(s) {
		return "", ErrInvalid
	}
	return s, nil
}

// ReplaceInstance is unit_name_replace_instance: the template's (or an
// instance's) instance replaced by instance.
func ReplaceInstance(original, instance string) (string, error) {
	if !IsValid(original, Instance|Template) || !instanceIsValid(instance) {
		return "", ErrInvalid
	}
	at := strings.IndexByte(original, '@')
	dot := strings.LastIndexByte(original, '.')
	s := original[:at+1] + instance + original[dot:]
	if !IsValid(s, Instance) {
		return "", ErrInvalid
	}
	return s, nil
}

// TemplateOf is unit_name_template: foo@bar.service's foo@.service.
func TemplateOf(f string) (string, error) {
	if !IsValid(f, Instance|Template) {
		return "", ErrInvalid
	}
	at := strings.IndexByte(f, '@')
	dot := strings.LastIndexByte(f, '.')
	return f[:at+1] + f[dot:], nil
}

// InstanceOf is unit_name_to_instance: the instance of foo@bar.service,
// "" for a template; ok is false for a name with no '@'.
func InstanceOf(n string) (instance string, ok bool, err error) {
	if !IsValid(n, Any) {
		return "", false, ErrInvalid
	}
	at := strings.IndexByte(n, '@')
	if at < 0 {
		return "", false, nil
	}
	p := n[at+1:]
	dot := strings.LastIndexByte(p, '.')
	if dot < 0 {
		return "", false, ErrInvalid
	}
	return p[:dot], true, nil
}

// hashKey is LONG_UNIT_NAME_HASH_KEY.
var hashKey = [16]byte{0xec, 0xf2, 0x37, 0xfb, 0x58, 0x32, 0x4a, 0x32, 0x84, 0x9f, 0x06, 0x9b, 0x0d, 0x21, 0xeb, 0x9a}

const hashChars = 16

// hashLong is unit_name_hash_long: a name too long for a unit, cut and
// given the SipHash-2-4 of the whole name.
func hashLong(name string) (string, error) {
	if len(name) < MaxLen {
		return "", ErrInvalid
	}
	dot := strings.LastIndexByte(name, '.')
	if dot < 0 || !IsType(name[dot+1:]) {
		return "", ErrInvalid
	}
	suffix := name[dot:]
	h := siphash24(append([]byte(name), 0), hashKey)
	var le [8]byte
	binary.LittleEndian.PutUint64(le[:], h)
	var hb strings.Builder
	for _, c := range le {
		hb.WriteByte(hexDigits[c>>4])
		hb.WriteByte(hexDigits[c&15])
	}
	n := MaxLen - 1 - len(suffix[1:]) - hashChars - 2
	return name[:n] + "_" + hb.String() + suffix, nil
}

// FromPath is unit_name_from_path: the path escaped with suffix (".mount",
// ".device"), hashed when too long.
func FromPath(path, suffix string) (string, error) {
	if !strings.HasPrefix(suffix, ".") || !IsType(suffix[1:]) {
		return "", ErrInvalid
	}
	p, err := PathEscape(path)
	if err != nil {
		return "", err
	}
	s := p + suffix
	if len(s) >= MaxLen {
		if s, err = hashLong(s); err != nil {
			return "", err
		}
	}
	if !IsValid(s, Plain) {
		return "", ErrInvalid
	}
	return s, nil
}

// isDevicePath is is_device_path: /dev/ or /sys/ with something after.
func isDevicePath(p string) bool {
	for _, pre := range []string{"/dev", "/sys"} {
		if r, ok := pathStartsWith(p, pre); ok && r != "" {
			return true
		}
	}
	return false
}

// pathStartsWith is path_startswith for an absolute prefix: what of p
// follows prefix, component-wise.
func pathStartsWith(p, prefix string) (string, bool) {
	if !strings.HasPrefix(p, "/") {
		return "", false
	}
	pc := strings.Split(strings.Trim(simplify(prefix), "/"), "/")
	rest := p
	for _, want := range pc {
		comp, next, ok, invalid := firstComponent(rest, true)
		if !ok || invalid || comp != want {
			return "", false
		}
		rest = next
	}
	return strings.TrimLeft(rest, "/"), true
}

// Mangle is unit_name_mangle with no flags and the suffix ".service": a
// valid name as it is; an absolute path as its device (under /dev or
// /sys) or mount unit; anything else escaped, the obvious characters
// only, with ".service" added when it has no unit suffix. mangled says
// whether anything was escaped.
func Mangle(name string) (out string, mangled bool, err error) {
	const suffix = ".service"
	if name == "" {
		return "", false, ErrInvalid
	}
	if IsValid(name, Any) {
		return name, false, nil
	}
	if strings.HasPrefix(name, "/") {
		n := simplify(name)
		if isDevicePath(n) {
			u, err := FromPath(n, ".device")
			if err == nil {
				return u, true, nil
			}
			if err != ErrInvalid {
				return "", false, err
			}
		}
		u, err := FromPath(n, ".mount")
		if err == nil {
			return u, true, nil
		}
		if err != ErrInvalid {
			return "", false, err
		}
	}
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c == '/':
			b.WriteByte('-')
			mangled = true
		case strings.IndexByte(validCharsAt, c) < 0:
			escapeChar(&b, c)
			mangled = true
		default:
			b.WriteByte(c)
		}
	}
	s := b.String()
	// unit_name_to_type: a type only for a valid name.
	if !IsValid(s, Any) {
		s += suffix
	}
	if !IsValid(s, Any) {
		return "", false, ErrInvalid
	}
	return s, mangled, nil
}

// StringIsGlob is string_is_glob.
func StringIsGlob(s string) bool { return strings.ContainsAny(s, globChars) }

// SipHash24 is SipHash-2-4 of in under the key k, as systemd's
// siphash24(): for the other hashes slinit must agree with systemd on
// (a timer's FixedRandomDelay=, in pkg/service).
func SipHash24(in []byte, k [16]byte) uint64 { return siphash24(in, k) }

// siphash24 is SipHash-2-4, as systemd's siphash24().
func siphash24(in []byte, k [16]byte) uint64 {
	k0 := binary.LittleEndian.Uint64(k[0:8])
	k1 := binary.LittleEndian.Uint64(k[8:16])
	v0 := k0 ^ 0x736f6d6570736575
	v1 := k1 ^ 0x646f72616e646f6d
	v2 := k0 ^ 0x6c7967656e657261
	v3 := k1 ^ 0x7465646279746573
	rotl := func(x uint64, b uint) uint64 { return x<<b | x>>(64-b) }
	round := func() {
		v0 += v1
		v1 = rotl(v1, 13)
		v1 ^= v0
		v0 = rotl(v0, 32)
		v2 += v3
		v3 = rotl(v3, 16)
		v3 ^= v2
		v0 += v3
		v3 = rotl(v3, 21)
		v3 ^= v0
		v2 += v1
		v1 = rotl(v1, 17)
		v1 ^= v2
		v2 = rotl(v2, 32)
	}
	n := len(in)
	i := 0
	for ; i+8 <= n; i += 8 {
		m := binary.LittleEndian.Uint64(in[i:])
		v3 ^= m
		round()
		round()
		v0 ^= m
	}
	var last [8]byte
	copy(last[:], in[i:])
	last[7] = byte(n)
	m := binary.LittleEndian.Uint64(last[:])
	v3 ^= m
	round()
	round()
	v0 ^= m
	v2 ^= 0xff
	round()
	round()
	round()
	round()
	return v0 ^ v1 ^ v2 ^ v3
}
