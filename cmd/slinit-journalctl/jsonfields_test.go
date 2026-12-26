package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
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
		want := []string{"__CURSOR", "_boot_id", "_pid", "fields", "msg", "mts", "ts"}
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

// A zero that says something is printed: the emergency priority, and the
// user and group ID of root. What an entry does not have is not.
func TestJSONKeepsZeroes(t *testing.T) {
	all := buildRenderOpts(options{})
	only := func(f string) renderOpts {
		return buildRenderOpts(options{outputFields: strings.Split(f, ",")})
	}
	root := &journal.Event{Ts: 1, Msg: "m", Pid: 7}
	for _, c := range []struct {
		name string
		ro   renderOpts
		e    *journal.Event
		want string
	}{
		{"root", all, root, `{"__CURSOR":"s=1;b=","ts":1,"mts":0,"msg":"m","prio":0,"_pid":7,"_uid":0,"_gid":0}`},
		{"user", all, &journal.Event{Ts: 1, Prio: 6, Pid: 7, Uid: 1000, Gid: 100}, `{"__CURSOR":"s=1;b=","ts":1,"mts":0,"prio":6,"_pid":7,"_uid":1000,"_gid":100}`},
		{"no process", all, &journal.Event{Ts: 1, Prio: 6}, `{"__CURSOR":"s=1;b=","ts":1,"mts":0,"prio":6}`},
		{"one field", only("MESSAGE"), root, `{"__CURSOR":"s=1;b=","ts":1,"mts":0,"msg":"m"}`},
		{"the ID alone", only("_UID"), root, `{"__CURSOR":"s=1;b=","ts":1,"mts":0,"_uid":0}`},
		{"the group and priority", only("_GID,PRIORITY"), root, `{"__CURSOR":"s=1;b=","ts":1,"mts":0,"prio":0,"_gid":0}`},
	} {
		for format, frame := range map[outputFormat]string{
			fmtJSON: "%s\n", fmtJSONSSE: "data: %s\n\n", fmtJSONSeq: "\x1e%s\n", fmtJSONPretty: "",
		} {
			var out, compact bytes.Buffer
			if err := render(&out, format, c.e, c.ro); err != nil {
				t.Fatal(err)
			}
			got, want := out.String(), fmt.Sprintf(frame, c.want)
			if format == fmtJSONPretty {
				if err := json.Compact(&compact, out.Bytes()); err != nil {
					t.Fatal(err)
				}
				got, want = strings.TrimSpace(compact.String()), c.want
			}
			if got != want {
				t.Errorf("%s, %s:\n got %q\nwant %q", c.name, format, got, want)
			}
		}
	}
}

// jsonEvent lists journal.Event's fields by hand: a new one must be added.
func TestJSONEventHasEveryField(t *testing.T) {
	tags := func(v any) (out []string) {
		for _, f := range reflect.VisibleFields(reflect.TypeOf(v)) {
			out = append(out, f.Tag.Get("json"))
		}
		return
	}
	if got, want := tags(jsonEvent{}), append([]string{"__CURSOR"}, tags(journal.Event{})...); !slices.Equal(got, want) {
		t.Errorf("jsonEvent has %q, journal.Event %q", got, want)
	}
	e := &journal.Event{}
	v := reflect.ValueOf(e).Elem()
	for i := range v.NumField() {
		switch f := v.Field(i); f.Kind() {
		case reflect.String:
			f.SetString("x")
		case reflect.Map:
			f.Set(reflect.ValueOf(map[string]string{"A": "b"}))
		default:
			f.SetInt(int64(i + 1))
		}
	}
	want, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	want = append([]byte(`{"__CURSOR":"`+formatCursor(refOf(e))+`",`), want[1:]...)
	var out bytes.Buffer
	if err := render(&out, fmtJSON, e, buildRenderOpts(options{})); err != nil || strings.TrimSpace(out.String()) != string(want) {
		t.Errorf("%v, got %s, want %s", err, out.String(), want)
	}
}
