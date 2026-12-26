package journal

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// /dev/kmsg escapes a backslash and all that is not printable ASCII.
func TestKmsgUnescape(t *testing.T) {
	for in, want := range map[string]string{
		`usb 1-2: Product: Cam\xc3\xa9ra`:    "usb 1-2: Product: Caméra",
		`path C:\x5cx41 a\x0ab`:              "path C:\\x41 a\nb",
		`bad \xff\xfe bytes`:                 `bad \xff\xfe bytes`,
		`nul \x00 cut \x4 \xzz \x`:           `nul \x00 cut \x4 \xzz \x`,
		`plain`:                              "plain",
		`none of these: \n \t \u00e9 \x+1 .`: `none of these: \n \t \u00e9 \x+1 .`,
	} {
		if got := parseKmsgLine("6,1,1,-;" + in); got == nil || got.Msg != want {
			t.Errorf("%s: %+v, want %q", in, got, want)
		}
	}
	got := parseKmsgRecords("6,1,1,-;m\n SUBSYSTEM=caf\\xc3\\xa9\n")
	if len(got) != 1 || got[0].Fields["KERNEL_SUBSYSTEM"] != "café" {
		t.Errorf("dictionary: %+v", got)
	}
}

// What a process writes to /dev/kmsg has facility user, and names itself
// as in syslog. What the kernel says of a driver is left alone.
func TestKmsgOfAProcess(t *testing.T) {
	for _, c := range []struct{ in, ident, pid, msg string }{
		{"14,1,1,-;dracut: Mounted root", "dracut", "", "Mounted root"},
		{"30,1,1,-;udevd[312]: starting", "udevd", "312", "starting"},
		{"12,1,1,-;x[0]: y", "x", "", "y"},
		{"12,1,1,-;hello there", "", "", "hello there"},
		{"6,1,1,-;usb: port up", "", "", "usb: port up"},
	} {
		e := parseKmsgLine(c.in)
		if e == nil || e.SyslogIdentifier != c.ident || e.Fields[SyslogPIDField] != c.pid || e.Msg != c.msg ||
			e.Unit != "kernel" || e.Transport != TransportKernel {
			t.Errorf("%s: %+v", c.in, e)
		}
	}
	if _, ok := FacilityFields(3)[SyslogPIDField]; ok {
		t.Error("the shared fields of a facility were written to")
	}
}

func TestKmsgMissed(t *testing.T) {
	r := &KmsgReader{}
	for _, c := range []struct {
		chunk string
		want  uint64
	}{
		{"6,500,1,-;first read, long after the boot", 0},
		{"6,501,2,-;a\n SUBSYSTEM=pci\n6,502,3,-;b", 0},
		{"6,510,4,-;c", 7},
		{"noise", 0},
		{"6,511,5,-;d\n6,513,6,-;e", 1},
		{"6,514,6,-;f", 0},
	} {
		if n := r.missed(c.chunk); n != c.want {
			t.Errorf("%q: %d missed, want %d", c.chunk, n, c.want)
		}
	}
	if e := kmsgMissedEvent(7); e.Msg != "Missed 7 kernel messages" || e.Fields["MESSAGE_ID"] != messageJournalMissed {
		t.Errorf("%+v", e)
	}
}

// The pid in the text is kept when it is not the sender's.
func TestSyslogPIDOfAnother(t *testing.T) {
	msg := []byte("<30>Dec 26 21:44:00 relay[77]: hi")
	if e := parseSyslog(msg, 77); e.Fields[SyslogPIDField] != "" || e.Msg != "hi" || e.SyslogIdentifier != "relay" {
		t.Errorf("own pid: %+v", e)
	}
	e := parseSyslog(msg, 5)
	if e.Fields[SyslogPIDField] != "77" || e.Fields["SYSLOG_FACILITY"] != "3" {
		t.Errorf("another's pid: %+v", e)
	}
	if e := parseSyslog([]byte("a[-3]: b"), 5); e.Fields[SyslogPIDField] != "" || e.SyslogIdentifier != "a" {
		t.Errorf("no pid: %+v", e)
	}
}

func FuzzKmsgRecords(f *testing.F) {
	f.Add("6,339,5140900,-;ccp 0000:04:00.2: tee \\xc3\\xa9\n SUBSYSTEM=pci\n DEVICE=+pci:0000:04:00.2\n")
	f.Add("14,18446744073709551615,1,c;a[1]: b\n4294967295,1,1;x\n;\n")
	f.Fuzz(func(t *testing.T, chunk string) {
		headers := 0
		for line := range strings.SplitSeq(chunk, "\n") {
			if line != "" && line[0] != ' ' && line[0] != '\t' {
				headers++
			}
		}
		evts := parseKmsgRecords(chunk)
		if len(evts) > headers {
			t.Fatalf("%d events of %d header lines", len(evts), headers)
		}
		for _, e := range evts {
			if len(e.Msg) > len(chunk) || e.Transport != TransportKernel {
				t.Fatalf("%+v", e)
			}
			if utf8.ValidString(chunk) && !utf8.ValidString(e.Msg) {
				t.Fatalf("no UTF-8 any more: %q", e.Msg)
			}
			e.Ts = 1
			if err := e.Validate(); err != nil {
				t.Fatalf("%+v: %v", e, err)
			}
		}
		(&KmsgReader{}).missed(chunk)
	})
}

// Records the kernel overwrote before they were read are told of, before
// the first one after them.
func TestKmsgReaderTellsOfMissedRecords(t *testing.T) {
	InitIDs("testhost")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	buf := NewEventBuffer(16)
	kr := &KmsgReader{emitter: NewEmitter(buf, ""), file: r, stop: make(chan struct{}), done: make(chan struct{})}
	go kr.Run(context.Background())
	defer kr.Stop()
	for i, rec := range []string{"6,5,1,-;one\n", "6,9,2,-;two\n"} {
		if _, err := w.WriteString(rec); err != nil {
			t.Fatal(err)
		}
		want := []int{1, 3}[i]
		for deadline := time.Now().Add(10 * time.Second); buf.Len() < want && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
	}
	var got []string
	evts, _ := buf.Snapshot()
	for _, e := range evts {
		got = append(got, e.Msg)
	}
	if s := strings.Join(got, "|"); s != "one|Missed 3 kernel messages|two" {
		t.Errorf("%q", s)
	}
}
