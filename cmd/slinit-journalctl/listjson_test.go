package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

type listedBoot struct {
	Index int    `json:"index"`
	ID    string `json:"boot_id"`
	First int64  `json:"first_entry"`
	Last  int64  `json:"last_entry"`
}

// --list-boots -o json prints what journalctl's does; -o was ignored.
func TestListBootsJSON(t *testing.T) {
	files := writeTwoBootJournal(t, "binary")
	for _, args := range [][]string{{"-o", "json"}, {"-o", "json-pretty"}, {"-o", "json", "-n", "1"}} {
		opts, err := parseArgs(append([]string{"--list-boots"}, args...))
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := runFromFiles(files, opts, &out); err != nil {
			t.Fatal(err)
		}
		var got []listedBoot
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out.String())
		}
		want := []listedBoot{{Index: -1, ID: testBoot1}, {Index: 0, ID: testBoot2}}
		if len(args) > 2 {
			want = want[1:]
		}
		if len(got) != len(want) {
			t.Fatalf("%v: %+v", args, got)
		}
		for i, w := range want {
			// Five entries a minute apart, in microseconds.
			if g := got[i]; g.Index != w.Index || g.ID != w.ID || g.Last-g.First != 4*60*1e6 || g.First < 1e15 || g.First > 1e17 {
				t.Errorf("%v row %d: %+v, want %+v", args, i, g, w)
			}
		}
	}
	var out bytes.Buffer
	if err := printIDsJSON(&out, fmtJSON, "invocation_id", nil); err != nil || strings.TrimSpace(out.String()) != "[]" {
		t.Errorf("no rows: %q, %v", out.String(), err)
	}
}

// The export's __CURSOR is one that --cursor takes.
func TestExportCursor(t *testing.T) {
	e := mkEvent()
	var out bytes.Buffer
	if err := render(&out, fmtExport, e, renderOpts{}); err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(out.String(), "\n")
	cur, ok := strings.CutPrefix(first, "__CURSOR=")
	if !ok {
		t.Fatalf("first line %q", first)
	}
	if ts, boot, err := parseCursor(cur); err != nil || ts != e.Ts || boot != e.BootID {
		t.Errorf("cursor %q: %d %q %v, want %d %q", cur, ts, boot, err, e.Ts, e.BootID)
	}
}

func TestNoFullCutsBetweenCharacters(t *testing.T) {
	ro := renderOpts{noFull: true}
	for pad := range 4 {
		msg := strings.Repeat("a", pad) + strings.Repeat("€", 200)
		got := ro.truncateMsg(msg)
		if !utf8.ValidString(got) || !strings.HasSuffix(got, "...") || len(got) > 256 || len(got) < 253 {
			t.Errorf("pad %d: %d bytes, %q", pad, len(got), got[len(got)-8:])
		}
	}
	if got := ro.truncateMsg(strings.Repeat("\x80", 300)); len(got) != 253 {
		t.Errorf("no character at all: %d bytes", len(got))
	}
}
