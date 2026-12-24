package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/journal"
)

func TestParseArgsMatches(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want [][]string
	}{
		{[]string{"_PID=1"}, [][]string{{"_PID=1"}}},
		{[]string{"-u", "x", "_PID=1", "-n", "3", "_COMM=a"}, [][]string{{"_PID=1", "_COMM=a"}}},
		{[]string{"_PID=1", "+", "_COMM=a", "_COMM=b"}, [][]string{{"_PID=1"}, {"_COMM=a", "_COMM=b"}}},
		{[]string{"MESSAGE=a b=c"}, [][]string{{"MESSAGE=a b=c"}}},
	} {
		opts, err := parseArgs(tc.args)
		if err != nil {
			t.Errorf("parseArgs(%q): %v", tc.args, err)
			continue
		}
		if !reflect.DeepEqual(opts.matches, tc.want) {
			t.Errorf("parseArgs(%q).matches = %q, want %q", tc.args, opts.matches, tc.want)
		}
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"sshd"}, `invalid match "sshd"`},
		{[]string{"_pid=1"}, `invalid match "_pid=1"`},
		{[]string{"+", "_PID=1"}, `"+" can only be used between terms`},
		{[]string{"_PID=1", "+"}, `"+" can only be used between terms`},
		{[]string{"relative/path"}, "invalid match"},
	} {
		if _, err := parseArgs(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("parseArgs(%q): err %v, want containing %q", tc.args, err, tc.want)
		}
	}
}

// An absolute path becomes journalctl's matches for it: _EXE= for a
// binary, _COMM= (and _EXE= of its interpreter) for a script. A device
// node is refused: slinit's journal records no _KERNEL_DEVICE.
func TestParseArgsPathMatches(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "daemon")
	if err := os.WriteFile(bin, []byte("\x7fELF"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "daemon-link")
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	interp := filepath.Join(dir, "interp")
	if err := os.WriteFile(interp, []byte("\x7fELF"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "a-script-with-a-long-name")
	if err := os.WriteFile(script, []byte("#! "+interp+" -e\necho\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	interpLink := filepath.Join(dir, "interp-link")
	if err := os.Symlink(interp, interpLink); err != nil {
		t.Fatal(err)
	}
	script2 := filepath.Join(dir, "s2")
	if err := os.WriteFile(script2, []byte("#!"+interpLink+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(plain, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		args []string
		want [][]string
	}{
		{[]string{bin}, [][]string{{"_EXE=" + bin}}},
		{[]string{link}, [][]string{{"_EXE=" + bin}}},
		{[]string{script}, [][]string{{"_COMM=a-script-with-a", "_EXE=" + interp}}},
		{[]string{script2}, [][]string{{"_COMM=s2"}}},
		{[]string{bin, "+", "_PID=1"}, [][]string{{"_EXE=" + bin}, {"_PID=1"}}},
	} {
		opts, err := parseArgs(tc.args)
		if err != nil {
			t.Errorf("parseArgs(%q): %v", tc.args, err)
			continue
		}
		if !reflect.DeepEqual(opts.matches, tc.want) {
			t.Errorf("parseArgs(%q).matches = %q, want %q", tc.args, opts.matches, tc.want)
		}
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{plain}, "neither a device node nor executable"},
		{[]string{"/dev/null"}, "device node"},
		{[]string{filepath.Join(dir, "missing")}, "missing"},
		{[]string{"--root", dir, bin}, "not supported with --root"},
	} {
		if _, err := parseArgs(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("parseArgs(%q): err %v, want containing %q", tc.args, err, tc.want)
		}
	}
}

// matchRing is a ring where the cron entries are not the newest: -n
// applied before the match would return none of them.
func matchRing() *journal.EventBuffer {
	buf := journal.NewEventBuffer(100)
	base := time.Now().Add(-time.Hour)
	for i := 0; i < 12; i++ {
		id, pid := "sshd", 200
		if i < 4 {
			id, pid = "cron", 100
		}
		buf.Push(&journal.Event{Ts: base.Add(time.Duration(i) * time.Minute).UnixNano(), Mts: int64(i+1) * 1e9,
			BootID: testBoot1, SyslogIdentifier: id, Pid: pid, Uid: 1000, Comm: id,
			Transport: journal.TransportSyslog, Msg: fmt.Sprintf("msg %d", i), Prio: journal.Priority(3 + i%2)})
	}
	return buf
}

// serveOldJournalBuffer answers queries as a server older than 4.15.0
// does: the request is decoded into the layout of before matches, so
// the key is dropped and Limit is applied to the unmatched ring.
func serveOldJournalBuffer(t *testing.T, buf *journal.EventBuffer) string {
	t.Helper()
	type oldRequest struct {
		Units []string `json:"units,omitempty"`
		Since int64    `json:"since,omitempty"`
		Until int64    `json:"until,omitempty"`
		Limit int      `json:"limit,omitempty"`
	}
	sock := filepath.Join(t.TempDir(), "old.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				for {
					typ, body, err := control.ReadPacket(c)
					if err != nil {
						return
					}
					var req oldRequest
					_ = json.Unmarshal(body, &req)
					f := journal.QueryFilter{Units: req.Units, Since: req.Since, Until: req.Until, MinPriority: -1}
					evs, _ := buf.Query(f, req.Limit)
					for _, e := range evs {
						d, _ := e.MarshalJSONL()
						control.WritePacket(c, control.RplyJournalEntry, d)
					}
					if typ == control.CmdJournalSubscribe {
						return
					}
					control.WritePacket(c, control.RplyJournalDone, nil)
				}
			}(c)
		}
	}()
	return sock
}

// A new client gets the same answer from a server that applies matches
// and from one that ignores them, -n included: the client sends no
// limit when it has matches, filters again and tails itself.
func TestMatchesNewAndOldServer(t *testing.T) {
	servers := map[string]string{
		"new server": serveJournalBuffer(t, matchRing()),
		"old server": serveOldJournalBuffer(t, matchRing()),
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-n", "2", "_PID=100"}, "msg 2\nmsg 3\n"},
		{[]string{"-n", "1", "_COMM=cron", "+", "PRIORITY=4"}, "msg 11\n"},
		{[]string{"-n", "3", "_COMM=cron", "_COMM=sshd", "PRIORITY=3"}, "msg 6\nmsg 8\nmsg 10\n"},
		{[]string{"-n", "2", "-p", "3", "SYSLOG_IDENTIFIER=cron"}, "msg 0\nmsg 2\n"},
		{[]string{"-g", "msg 1$", "_PID=100"}, "msg 1\n"},
		{[]string{"-n", "5", "_SYSTEMD_UNIT=cron.service"}, ""},
	} {
		for name, sock := range servers {
			got, err := queryLive(t, sock, tc.args...)
			if err != nil || got != tc.want {
				t.Errorf("%s %q: got %q, %v; want %q", name, tc.args, got, err, tc.want)
			}
		}
	}
}

// -F lists the values of the entries the matches keep, from either
// server.
func TestMatchesFieldValuesOldServer(t *testing.T) {
	for name, sock := range map[string]string{
		"new server": serveJournalBuffer(t, matchRing()),
		"old server": serveOldJournalBuffer(t, matchRing()),
	} {
		got, err := queryLive(t, sock, "-F", "_COMM", "PRIORITY=3")
		if err != nil || got != "cron\nsshd\n" {
			t.Errorf("%s: -F _COMM PRIORITY=3 = %q, %v", name, got, err)
		}
		got, err = queryLive(t, sock, "-F", "_COMM", "_PID=200")
		if err != nil || got != "sshd\n" {
			t.Errorf("%s: -F _COMM _PID=200 = %q, %v", name, got, err)
		}
	}
}

// Under -f the client drops what an old server sends without applying
// the matches.
func TestMatchesFollowOldServer(t *testing.T) {
	sock := serveOldJournalBuffer(t, matchRing())
	got, err := queryLive(t, sock, "-f", "-n", "all", "_PID=100")
	if err != nil || got != "msg 0\nmsg 1\nmsg 2\nmsg 3\n" {
		t.Errorf("-f _PID=100 from an old server: %q, %v", got, err)
	}
}

// Files go through the same filter.
func TestMatchesFromFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j.jsonl")
	evs, _ := matchRing().Snapshot()
	writeJSONL(t, path, evs...)
	opts, err := parseArgs([]string{"--file", path, "-o", "cat", "-n", "2", "_PID=100"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := captureStdout(t, func() error { return runQuery(opts) })
	if err != nil || got != "msg 2\nmsg 3\n" {
		t.Errorf("--file -n 2 _PID=100: %q, %v", got, err)
	}
}

// Every KEY=VALUE line -o export prints for an entry is a match that
// selects the entry: what grep finds in export, a match finds.
func TestExportLinesAreMatches(t *testing.T) {
	e := &journal.Event{Ts: 5e9, Mts: 7e9, Msg: "hello world", Prio: journal.PriorityWarning,
		SyslogIdentifier: "id", Unit: "u.service", UserUnit: "u.service", Transport: journal.TransportNative,
		Pid: 42, Uid: 1000, Gid: 100, Comm: "c", Exe: "/bin/c", Cmdline: "c -x",
		Hostname: "h", BootID: testBoot1, MachineID: "m",
		Fields: map[string]string{"SLINIT_EVENT": "x", "ZED": "y"}}
	var out bytes.Buffer
	if err := renderExport(&out, e, renderOpts{}); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.HasPrefix(line, "__") {
			continue
		}
		n++
		groups, err := journal.ParseMatchArgs([]string{line})
		if err != nil {
			t.Fatalf("export line %q is not a valid match: %v", line, err)
		}
		f := journal.QueryFilter{MinPriority: -1, Matches: groups}
		if err := f.CompileMatches(); err != nil || !f.Match(e) {
			t.Errorf("export prints %q, the match does not select the entry (%v)", line, err)
		}
	}
	if n != 17 {
		t.Errorf("export printed %d fields, want 17:\n%s", n, out.String())
	}
}

// slinit-loginctl user-status -n runs this tool with this argv (see
// userJournal in cmd/slinit-loginctl); it has to parse.
func TestLoginctlUserStatusArgv(t *testing.T) {
	since := time.UnixMicro(1795899165000000).UTC().Format(time.RFC3339)
	opts, err := parseArgs([]string{"--system", "-q", "--no-pager", "-o", "short", "-n", "3", "--since", since, "_UID=1000"})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.systemMode || opts.limit != 3 || opts.since != 1795899165000000000 ||
		!reflect.DeepEqual(opts.matches, [][]string{{"_UID=1000"}}) {
		t.Errorf("parsed %+v", opts)
	}
}

// -n 0 prints no entry from the live journal, and from a directory.
func TestLinesZeroPrintsNothing(t *testing.T) {
	sock := serveJournalBuffer(t, matchRing())
	for _, args := range [][]string{{"-n", "0"}, {"--lines=0", "_PID=100"}} {
		got, err := queryLive(t, sock, args...)
		if err != nil || got != "" {
			t.Errorf("%q: got %q, %v; want nothing", args, got, err)
		}
	}
	if got, err := queryLive(t, sock, "-n", "all", "_PID=100"); err != nil || got == "" {
		t.Errorf("-n all printed %q, %v", got, err)
	}
}
