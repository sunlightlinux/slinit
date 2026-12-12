package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"sort"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// --output-fields restricts the JSON modes too, as slinit-journalctl(8)
// and journalctl(1) say; the JSON renderers ignored it and printed every
// field. The timestamps and the boot ID stay, as journalctl keeps
// __REALTIME_TIMESTAMP, __MONOTONIC_TIMESTAMP and _BOOT_ID.
func TestOutputFieldsRestrictJSON(t *testing.T) {
	e := &journal.Event{
		Ts: 1, Mts: 2, Msg: "hello", Prio: 3, Unit: "sshd", SyslogIdentifier: "sshd",
		Transport: journal.TransportSyslog, Pid: 42, Uid: 1000, Gid: 1000,
		Comm: "sshd", Exe: "/usr/sbin/sshd", Cmdline: "sshd -D", Hostname: "h",
		BootID: "b", MachineID: "m", Fields: map[string]string{"CODE_FILE": "a.c", "CODE_LINE": "7"},
	}
	opts, err := parseArgs([]string{"--output-fields=MESSAGE,_PID,CODE_LINE"})
	if err != nil {
		t.Fatal(err)
	}
	ro := buildRenderOpts(opts)
	for _, f := range []outputFormat{fmtJSON, fmtJSONPretty, fmtJSONSeq, fmtJSONSSE} {
		var buf bytes.Buffer
		if err := render(&buf, f, e, ro); err != nil {
			t.Fatal(err)
		}
		b := bytes.TrimPrefix(buf.Bytes(), []byte{0x1e})
		b = bytes.TrimPrefix(b, []byte("data: "))
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("%s: %v in %q", f, err, buf.String())
		}
		var keys []string
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		want := []string{"_boot_id", "_pid", "fields", "msg", "mts", "ts"}
		if !reflect.DeepEqual(keys, want) {
			t.Errorf("%s: keys %q, want %q", f, keys, want)
		}
		if fields, _ := m["fields"].(map[string]any); len(fields) != 1 || fields["CODE_LINE"] != "7" {
			t.Errorf("%s: fields %v, want CODE_LINE only", f, m["fields"])
		}
	}
	// The event itself is not changed: other renderers see it whole.
	if e.Comm != "sshd" || len(e.Fields) != 2 {
		t.Errorf("render changed the event: %+v", e)
	}
}
