// Package coredump holds what slinit-coredump writes and
// slinit-coredumpctl reads: the storage directory, the file-name scheme
// and the per-crash record.
//
// systemd keeps the crash metadata in the journal and only the core in
// the directory. slinit's journal has no query API another program can
// use, so each crash also gets a small JSON record beside the core,
// written even when the core itself is not kept. Its keys are the
// journal fields systemd-coredump logs, so the two read alike.
package coredump

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

// DefaultDir is systemd's storage directory, kept so tooling and
// documentation written for systemd find the cores where they expect.
const DefaultDir = "/var/lib/systemd/coredump"

// MessageID is systemd's SD_MESSAGE_COREDUMP.
const MessageID = "fc2e22bc6ee647b6b90729ab34a250b1"

// RecordSuffix ends a record's file name; the rest of the name is the
// core's, without its compression suffix.
const RecordSuffix = ".json"

// CompressSuffix ends a stored core. gzip, because the standard library
// has no zstd, xz or lz4 and slinit takes no dependency for this.
const CompressSuffix = ".gz"

// maxRecordSize bounds a record read back. slinit-coredump bounds each
// field before escaping, and the escaping multiplies: Escape writes a
// byte as up to four, and JSON a control byte as six, so a crashing
// process with a command line and a working directory of control bytes
// produced a ~123 KiB record, which a 64 KiB bound left unreadable to
// slinit-coredumpctl (its crash missing from list and info). 1 MiB is
// well above that worst case and still bounds what is read.
const maxRecordSize = 1 << 20

// Record is one crash.
//
// The strings that come from the crashing process (Comm, Exe, Cmdline,
// Cgroup, Cwd, Root, Hostname) are stored through Escape, so a path
// that is not valid UTF-8 survives JSON unchanged; Unescape gives the
// bytes back.
type Record struct {
	MessageID string `json:"MESSAGE_ID"`
	Message   string `json:"MESSAGE"`

	PID        int    `json:"COREDUMP_PID"`
	UID        uint32 `json:"COREDUMP_UID"`
	GID        uint32 `json:"COREDUMP_GID"`
	Signal     int    `json:"COREDUMP_SIGNAL"`
	SignalName string `json:"COREDUMP_SIGNAL_NAME,omitempty"`
	Timestamp  uint64 `json:"COREDUMP_TIMESTAMP"` // µs since the epoch
	RLimit     uint64 `json:"COREDUMP_RLIMIT"`
	Hostname   string `json:"COREDUMP_HOSTNAME,omitempty"`
	Comm       string `json:"COREDUMP_COMM,omitempty"`
	Exe        string `json:"COREDUMP_EXE,omitempty"`
	Cmdline    string `json:"COREDUMP_CMDLINE,omitempty"`
	Cgroup     string `json:"COREDUMP_CGROUP,omitempty"`
	Cwd        string `json:"COREDUMP_CWD,omitempty"`
	Root       string `json:"COREDUMP_ROOT,omitempty"`
	BootID     string `json:"_BOOT_ID,omitempty"`

	// Filename is the stored core's path; empty when none was kept.
	Filename  string `json:"COREDUMP_FILENAME,omitempty"`
	Truncated bool   `json:"COREDUMP_TRUNCATED,omitempty"`
	// Size is the stored core's uncompressed size, slinit's own field:
	// coredumpctl decompresses no more than this.
	Size uint64 `json:"COREDUMP_SIZE,omitempty"`
	// NotStored says why no core was kept. slinit's own field: the
	// journal carries the same thing only in MESSAGE.
	NotStored string `json:"COREDUMP_NOT_STORED,omitempty"`
}

// Escape makes s valid UTF-8 without losing a byte: a backslash becomes
// \\ and each byte that is not part of valid UTF-8 becomes \xNN.
// Valid text without a backslash is unchanged.
func Escape(s string) string {
	if utf8.ValidString(s) && !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n <= 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r == '\\':
			b.WriteString(`\\`)
		default:
			b.WriteString(s[i : i+n])
		}
		i += max(n, 1)
	}
	return b.String()
}

// Unescape reverses Escape. A sequence Escape does not produce is kept
// as it is.
func Unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			if s[i+1] == '\\' {
				b.WriteByte('\\')
				i++
				continue
			}
			if s[i+1] == 'x' && i+3 < len(s) {
				if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
					b.WriteByte(byte(v))
					i += 3
					continue
				}
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// ReadRecord reads and decodes one record file.
func ReadRecord(path string) (*Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxRecordSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxRecordSize {
		return nil, fmt.Errorf("%s: record larger than %d bytes", path, maxRecordSize)
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &r, nil
}

// Decompress returns a reader of the uncompressed core behind f, chosen
// by the file name's suffix. An uncompressed core (Compress=no on a
// systemd machine) is read as it is; zstd, xz and lz4 cores, which a
// systemd machine writes, are refused with the tool that reads them.
func Decompress(name string, f io.Reader) (io.Reader, error) {
	switch {
	case strings.HasSuffix(name, CompressSuffix):
		return gzip.NewReader(f)
	case strings.HasSuffix(name, ".zst"):
		return nil, errors.New("zstd-compressed core: decompress it with zstd -d")
	case strings.HasSuffix(name, ".xz"):
		return nil, errors.New("xz-compressed core: decompress it with xz -d")
	case strings.HasSuffix(name, ".lz4"):
		return nil, errors.New("lz4-compressed core: decompress it with lz4 -d")
	}
	return f, nil
}
