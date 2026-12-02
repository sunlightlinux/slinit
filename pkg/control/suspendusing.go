package control

import (
	"encoding/binary"
	"fmt"
	"path/filepath"
	"strings"
)

// CmdSuspendUsing's payload:
//
//	[state_len(1)][state][count(1)] count × [path_len(2, LE)][path]
//
// state as CmdSuspend's ("" is mem); each path a program to run instead
// of the kernel write, tried in order.

// CheckSuspendUsingPath is what a program named in a CmdSuspendUsing
// request must be: an absolute path in canonical form, so the file the
// daemon checks and the file it runs are the one named. Where it is and
// who owns it is the daemon's to check when it runs it.
func CheckSuspendUsingPath(p string) error {
	switch {
	case p == "" || len(p) > SuspendUsingPathMax:
		return fmt.Errorf("program path of %d bytes", len(p))
	case strings.ContainsAny(p, "\x00\n"):
		return fmt.Errorf("program path %q holds a NUL or a newline", p)
	case !filepath.IsAbs(p) || filepath.Clean(p) != p:
		return fmt.Errorf("program path %q is not absolute and clean", p)
	}
	return nil
}

// EncodeSuspendUsing builds a CmdSuspendUsing payload.
func EncodeSuspendUsing(state string, using []string) ([]byte, error) {
	if len(state) > 0xFF {
		return nil, fmt.Errorf("state too long (max 255 bytes)")
	}
	if len(using) == 0 || len(using) > SuspendUsingMax {
		return nil, fmt.Errorf("%d programs, want 1 to %d", len(using), SuspendUsingMax)
	}
	b := append([]byte{byte(len(state))}, state...)
	b = append(b, byte(len(using)))
	for _, p := range using {
		if err := CheckSuspendUsingPath(p); err != nil {
			return nil, err
		}
		b = binary.LittleEndian.AppendUint16(b, uint16(len(p)))
		b = append(b, p...)
	}
	return b, nil
}

// DecodeSuspendUsing parses a CmdSuspendUsing payload, refusing one
// that is truncated, has bytes left over, or names a program
// CheckSuspendUsingPath refuses.
func DecodeSuspendUsing(payload []byte) (state string, using []string, err error) {
	if len(payload) < 1 || 1+int(payload[0])+1 > len(payload) {
		return "", nil, fmt.Errorf("suspend-using: truncated state")
	}
	n := int(payload[0])
	state = string(payload[1 : 1+n])
	rest := payload[1+n:]
	count := int(rest[0])
	rest = rest[1:]
	if count == 0 || count > SuspendUsingMax {
		return "", nil, fmt.Errorf("suspend-using: %d programs, want 1 to %d", count, SuspendUsingMax)
	}
	for range count {
		if len(rest) < 2 {
			return "", nil, fmt.Errorf("suspend-using: truncated program path")
		}
		l := int(binary.LittleEndian.Uint16(rest))
		if 2+l > len(rest) {
			return "", nil, fmt.Errorf("suspend-using: program path length %d exceeds payload", l)
		}
		p := string(rest[2 : 2+l])
		if err := CheckSuspendUsingPath(p); err != nil {
			return "", nil, fmt.Errorf("suspend-using: %w", err)
		}
		using = append(using, p)
		rest = rest[2+l:]
	}
	if len(rest) != 0 {
		return "", nil, fmt.Errorf("suspend-using: %d bytes after the last program", len(rest))
	}
	return state, using, nil
}
