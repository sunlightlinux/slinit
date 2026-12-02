package control

import (
	"bytes"
	"encoding/binary"
	"slices"
	"strings"
	"testing"
)

func TestSuspendUsingCodec(t *testing.T) {
	using := []string{"/usr/sbin/s2ram", "/usr/bin/pm-suspend"}
	b, err := EncodeSuspendUsing("freeze", using)
	if err != nil {
		t.Fatal(err)
	}
	state, got, err := DecodeSuspendUsing(b)
	if err != nil || state != "freeze" || !slices.Equal(got, using) {
		t.Fatalf("round trip: %q %q %v", state, got, err)
	}

	for _, bad := range [][]string{nil, {"s2ram"}, {"/usr/../sbin/s2ram"}, {"/a\nb"}, {""},
		{"/1", "/2", "/3", "/4", "/5", "/6", "/7", "/8", "/9"}} {
		if _, err := EncodeSuspendUsing("mem", bad); err == nil {
			t.Errorf("encoded %q", bad)
		}
	}

	// Hand-built payloads the decoder must refuse: truncated anywhere,
	// bytes left over, no program, a relative one.
	path := func(p string) []byte {
		return append(binary.LittleEndian.AppendUint16(nil, uint16(len(p))), p...)
	}
	good := slices.Concat([]byte{3}, []byte("mem"), []byte{1}, path("/x"))
	if _, _, err := DecodeSuspendUsing(good); err != nil {
		t.Fatalf("good payload refused: %v", err)
	}
	for i := range len(good) {
		if _, _, err := DecodeSuspendUsing(good[:i]); err == nil {
			t.Errorf("truncated at %d accepted", i)
		}
	}
	for name, p := range map[string][]byte{
		"trailing": append(slices.Clone(good), 0),
		"none":     slices.Concat([]byte{3}, []byte("mem"), []byte{0}),
		"relative": slices.Concat([]byte{3}, []byte("mem"), []byte{1}, path("x")),
		"too many": slices.Concat([]byte{0}, []byte{9}, bytes.Repeat(path("/x"), 9)),
	} {
		if _, _, err := DecodeSuspendUsing(p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// Over the socket: the programs reach SuspendUsingFunc, "" is mem, and
// every refusal carries text, which is how slinitctl tells it from an
// older daemon's bare RplyBadReq for a command it does not know.
func TestSuspendUsingCommand(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	var gotState string
	var gotUsing []string
	server.SuspendUsingFunc = func(state string, using []string) error {
		gotState, gotUsing = state, using
		return nil
	}
	conn := connectTest(t, sockPath)
	defer conn.Close()
	ask := func(cmd uint8, payload []byte) (uint8, []byte) {
		t.Helper()
		if err := WritePacket(conn, cmd, payload); err != nil {
			t.Fatal(err)
		}
		return readReply(t, conn)
	}

	b, _ := EncodeSuspendUsing("", []string{"/sbin/tool"})
	if rply, _ := ask(CmdSuspendUsing, b); rply != RplyACK {
		t.Fatalf("reply %d, want ACK", rply)
	}
	if gotState != "mem" || !slices.Equal(gotUsing, []string{"/sbin/tool"}) {
		t.Errorf("hook got %q %q", gotState, gotUsing)
	}

	if rply, text := ask(CmdSuspendUsing, []byte{3, 'm', 'e', 'm'}); rply != RplyBadReq || len(text) == 0 {
		t.Errorf("malformed: reply %d %q, want RplyBadReq with text", rply, text)
	}
	server.SuspendUsingFunc = nil
	if rply, text := ask(CmdSuspendUsing, b); rply != RplyBadReq || !strings.Contains(string(text), "not supported") {
		t.Errorf("unwired: reply %d %q", rply, text)
	}
	// What an older daemon answers, which the client relies on.
	if rply, text := ask(250, nil); rply != RplyBadReq || len(text) != 0 {
		t.Errorf("unknown command: reply %d %q, want a bare RplyBadReq", rply, text)
	}
}
