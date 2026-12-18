package journal

import (
	"context"
	"io"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestParseKmsgLine(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		wantMsg string
		wantPri Priority
		wantTr  Transport
		wantNil bool
	}{
		{
			name:    "typical kernel err",
			in:      "3,42,1234567,-;kernel error message",
			wantMsg: "kernel error message",
			wantPri: PriorityError,
			wantTr:  TransportKernel,
		},
		{
			name:    "kern info with facility bits (fac=0<<3 | sev=6)",
			in:      "6,100,9999999,-;random info from kernel",
			wantMsg: "random info from kernel",
			wantPri: PriorityInfo,
			wantTr:  TransportKernel,
		},
		{
			name:    "high PRI with facility encoded (fac=3<<3 | sev=4 = 28)",
			in:      "28,5,1000000,-;daemon warning via kernel",
			wantMsg: "daemon warning via kernel",
			wantPri: PriorityWarning,
			wantTr:  TransportKernel,
		},
		{
			name:    "message with embedded semicolons",
			in:      "6,1,1,-;msg with ; in body; keeps rest",
			wantMsg: "msg with ; in body; keeps rest",
			wantPri: PriorityInfo,
			wantTr:  TransportKernel,
		},
		{
			name:    "empty message OK",
			in:      "6,1,1,-;",
			wantMsg: "",
			wantPri: PriorityInfo,
			wantTr:  TransportKernel,
		},
		// Failure cases — return nil.
		{name: "no semicolon", in: "6,1,1,-no-body", wantNil: true},
		{name: "dictionary line (space)", in: " SUBSYSTEM=pci", wantNil: true},
		{name: "dictionary line (tab)", in: "\tDEVICE=+pci:0000:04:00.0", wantNil: true},
		{name: "empty line", in: "", wantNil: true},
		{name: "too few header fields", in: "6,1;msg", wantNil: true},
		{name: "non-numeric priority", in: "abc,1,1,-;msg", wantNil: true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := parseKmsgLine(c.in)
			if c.wantNil {
				if got != nil {
					t.Errorf("expected nil, got %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("expected event, got nil")
			}
			if got.Msg != c.wantMsg {
				t.Errorf("msg: got %q, want %q", got.Msg, c.wantMsg)
			}
			if got.Prio != c.wantPri {
				t.Errorf("prio: got %v, want %v", got.Prio, c.wantPri)
			}
			if got.Transport != c.wantTr {
				t.Errorf("transport: got %v, want %v", got.Transport, c.wantTr)
			}
			// Every kernel event must self-identify as unit "kernel"
			// so short-format renderers don't fall through to
			// "unknown" and slinit-journalctl -u kernel filters cleanly.
			if got.Unit != "kernel" {
				t.Errorf("unit: got %q, want \"kernel\"", got.Unit)
			}
		})
	}
}

// TestEmitKernelTransportSkipsPID verifies the stampTrusted special
// case for kernel-origin events: no userspace PID/UID/GID leaks onto
// them (they didn't come from a userspace process), while boot ID /
// machine ID / hostname stay populated (per-boot metadata is still
// meaningful for the reader).
func TestEmitKernelTransportSkipsPID(t *testing.T) {
	InitIDs("testhost")
	buf := NewEventBuffer(4)
	e := NewEmitter(buf, "/dev/null-nope")
	defer e.Close()

	evt := &Event{
		Msg:       "fake kernel message",
		Prio:      PriorityWarning,
		Transport: TransportKernel,
		Unit:      "kernel",
	}
	_ = e.Emit(evt)

	if evt.Pid != 0 {
		t.Errorf("kernel event should have _pid=0, got %d", evt.Pid)
	}
	if evt.Uid != 0 {
		t.Errorf("kernel event should have _uid=0, got %d", evt.Uid)
	}
	if evt.Gid != 0 {
		t.Errorf("kernel event should have _gid=0, got %d", evt.Gid)
	}
	// Per-boot/host metadata still stamped.
	if evt.BootID == "" {
		t.Error("kernel event should still carry _boot_id")
	}
	if evt.MachineID == "" {
		t.Error("kernel event should still carry _machine_id")
	}
	if evt.Hostname == "" {
		t.Error("kernel event should still carry _hostname")
	}
}

// TestEmitDriverTransportStampsPID is the flip side: a non-kernel
// event (driver, stdout, native) MUST get the emitting process's
// PID stamped so operators can trace the source.
func TestEmitDriverTransportStampsPID(t *testing.T) {
	InitIDs("testhost")
	buf := NewEventBuffer(4)
	e := NewEmitter(buf, "/dev/null-nope")
	defer e.Close()

	evt := &Event{Msg: "regular event"}
	_ = e.Emit(evt)

	if evt.Pid == 0 {
		t.Error("non-kernel event should have _pid stamped, got 0")
	}
	if evt.Transport != TransportDriver {
		t.Errorf("empty transport should default to driver, got %q", evt.Transport)
	}
}

// Stop must return while Run is parked in a read with nothing to read.
// Go's netpoller turns the nonblocking read into a wait, so Stop used to
// wait for Run for ever: slinit hung on exit until the kernel logged
// something. A pipe parks the same way /dev/kmsg does.
func TestKmsgReaderStopWhileIdle(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	// No r.Fd(): it would switch the pipe to blocking mode and out of
	// the netpoller, which is the case this test is about.
	kr := &KmsgReader{
		emitter: NewEmitter(NewEventBuffer(16), ""),
		file:    r,
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	go kr.Run(context.Background())
	time.Sleep(50 * time.Millisecond) // let Run park in the read
	stopped := make(chan struct{})
	go func() { kr.Stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not return while the reader was idle")
	}
	kr.Stop() // idempotent
}

// A read of /dev/kmsg fails with EPIPE when the kernel overwrote records
// the reader had not reached yet; the following read goes on with the
// oldest one left. Run treated it as fatal and stopped collecting
// kernel messages for the rest of the boot.
func TestKmsgReadErrorEPIPEIsRetried(t *testing.T) {
	err := &os.PathError{Op: "read", Path: KmsgPath, Err: unix.EPIPE}
	if !kmsgRetryable(err) {
		t.Errorf("kmsgRetryable(%v) = false; the reader would stop for good", err)
	}
	for _, e := range []error{unix.EAGAIN, io.EOF} {
		if !kmsgRetryable(&os.PathError{Op: "read", Path: KmsgPath, Err: e}) {
			t.Errorf("kmsgRetryable(%v) = false", e)
		}
	}
	for _, e := range []error{unix.EIO, unix.EBADF, os.ErrClosed} {
		if kmsgRetryable(&os.PathError{Op: "read", Path: KmsgPath, Err: e}) {
			t.Errorf("kmsgRetryable(%v) = true; Run would spin on it", e)
		}
	}
}

// A /dev/kmsg record is a message and, under it, the dictionary the
// driver attached: lines that start with a space. They used to be
// emitted as messages of their own ("kernel: SUBSYSTEM=pci"), 986 of
// the 2132 kernel lines of one laptop boot.
func TestParseKmsgRecordsAttachesDictionary(t *testing.T) {
	old := kmsgClocks // no kernel-timestamp fields: that is kmsg_source_test.go's
	kmsgClocks = func() (int64, int64, bool) { return 0, 0, false }
	defer func() { kmsgClocks = old }()
	got := parseKmsgRecords("6,339,5140900,-;ccp 0000:04:00.2: tee enabled\n" +
		" SUBSYSTEM=pci\n" +
		" DEVICE=+pci:0000:04:00.2\n" +
		" OTHER=dropped\n" +
		"4,340,5140901,-;plain message\n" +
		" not a pair")
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(got), got)
	}
	if got[0].Msg != "ccp 0000:04:00.2: tee enabled" {
		t.Errorf("msg = %q", got[0].Msg)
	}
	want := map[string]string{"KERNEL_SUBSYSTEM": "pci", "KERNEL_DEVICE": "+pci:0000:04:00.2", "SYSLOG_FACILITY": "0"}
	if len(got[0].Fields) != len(want) {
		t.Errorf("fields = %v, want %v", got[0].Fields, want)
	}
	for k, v := range want {
		if got[0].Fields[k] != v {
			t.Errorf("field %s = %q, want %q", k, got[0].Fields[k], v)
		}
	}
	// The facility is all a record without a dictionary carries, and
	// the map it is in is every kern message's: the dictionary of the
	// first record must not have gone into it.
	if got[1].Msg != "plain message" || got[1].Prio != PriorityWarning ||
		len(got[1].Fields) != 1 || got[1].Fields["SYSLOG_FACILITY"] != "0" {
		t.Errorf("second event = %+v", got[1])
	}
	if shared := FacilityFields(0); len(shared) != 1 {
		t.Errorf("the dictionary was written into the shared facility map: %v", shared)
	}
	for _, e := range got {
		e.Now()
		if err := e.Validate(); err != nil {
			t.Errorf("event does not validate: %v", err)
		}
	}
	// Dictionary lines with no record above them are not messages.
	if got := parseKmsgRecords(" SUBSYSTEM=pci\n DEVICE=+pci:0000:00:14.0"); len(got) != 0 {
		t.Errorf("orphan dictionary lines became %d events", len(got))
	}
}

// The reader must emit a record as it arrives, dictionary and all, and
// not wait for the next one: one read of /dev/kmsg is one record.
func TestKmsgReaderEmitsRecordWithDictionary(t *testing.T) {
	InitIDs("testhost")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	buf := NewEventBuffer(16)
	kr := &KmsgReader{
		emitter: NewEmitter(buf, ""),
		file:    r,
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	go kr.Run(context.Background())
	defer kr.Stop()
	if _, err := w.WriteString("6,1,1,-;usb 1-3: new device\n SUBSYSTEM=usb\n DEVICE=c189:1\n"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for buf.Len() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	evts, _ := buf.Snapshot()
	if len(evts) != 1 {
		t.Fatalf("got %d events, want 1: %+v", len(evts), evts)
	}
	if evts[0].Msg != "usb 1-3: new device" || evts[0].Fields["KERNEL_SUBSYSTEM"] != "usb" || evts[0].Fields["KERNEL_DEVICE"] != "c189:1" {
		t.Errorf("event = %+v", evts[0])
	}
}

// A record of /dev/kmsg may be followed by its dictionary: lines that
// start with a space and hold KEY=VALUE pairs (SUBSYSTEM=, DEVICE=),
// which the kernel attaches to every dev_printk() message. They are not
// message text (newlines in a message are escaped as \x0a, so a record
// never continues on a second line); each became a kernel journal entry
// of its own, "SUBSYSTEM=usb" and "DEVICE=c189:1" after every device
// message.
func TestKmsgReaderDictionaryIsNotAnEntry(t *testing.T) {
	InitIDs("testhost")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	buf := NewEventBuffer(16)
	kr := &KmsgReader{
		emitter: NewEmitter(buf, "/dev/null-nope"),
		file:    r,
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	go kr.Run(context.Background())
	defer kr.Stop()
	if _, err := io.WriteString(w,
		"6,1001,5000000,-;usb 1-1: new high-speed USB device number 2\n"+
			" SUBSYSTEM=usb\n"+
			" DEVICE=c189:1\n"+
			"6,1002,5000100,-;next message\n"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	deadline := time.Now().Add(2 * time.Second)
	for buf.Len() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // anything else that was coming
	evs, _ := buf.Snapshot()
	var msgs []string
	for _, e := range evs {
		msgs = append(msgs, e.Msg)
	}
	want := []string{"usb 1-1: new high-speed USB device number 2", "next message"}
	if len(msgs) != len(want) || msgs[0] != want[0] || msgs[1] != want[1] {
		t.Fatalf("entries = %q, want %q", msgs, want)
	}
	// The dictionary is the first record's fields, and only its.
	if evs[0].Fields["KERNEL_SUBSYSTEM"] != "usb" || evs[0].Fields["KERNEL_DEVICE"] != "c189:1" {
		t.Errorf("first entry's fields = %v, want the dictionary", evs[0].Fields)
	}
	if _, has := evs[1].Fields["KERNEL_SUBSYSTEM"]; has {
		t.Errorf("second entry's fields = %v, want none of the first's dictionary", evs[1].Fields)
	}
}
