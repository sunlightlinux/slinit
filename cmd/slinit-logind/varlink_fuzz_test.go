package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

// FuzzVarlinkCall feeds what any local user can send down the socket. The
// messages are those between the NULs, however the stream is cut into reads;
// one that is too long is refused, not cut. A call that is taken reads the
// same when it is written out again, and is refused with a member that is not
// a call's.
func FuzzVarlinkCall(f *testing.F) {
	for _, s := range []string{
		`{"method":"io.systemd.Login.CreateSession","parameters":{"UID":1000,"PID":{"pid":42,"pidfdId":7,"bootId":"01234567-89ab-cdef-0123-456789abcdef"},` +
			`"Type":"tty","Class":"user_early","Service":"sshd","TTY":"tty1","VTNr":1,"RemoteHost":"h","ExtraDeviceAccess":["input"]}}` + "\x00",
		`{"method":"io.systemd.Login.CreateSession","parameters":{"UID":0,"PID":null,"Type":"x11","Class":"greeter","Remote":true}}` + "\x00",
		`{"method":"io.systemd.Login.ListSessions","more":true}` + "\x00" + `{"method":"org.varlink.service.GetInfo","oneway":true}` + "\x00",
		`{"method":"a","method":"b","parameters":null}` + "\x00{",
		"\x00\x00", `[[[[[[[[[[[[[[[[[[`, "{\"method\":\"\\u0000\"}\x00",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, stream []byte) {
		const max = 700
		for name, r := range map[string]io.Reader{"whole": bytes.NewReader(stream), "bytewise": iotest.OneByteReader(bytes.NewReader(stream))} {
			br, rest := bufio.NewReaderSize(r, 16), stream
			for {
				want, after, whole := bytes.Cut(rest, []byte{0})
				msg, err := readVarlinkMessage(br, max)
				switch {
				case len(want) > max:
					if !errors.Is(err, errVarlinkTooLarge) && (whole || err != io.ErrUnexpectedEOF) {
						t.Fatalf("%s: %d bytes, of %d at most: %v", name, len(want), max, err)
					}
				case !whole:
					if err == nil || len(want) == 0 && err != io.EOF {
						t.Fatalf("%s: the stream ends in %q: got %q, %v", name, want, msg, err)
					}
				case err != nil || !bytes.Equal(msg, want):
					t.Fatalf("%s: got %q, %v, want %q", name, msg, err, want)
				}
				if err != nil {
					break
				}
				rest = after
				if name == "whole" {
					checkVarlinkCall(t, msg)
				}
			}
		}
	})
}

func checkVarlinkCall(t *testing.T, msg []byte) {
	c, err := parseVarlinkCall(msg)
	if err != nil {
		return
	}
	if !json.Valid(msg) {
		t.Fatalf("taken, and no JSON: %q", msg)
	}
	if c.Method == "" || c.Oneway && c.More || c.Oneway && c.Upgrade || c.More && c.Upgrade {
		t.Fatalf("%q taken as %+v", msg, c)
	}
	write := func(more map[string]any) []byte {
		m := map[string]any{"method": c.Method, "oneway": c.Oneway, "more": c.More, "upgrade": c.Upgrade}
		if c.Params != nil {
			m["parameters"] = c.Params
		}
		for k, v := range more {
			m[k] = v
		}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	again, err := parseVarlinkCall(write(nil))
	if err != nil || again.Method != c.Method || again.Oneway != c.Oneway || again.More != c.More ||
		again.Upgrade != c.Upgrade || len(again.Params) != len(c.Params) {
		// The flags left out before may be one value too many now.
		if err == nil || !strings.HasPrefix(err.Error(), "more than") {
			t.Fatalf("%q: %+v, written out and read again %+v, %v", msg, c, again, err)
		}
	}
	if _, err := parseVarlinkCall(write(map[string]any{"x": 1})); err == nil {
		t.Fatalf("%q taken with an unknown member", msg)
	}

	p, verr := parseCreateParams(c.Params)
	if verr != nil {
		return
	}
	for _, k := range []string{"UID", "Type", "Class"} {
		if v, ok := c.Params[k]; !ok || isJSONNull(v) {
			t.Fatalf("%q: a session with no %s", msg, k)
		}
	}
	if !sessionTypes[p.req.Type] || !sessionClasses[p.req.Class] || len(p.req.ExtraDeviceAccess) > maxExtraDevices {
		t.Fatalf("%q taken as %+v", msg, p)
	}
	for _, s := range []string{p.req.Service, p.req.Desktop, p.req.Seat, p.req.TTY, p.req.Display, p.req.RemoteUser, p.req.RemoteHost} {
		if strings.IndexByte(s, 0) >= 0 {
			t.Fatalf("%q: NUL in %q", msg, s)
		}
	}
	if q, verr := parseCreateParams(c.Params); verr != nil || !reflect.DeepEqual(p, q) {
		t.Fatalf("%q: read twice, %+v and %+v, %v", msg, p, q, verr)
	}
}
