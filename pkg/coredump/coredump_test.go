package coredump

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecordRoundTrip(t *testing.T) {
	in := Record{MessageID: MessageID, PID: 7, UID: 1000, Signal: 11, Timestamp: 1, Comm: "x",
		Filename: "/c.gz", Truncated: true}
	b, _ := json.Marshal(in)
	// The keys are systemd's journal field names.
	for _, k := range []string{`"COREDUMP_PID":7`, `"COREDUMP_FILENAME":"/c.gz"`, `"MESSAGE_ID":"` + MessageID} {
		if !bytes.Contains(b, []byte(k)) {
			t.Errorf("%s lacks %s", b, k)
		}
	}
	p := filepath.Join(t.TempDir(), "r.json")
	os.WriteFile(p, b, 0o600)
	out, err := ReadRecord(p)
	if err != nil || *out != in {
		t.Fatalf("got %+v, %v", out, err)
	}

	os.WriteFile(p, bytes.Repeat([]byte(" "), maxRecordSize+1), 0o600)
	if _, err := ReadRecord(p); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Fatalf("oversized record: %v", err)
	}
}

func TestDecompress(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("core"))
	zw.Close()
	r, err := Decompress("core.x.gz", &gz)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(r); string(b) != "core" {
		t.Fatalf("got %q", b)
	}
	r, err = Decompress("core.x", strings.NewReader("raw"))
	if b, _ := io.ReadAll(r); err != nil || string(b) != "raw" {
		t.Fatalf("uncompressed: %q %v", b, err)
	}
	for _, n := range []string{"core.x.zst", "core.x.xz", "core.x.lz4"} {
		if _, err := Decompress(n, strings.NewReader("")); err == nil {
			t.Errorf("%s accepted", n)
		}
	}
}

func TestEscapeRoundTrip(t *testing.T) {
	for in, want := range map[string]string{
		"/usr/bin/cat":   "/usr/bin/cat",
		"/opt/\xff/x":    `/opt/\xff/x`,
		`C:\dir`:         `C:\\dir`,
		`\x41`:           `\\x41`,
		"ünïcode":        "ünïcode",
		"\xc3":           `\xc3`,
		"end\\":          `end\\`,
		"ctl\x1b[0m\x00": "ctl\x1b[0m\x00",
	} {
		got := Escape(in)
		if got != want {
			t.Errorf("Escape(%q) = %q, want %q", in, got, want)
		}
		if back := Unescape(got); back != in {
			t.Errorf("Unescape(Escape(%q)) = %q", in, back)
		}
		if b, _ := json.Marshal(got); func() string { var s string; json.Unmarshal(b, &s); return s }() != got {
			t.Errorf("%q does not survive JSON", got)
		}
	}
}

// The worst a crashing process can make its own record grow to — a
// command line and a working directory of control bytes, escaped and
// then JSON-encoded — still reads back.
func TestWorstCaseRecordReads(t *testing.T) {
	r := Record{MessageID: MessageID, PID: 1,
		Cmdline: Escape(strings.Repeat("\x01", 8<<10)),
		Cwd:     Escape("/" + strings.Repeat("\x01", 4<<10)),
		Exe:     Escape("/" + strings.Repeat("\x01", 4<<10))}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) <= 64<<10 {
		t.Fatalf("the case is meant to exceed the old bound: %d bytes", len(b))
	}
	p := filepath.Join(t.TempDir(), "core.x.json")
	os.WriteFile(p, b, 0o640)
	if _, err := ReadRecord(p); err != nil {
		t.Errorf("a %d-byte record did not read: %v", len(b), err)
	}
}
