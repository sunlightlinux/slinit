// Regression tests derived from the systemd bug list on nosystemd.org.
//
// Each case names the upstream issue it mirrors and asserts slinit does
// NOT have the equivalent defect. These are not tests of systemd — they
// pin a slinit behaviour that happens to be the thing systemd got
// wrong, so the contrast stays documented and a future refactor cannot
// quietly reintroduce the same class of bug.
package journal

import (
	"path/filepath"
	"strings"
	"testing"
)

// systemd#4863: journald dropped every byte after a NUL in a log line,
// so a single stray \0 silently truncated the record.
// https://github.com/systemd/systemd/issues/4863
//
// slinit keeps the whole line. Note that log-line sanitisation
// (log-sanitize / svlogd -r) is OPT-IN in slinit, so by default a NUL
// travels through the pipeline untouched — this test pins that it
// travels *whole*, which is the property that matters.
func TestNoTruncationAtNUL_systemd4863(t *testing.T) {
	const before = "visible-before"
	const after = "MUST-SURVIVE-after-the-nul"
	msg := before + "\x00" + after

	evt := &Event{Msg: msg, Prio: PriorityInfo}
	line, err := evt.MarshalJSONL()
	if err != nil {
		t.Fatalf("MarshalJSONL: %v", err)
	}

	// The serialised form must not end the message at the NUL.
	if !strings.Contains(string(line), after) {
		t.Errorf("serialised event lost everything after the NUL:\n%s", line)
	}

	got, err := UnmarshalEvent(line)
	if err != nil {
		t.Fatalf("UnmarshalEvent: %v", err)
	}
	if got.Msg != msg {
		t.Errorf("round-trip changed the message:\n got %q\nwant %q", got.Msg, msg)
	}
	if !strings.Contains(got.Msg, after) {
		t.Errorf("round-trip dropped the tail after the NUL: %q", got.Msg)
	}
}

// Same defect class, reached through the fields map rather than the
// message: a NUL in a user-supplied field value must not truncate the
// value or corrupt the surrounding record.
func TestNoTruncationAtNULInFields_systemd4863(t *testing.T) {
	evt := &Event{
		Msg:    "carrier",
		Fields: map[string]string{"PAYLOAD": "head\x00tail"},
	}
	line, err := evt.MarshalJSONL()
	if err != nil {
		t.Fatalf("MarshalJSONL: %v", err)
	}
	got, err := UnmarshalEvent(line)
	if err != nil {
		t.Fatalf("UnmarshalEvent: %v", err)
	}
	if got.Fields["PAYLOAD"] != "head\x00tail" {
		t.Errorf("field value mangled: %q", got.Fields["PAYLOAD"])
	}
	if got.Msg != "carrier" {
		t.Errorf("neighbouring field corrupted: Msg = %q", got.Msg)
	}
}

// CVE-2018-16864 / CVE-2018-16865: journald could be driven off its
// stack by an attacker-controlled very long log line (alloca of an
// unbounded length). slinit cuts a message to MaxMessageLen before it
// keeps or sends it, and what it writes for one event stays within
// MaxEventSize, whatever the line's length.
func TestOversizedLineIsBounded_CVE_2018_16864(t *testing.T) {
	initIDsForStallTest(t)
	for _, c := range []string{"A", "\x01"} { // as is, and six bytes in JSON
		ring := NewEventBuffer(MinBufferCap)
		e := NewEmitter(ring, filepath.Join(t.TempDir(), "none"))
		_ = e.Emit(&Event{Msg: strings.Repeat(c, MaxEventSize*2)})
		evs, _ := ring.Snapshot()
		if len(evs) != 1 {
			t.Fatalf("%q: %d events, want 1", c, len(evs))
		}
		if n := len(evs[0].Msg); n == 0 || n > MaxMessageLen {
			t.Errorf("%q: %d bytes kept, want at most %d", c, n, MaxMessageLen)
		}
		if line, err := evs[0].MarshalJSONL(); err != nil || len(line) > MaxEventSize {
			t.Errorf("%q: %d bytes encoded (%v), want at most %d", c, len(line), err, MaxEventSize)
		}
	}
}
