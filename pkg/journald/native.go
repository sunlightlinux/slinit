package journald

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// The native protocol (systemd's JOURNAL_NATIVE_PROTOCOL.md). A datagram
// is entries separated by an empty line; an entry is fields, each one line
// NAME=value, or, for a value that may hold a newline,
//
//	NAME "\n" <length, 64 bits, little-endian> <value> "\n"
//
// An entry too large for a datagram comes in a file whose descriptor is
// sent with an empty one. What systemd takes is taken; its limits are far
// higher (768 MiB an entry, 32 MiB from an unprivileged sender), and what
// is over ours is cut or left out while systemd-journald drops the entry.
const (
	// nativeEntryMax is how much of one entry is kept, and
	// nativeEntryMaxUnpriv of one whose sender is not root: the rate limit
	// counts entries, not bytes, and what fills the journal pushes the
	// history of everybody else out.
	nativeEntryMax       = 256 << 10
	nativeEntryMaxUnpriv = 64 << 10
	// nativeFileMax is how much of a sent file is read.
	nativeFileMax       = 4 << 20
	nativeFileMaxUnpriv = 1 << 20
	// nativeNameMax is the length of a field name (journal_field_valid).
	nativeNameMax = 64
	// nativeIdentMax is how much of a SYSLOG_IDENTIFIER= is kept.
	nativeIdentMax = 1 << 10
	// nativeScanMax is how many fields of an entry are looked at
	// (ENTRY_FIELD_COUNT_MAX); journal.MaxFields are kept.
	nativeScanMax = 1024
)

type nativeField struct{ name, value []byte }

// nextNativeEntry reads the first entry of data and returns the rest. evt
// is nil when it has no field to keep. more says that data was cut at its
// end: a value that goes on past it is kept as far as it is there.
func nextNativeEntry(data []byte, more bool, max int) (evt *journal.Event, rest []byte) {
	var fields []nativeField
	for len(data) > 0 {
		line, after, ended := bytes.Cut(data, []byte{'\n'})
		if !ended && !more {
			data = nil // noise at the end
			break
		}
		if len(line) == 0 {
			data = after
			break
		}
		var f nativeField
		if line[0] == '.' || line[0] == '#' { // control commands, comments
			data = after
			continue
		}
		if name, value, ok := bytes.Cut(line, []byte{'='}); ok {
			f, data = nativeField{name, value}, after
		} else {
			if len(after) < 8 {
				data = nil
				break
			}
			n := binary.LittleEndian.Uint64(after)
			after = after[8:]
			switch {
			case n < uint64(len(after)) && after[n] == '\n':
				f, data = nativeField{line, after[:n]}, after[n+1:]
			case n >= uint64(len(after)) && more:
				f, data = nativeField{line, after}, nil
			default:
				data = nil
			}
			if f.name == nil {
				break
			}
		}
		if len(f.name) <= nativeNameMax && journal.IsValidFieldName(string(f.name)) && len(fields) < nativeScanMax {
			fields = append(fields, f)
		}
	}
	if len(fields) == 0 {
		return nil, data
	}
	return nativeEvent(fields, max), data
}

// nativeEvent makes the event of an entry's fields, of at most max bytes.
// A field given twice keeps its first value: the journal has one for each.
func nativeEvent(fields []nativeField, max int) *journal.Event {
	evt := &journal.Event{Prio: journal.PriorityInfo, Transport: journal.TransportNative}
	var haveMsg, havePrio, haveIdent bool
	for _, f := range fields {
		switch string(f.name) {
		case "MESSAGE":
			if !haveMsg {
				evt.Msg = cutText(f.value, max/4*3) // room for the others
				max -= len(evt.Msg)
				haveMsg = true
			}
		case "PRIORITY":
			if !havePrio && len(f.value) == 1 && f.value[0] >= '0' && f.value[0] <= '7' {
				evt.Prio = journal.Priority(f.value[0] - '0')
				havePrio = true
			}
		case "SYSLOG_IDENTIFIER":
			if !haveIdent {
				evt.SyslogIdentifier = cutText(f.value, nativeIdentMax)
				max -= len(evt.SyslogIdentifier)
				haveIdent = true
			}
		}
	}
	for _, f := range fields {
		name := string(f.name)
		if name == "MESSAGE" || name == "PRIORITY" || name == "SYSLOG_IDENTIFIER" || len(evt.Fields) >= journal.MaxFields {
			continue
		}
		if _, twice := evt.Fields[name]; twice || len(name)+1 >= max {
			continue
		}
		value := cutText(f.value, min(max-len(name)-1, journal.MaxFieldValueLen))
		if evt.Fields == nil {
			evt.Fields = make(map[string]string, min(len(fields), journal.MaxFields))
		}
		evt.Fields[name] = value
		max -= len(name) + 1 + len(value)
	}
	return evt
}

// NewNativeReceiver binds path as the native socket. It is inactive until
// Run.
func NewNativeReceiver(path string, c *Clients) (*Receiver, error) {
	if err := claimSocket("unixgram", path); err != nil {
		return nil, fmt.Errorf("journald: %w", err)
	}
	conn, err := bindDatagram(path)
	if err != nil {
		return nil, err
	}
	own, err := ownSocket(path)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("journald: %w", err)
	}
	r := newReceiver(path, conn)
	r.unlink = own.remove
	r.closeSink = func() error { return nil }
	r.handle = func(data, oob []byte, flags int) { c.handleNative(r, data, oob, flags) }
	return r, nil
}

// handleNative stores the entries of one datagram.
func (c *Clients) handleNative(r *Receiver, data, oob []byte, flags int) {
	defer journal.CloseSentFDs(oob, &r.closer)
	uc := scmUcred(oob)
	if uc == nil || !c.allow(uc.Uid) {
		return
	}
	maxEntry, maxFile := nativeEntryMaxUnpriv, nativeFileMaxUnpriv
	if uc.Uid == 0 {
		maxEntry, maxFile = nativeEntryMax, nativeFileMax
	}
	more := flags&unix.MSG_TRUNC != 0
	if len(data) == 0 {
		fds := sentFDs(oob)
		if len(fds) != 1 {
			c.dropped.Add(1)
			return
		}
		var err error
		if data, more, err = readSentFile(fds[0], maxFile); err != nil {
			c.dropped.Add(1)
			return
		}
	}
	var from *sender
	for first := true; len(data) > 0; {
		var evt *journal.Event
		evt, data = nextNativeEntry(data, more, maxEntry)
		if evt == nil {
			continue
		}
		if !first && !c.allow(uc.Uid) {
			return
		}
		first = false
		if from == nil {
			s := newSender(*uc, oob)
			from = &s
		}
		c.store(evt, from)
	}
}

// sentFDs are the descriptors that came with a message. CloseSentFDs
// closes them.
func sentFDs(oob []byte) (fds []int) {
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return nil
	}
	for i := range msgs {
		if msgs[i].Header.Level == unix.SOL_SOCKET && msgs[i].Header.Type == unix.SCM_RIGHTS {
			got, _ := unix.ParseUnixRights(&msgs[i])
			fds = append(fds, got...)
		}
	}
	return fds
}

// readSentFile reads the first max bytes of a file a client sent; more
// says there are others.
//
// The first call on the descriptor is one the kernel answers itself for
// any kind of file: F_GET_SEALS works on what lives in memory, a memfd or
// a file on tmpfs such as /dev/shm, which is what libsystemd sends. So a
// FIFO, a device, or a file on a FUSE or network file system, where a stat
// or a read takes as long as its server likes, goes no further. The bytes
// are copied, not mapped, so what the client does to the file meanwhile
// changes at most what the entry says, and no seal is asked for.
func readSentFile(fd, max int) (data []byte, more bool, err error) {
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_GET_SEALS, 0); err != nil {
		return nil, false, fmt.Errorf("no memfd or tmpfs file: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, false, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size <= 0 {
		return nil, false, fs.ErrInvalid
	}
	size := int(min(st.Size, int64(max)))
	data = make([]byte, size)
	n := 0
	for n < size {
		m, err := unix.Pread(fd, data[n:], int64(n))
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		if m == 0 {
			break // it was cut meanwhile
		}
		n += m
	}
	return data[:n], st.Size > int64(size), nil
}
