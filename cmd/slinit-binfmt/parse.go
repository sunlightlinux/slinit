package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
)

// spec is one binfmt_misc registration entry — an opaque line as far
// as the kernel is concerned, plus the name we peeled off it for
// bookkeeping (unregister-then-register, `--unregister` mode, etc.).
type spec struct {
	name string // 2nd field, used to name /proc/sys/fs/binfmt_misc/<name>
	line string // exact bytes written to /proc/sys/fs/binfmt_misc/register
}

// parseFile drops blank lines and comment lines (leading '#' or ';'
// per the systemd-binfmt(1) convention) and returns one spec per
// remaining line. A malformed line is an error naming it, and the other
// lines count, as for systemd-binfmt: one of them used to cost the
// file's other formats.
func parseFile(r io.Reader, source string) ([]spec, error) {
	var out []spec
	var errs []error
	sc := bufio.NewScanner(r)
	// systemd reads lines up to 1 MiB (LONG_LINE_MAX); the default 64 KiB
	// stopped at a longer one and dropped every line after it.
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		raw := sc.Text()
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed[0] == '#' || trimmed[0] == ';' {
			continue
		}
		name, err := parseName(trimmed)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s:%d: %w", source, lineNo, err))
			continue
		}
		out = append(out, spec{name: name, line: trimmed})
	}
	if err := sc.Err(); err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", source, err))
	}
	return out, errors.Join(errs...)
}

// parseName pulls the 2nd delimiter-separated field out of a binfmt
// spec. The first character of the line is the delimiter; the format
// is `:name:type:offset:magic:mask:interpreter:flags` when the
// delimiter is `:`, but any single-byte non-alnum char is allowed.
func parseName(line string) (string, error) {
	if len(line) < 3 {
		return "", fmt.Errorf("spec too short to contain a delimiter and name")
	}
	delim := line[0]
	// Kernel forbids alnum and NUL as delimiter; systemd is stricter
	// and requires it to be printable non-alnum. We only reject the
	// definitely-bad cases so unusual but legal specs still work.
	if delim == 0 || (delim >= '0' && delim <= '9') ||
		(delim >= 'a' && delim <= 'z') ||
		(delim >= 'A' && delim <= 'Z') {
		return "", fmt.Errorf("delimiter %q is alnum/NUL", delim)
	}
	// Find the second occurrence of delim — everything between it and
	// the first is the name.
	i := strings.IndexByte(line[1:], delim)
	if i < 0 {
		return "", fmt.Errorf("no closing delimiter after name")
	}
	name := line[1 : 1+i]
	if name == "" {
		return "", fmt.Errorf("empty name field")
	}
	// The kernel accepts up to 128-ish characters and rejects '/' /
	// NUL. Both would produce clearly broken procfs paths.
	if strings.ContainsAny(name, "/\x00") {
		return "", fmt.Errorf("name %q contains illegal characters", name)
	}
	// The name becomes binfmt_misc/<name>, which registerSpec writes -1
	// to: as "status" that removes every format. "register" is the
	// other control file; "." and ".." the kernel refuses itself.
	switch name {
	case "status", "register", ".", "..":
		return "", fmt.Errorf("name %q is reserved", name)
	}
	return name, nil
}
